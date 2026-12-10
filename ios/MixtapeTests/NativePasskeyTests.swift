import CryptoKit
import Foundation
import LocalAuthentication
import Security
import XCTest
@testable import Mixtape

private final class StubUserVerification: PasskeyUserVerificationProvider, @unchecked Sendable {
    var shouldSucceed: Bool
    var delayNanoseconds: UInt64
    private let lock = NSLock()
    private var _promptCount = 0

    init(shouldSucceed: Bool = true, delayNanoseconds: UInt64 = 0) {
        self.shouldSucceed = shouldSucceed
        self.delayNanoseconds = delayNanoseconds
    }

    var promptCount: Int {
        lock.withLock { _promptCount }
    }

    func verifyUser(reason: String, preferBiometryOnly: Bool) async throws -> LAContext? {
        if delayNanoseconds > 0 {
            try? await Task.sleep(nanoseconds: delayNanoseconds)
        }
        lock.withLock { _promptCount += 1 }
        if !shouldSucceed {
            throw PasskeyError.notAllowed("Authentication was cancelled.")
        }
        return nil
    }
}

final class NativePasskeyTests: XCTestCase {
    private let testOrigin = "https://hub.example.ts.net:7443"
    private let testRPId = "hub.example.ts.net"

    private func makeIsolatedAuthenticator(
        uv: StubUserVerification = StubUserVerification()
    ) -> (NativePasskeyAuthenticator, String) {
        let suffix = UUID().uuidString.lowercased()
        let auth = NativePasskeyAuthenticator(
            metadataService: "dev.mixtape.ios.passkey.test.meta.\(suffix)",
            keyTagPrefix: "dev.mixtape.ios.passkey.test.key.\(suffix).",
            accessGroup: nil,
            userVerification: uv
        )
        return (auth, testRPId)
    }

    // MARK: - Security Gate Tests

    func testSecurityGateAcceptsExactPairedHubAndSafePaths() throws {
        for path in ["/", "/settings", "/skills", "/artifacts", "/artifacts/demo", "/signin"] {
            let url = URL(string: "\(testOrigin)\(path)")!
            let verified = try PasskeySecurityGate.verifyIPCRequest(
                isMainFrame: true,
                frameScheme: "https",
                frameHost: "hub.example.ts.net",
                framePort: 7443,
                frameURL: url,
                webViewURL: url,
                pairedOrigin: testOrigin,
                requestedRPId: testRPId
            )
            XCTAssertEqual(verified.canonicalOrigin, testOrigin)
            XCTAssertEqual(verified.rpId, testRPId)
        }

        // Default HTTPS port 443 normalized from WKSecurityOrigin port 0.
        let defaultPortOrigin = "https://hub.example.com"
        let defaultPortURL = URL(string: "https://hub.example.com/settings")!
        let verified443 = try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "https",
            frameHost: "HUB.EXAMPLE.COM",
            framePort: 0,
            frameURL: defaultPortURL,
            webViewURL: defaultPortURL,
            pairedOrigin: defaultPortOrigin,
            requestedRPId: "hub.example.com"
        )
        XCTAssertEqual(verified443.canonicalOrigin, defaultPortOrigin)
        XCTAssertEqual(verified443.rpId, "hub.example.com")
    }

    func testSecurityGateRejectsUntrustedArtifactPaths() {
        let badPaths = [
            "/a",
            "/a/",
            "/a/foo",
            "/a/foo/index.html",
            "/s",
            "/s/",
            "/s/bar",
            "/./a/foo",
            "//a/foo",
            "/%61/foo",
            "/%2e/a/foo",
            "/foo/%2e%2e/a/foo",
            "/A/foo",
            "/S/bar",
            "/%73/bar",
            "/%2561/foo",
            "/a%2ffoo",
        ]
        for badPath in badPaths {
            XCTAssertTrue(
                PasskeySecurityGate.isUntrustedArtifactPath(badPath),
                "Expected isUntrustedArtifactPath(\(badPath)) to be true"
            )
            let url = URL(string: "\(testOrigin)\(badPath)")!
            XCTAssertThrowsError(
                try PasskeySecurityGate.verifyIPCRequest(
                    isMainFrame: true,
                    frameScheme: "https",
                    frameHost: testRPId,
                    framePort: 7443,
                    frameURL: url,
                    webViewURL: url,
                    pairedOrigin: testOrigin
                ),
                "Expected rejection for artifact path \(badPath)"
            ) { error in
                guard case PasskeyError.security = error else {
                    return XCTFail("Expected PasskeyError.security, got \(error)")
                }
            }
        }

        // Malformed trailing percent sequence must not bypass decoding of earlier segments.
        XCTAssertTrue(PasskeySecurityGate.isUntrustedArtifactPath("/%61/foo/%ZZ"))
        XCTAssertEqual(PasskeySecurityGate.normalizePath("/foo/%2e%2e/A//bar/"), "/a/bar")

        // Safe sibling paths remain allowed.
        for safePath in ["/", "/artifacts", "/artifacts/demo", "/settings", "/skills", "/a-guide"] {
            XCTAssertFalse(
                PasskeySecurityGate.isUntrustedArtifactPath(safePath),
                "Expected \(safePath) to remain allowed"
            )
        }

        // Even when webViewURL is safe (/settings), an artifact or mismatched frameURL is rejected.
        let safeURL = URL(string: "\(testOrigin)/settings")!
        let artifactURL = URL(string: "\(testOrigin)/%2e/a/foo")!
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "https",
            frameHost: testRPId,
            framePort: 7443,
            frameURL: artifactURL,
            webViewURL: safeURL,
            pairedOrigin: testOrigin
        ))
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "https",
            frameHost: testRPId,
            framePort: 7443,
            frameURL: nil,
            webViewURL: safeURL,
            pairedOrigin: testOrigin
        ))
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "https",
            frameHost: testRPId,
            framePort: 7443,
            frameURL: URL(string: "https://evil.example.net:7443/settings")!,
            webViewURL: safeURL,
            pairedOrigin: testOrigin
        ))
    }

    func testSecurityGateRejectsNonMainFrameCrossOriginHTTPAndWrongRP() {
        let validURL = URL(string: "\(testOrigin)/settings")!

        // Non-main-frame rejected
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: false,
            frameScheme: "https",
            frameHost: testRPId,
            framePort: 7443,
            frameURL: validURL,
            webViewURL: validURL,
            pairedOrigin: testOrigin
        ))

        // HTTP rejected
        let httpURL = URL(string: "http://\(testRPId):7443/settings")!
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "http",
            frameHost: testRPId,
            framePort: 7443,
            frameURL: httpURL,
            webViewURL: httpURL,
            pairedOrigin: "http://\(testRPId):7443"
        ))

        // Cross-origin frame rejected
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "https",
            frameHost: "evil.example.net",
            framePort: 7443,
            frameURL: validURL,
            webViewURL: validURL,
            pairedOrigin: testOrigin
        ))

        // Different port rejected
        let port443URL = URL(string: "https://\(testRPId)/settings")!
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "https",
            frameHost: testRPId,
            framePort: 443,
            frameURL: port443URL,
            webViewURL: port443URL,
            pairedOrigin: testOrigin
        ))

        // Cross-RP signing rejected
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "https",
            frameHost: testRPId,
            framePort: 7443,
            frameURL: validURL,
            webViewURL: validURL,
            pairedOrigin: testOrigin,
            requestedRPId: "other.example.com"
        ))

        // IP literal rejected
        XCTAssertNil(PasskeySecurityGate.parseHTTPSOrigin("https://127.0.0.1:7443"))
    }

    func testHandoffPathAndPopupPolicyGuards() {
        XCTAssertTrue(PasskeySecurityGate.isHandoffOrApprovalPath("/auth/app/approve/abc"))
        XCTAssertTrue(PasskeySecurityGate.isHandoffOrApprovalPath("/auth/app/confirm/xyz"))
        XCTAssertTrue(PasskeySecurityGate.isHandoffOrApprovalPath("/send/review/123"))
        XCTAssertTrue(PasskeySecurityGate.isHandoffOrApprovalPath("/signin"))
        XCTAssertFalse(PasskeySecurityGate.isHandoffOrApprovalPath("/settings"))
        XCTAssertFalse(PasskeySecurityGate.isHandoffOrApprovalPath("/artifacts"))
        XCTAssertFalse(PasskeySecurityGate.isHandoffOrApprovalPath("/auth/app/../../a/evil"))

        // Programmatic popup (`window.open` / `.other`) ONLY allows main-frame paired-origin hand-off URLs.
        let approveURL = URL(string: "\(testOrigin)/auth/app/approve/token-1")!
        let settingsURL = URL(string: "\(testOrigin)/settings")!
        let externalURL = URL(string: "https://example.com/phish")!
        XCTAssertTrue(PasskeySecurityGate.shouldAllowProgrammaticPopup(
            url: approveURL,
            sourceIsMainFrame: true,
            pairedOrigin: testOrigin
        ))
        XCTAssertFalse(PasskeySecurityGate.shouldAllowProgrammaticPopup(
            url: approveURL,
            sourceIsMainFrame: false,
            pairedOrigin: testOrigin
        ))
        XCTAssertFalse(PasskeySecurityGate.shouldAllowProgrammaticPopup(
            url: settingsURL,
            sourceIsMainFrame: true,
            pairedOrigin: testOrigin
        ))
        XCTAssertFalse(PasskeySecurityGate.shouldAllowProgrammaticPopup(
            url: externalURL,
            sourceIsMainFrame: true,
            pairedOrigin: testOrigin
        ))

        // Hostless URL guard before SFSafariViewController presentation.
        XCTAssertTrue(PasskeySecurityGate.isValidSafariSheetURL(URL(string: "https://example.com/path")!))
        XCTAssertTrue(PasskeySecurityGate.isValidSafariSheetURL(URL(string: "http://example.com")!))
        XCTAssertFalse(PasskeySecurityGate.isValidSafariSheetURL(URL(string: "https://")!))
        XCTAssertFalse(PasskeySecurityGate.isValidSafariSheetURL(URL(string: "http:foo")!))
        XCTAssertFalse(PasskeySecurityGate.isValidSafariSheetURL(URL(string: "javascript:alert(1)")!))
    }

    // MARK: - CBOR / COSE & WebAuthn Codec Tests

    func testCOSEAndAttestationObjectEncoding() throws {
        let x = Data(repeating: 0x11, count: 32)
        let y = Data(repeating: 0x22, count: 32)
        var sec1 = Data([0x04])
        sec1.append(x)
        sec1.append(y)

        let cose = try WebAuthnCodec.encodeES256COSEKey(uncompressedSEC1: sec1)
        // Exact canonical CBOR: a5 01 02 03 26 20 01 21 58 20 <x> 22 58 20 <y>
        XCTAssertEqual(cose.count, 77)
        XCTAssertEqual(Array(cose.prefix(9)), [0xA5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21, 0x58])
        XCTAssertEqual(cose[9], 0x20)
        XCTAssertEqual(Data(cose[10..<42]), x)
        XCTAssertEqual(Array(cose[42..<45]), [0x22, 0x58, 0x20])
        XCTAssertEqual(Data(cose[45..<77]), y)

        let credId = Data(repeating: 0xAB, count: 32)
        let authData = try WebAuthnCodec.buildCreateAuthData(
            rpId: testRPId,
            credentialId: credId,
            cosePublicKey: cose
        )
        // 32 (rpIdHash) + 1 (flags) + 4 (signCount) + 16 (aaguid) + 2 (credIdLen) + 32 (credId) + 77 (cose)
        XCTAssertEqual(authData.count, 32 + 1 + 4 + 16 + 2 + 32 + 77)
        let expectedRPHash = Data(SHA256.hash(data: Data(testRPId.utf8)))
        XCTAssertEqual(Data(authData[0..<32]), expectedRPHash)
        XCTAssertEqual(authData[32], 0x45) // UP | UV | AT
        XCTAssertEqual(Data(authData[33..<37]), Data([0, 0, 0, 0]))
        XCTAssertEqual(Data(authData[37..<53]), Data(repeating: 0, count: 16))
        XCTAssertEqual(Array(authData[53..<55]), [0x00, 0x20])
        XCTAssertEqual(Data(authData[55..<87]), credId)
        XCTAssertEqual(Data(authData[87..<164]), cose)

        let attObj = WebAuthnCodec.encodeNoneAttestationObject(authData: authData)
        // Map(3): "fmt" -> "none", "attStmt" -> {}, "authData" -> bstr(authData)
        // 0xa3 0x63 "fmt" 0x64 "none" 0x67 "attStmt" 0xa0 0x68 "authData" 0x58 0xa4 <authData>
        XCTAssertEqual(attObj[0], 0xA3)
        XCTAssertTrue(attObj.suffix(authData.count) == authData)

        let clientData = try WebAuthnCodec.encodeClientDataJSON(
            type: "webauthn.create",
            challengeB64: "AQID",
            origin: testOrigin
        )
        let clientStr = try XCTUnwrap(String(data: clientData, encoding: .utf8))
        XCTAssertTrue(clientStr.contains("\"origin\":\"\(testOrigin)\""), "Should not escape slashes: \(clientStr)")
        XCTAssertTrue(clientStr.contains("\"crossOrigin\":false"))
    }

    // MARK: - Authenticator Create / Get / SignCount / Fast-Reject Tests

    func testNoLocalCredentialFastRejectsWithoutPrompting() async {
        let uv = StubUserVerification(shouldSucceed: true)
        let (auth, rp) = makeIsolatedAuthenticator(uv: uv)
        defer { auth.deleteAllCredentials(forRP: rp) }

        let status = auth.status(rpId: rp)
        XCTAssertTrue(status.available)
        XCTAssertEqual(status.backend, "ios-secure-enclave")
        XCTAssertFalse(status.hasCredential)
        XCTAssertNil(status.credentialBackend)
        XCTAssertEqual(status.credentialCount, 0)

        do {
            _ = try await auth.get(
                origin: testOrigin,
                options: GetPasskeyOptions(
                    challenge: Base64URL.encode(Data("challenge-1".utf8)),
                    rpId: rp,
                    allowCredentials: [PasskeyCredentialDescriptor(id: Base64URL.encode(Data(repeating: 9, count: 32)), type: "public-key")]
                )
            )
            XCTFail("Expected PasskeyError.noLocalCredential")
        } catch let error as PasskeyError {
            XCTAssertEqual(error, .noLocalCredential)
            XCTAssertEqual(error.code, "no_local_credential")
            XCTAssertEqual(error.domName, "NotAllowedError")
        } catch {
            XCTFail("Unexpected error: \(error)")
        }

        XCTAssertEqual(uv.promptCount, 0, "no_local_credential MUST NOT prompt Face ID")
    }

    func testCreateAndGetVerifyDERSignatureAndMonotonicSignCount() async throws {
        let uv = StubUserVerification(shouldSucceed: true)
        let (auth, rp) = makeIsolatedAuthenticator(uv: uv)
        defer { auth.deleteAllCredentials(forRP: rp) }

        let createChallenge = Data((0..<32).map { UInt8($0) })
        let createResp = try await auth.create(
            origin: testOrigin,
            options: CreatePasskeyOptions(
                challenge: Base64URL.encode(createChallenge),
                rp: PasskeyRPEntity(id: rp, name: "Mixtape"),
                user: PasskeyUserEntity(id: Base64URL.encode(Data("owner".utf8)), name: "owner", displayName: "Mixtape owner"),
                pubKeyCredParams: [PasskeyCredParam(type: "public-key", alg: -7)]
            )
        )
        XCTAssertEqual(uv.promptCount, 1)
        XCTAssertEqual(createResp.id, createResp.rawId)
        XCTAssertEqual(createResp.type, "public-key")
        XCTAssertEqual(createResp.response.transports, ["internal"])

        // Status reflects enrolled credential without prompting.
        let status = auth.status(rpId: rp, allowIds: [createResp.id])
        XCTAssertTrue(status.hasCredential)
        XCTAssertEqual(status.credentialBackend, "ios-secure-enclave")
        XCTAssertEqual(status.credentialCount, 1)
        XCTAssertEqual(uv.promptCount, 1)

        // Status with unrelated allowIds returns hasCredential = false.
        let unmatchedStatus = auth.status(rpId: rp, allowIds: [Base64URL.encode(Data(repeating: 0x55, count: 32))])
        XCTAssertFalse(unmatchedStatus.hasCredential)
        XCTAssertNil(unmatchedStatus.credentialBackend)

        // Extract raw P-256 (x, y) public key from attestationObject's COSE key.
        let attBytes = try XCTUnwrap(Base64URL.decode(createResp.response.attestationObject))
        // Last 77 bytes of attestationObject are the COSE_Key (x at offset 10..<42, y at offset 45..<77).
        let coseBytes = Data(attBytes.suffix(77))
        XCTAssertEqual(Array(coseBytes.prefix(4)), [0xA5, 0x01, 0x02, 0x03])
        var rawXY = Data(capacity: 64)
        rawXY.append(coseBytes[10..<42])
        rawXY.append(coseBytes[45..<77])
        let verifyKey = try P256.Signing.PublicKey(rawRepresentation: rawXY)

        // First assertion -> signCount == 1
        let getChallenge1 = Data("release-digest-1".utf8)
        let getResp1 = try await auth.get(
            origin: testOrigin,
            options: GetPasskeyOptions(
                challenge: Base64URL.encode(getChallenge1),
                rpId: rp,
                allowCredentials: [PasskeyCredentialDescriptor(id: createResp.id, type: "public-key")]
            )
        )
        XCTAssertEqual(uv.promptCount, 2)
        XCTAssertEqual(getResp1.id, createResp.id)

        let authData1 = try XCTUnwrap(Base64URL.decode(getResp1.response.authenticatorData))
        let clientData1 = try XCTUnwrap(Base64URL.decode(getResp1.response.clientDataJSON))
        let derSig1 = try XCTUnwrap(Base64URL.decode(getResp1.response.signature))

        XCTAssertEqual(authData1.count, 37)
        XCTAssertEqual(authData1[32], 0x05) // UP | UV
        let count1 = authData1[33..<37].reduce(UInt32(0)) { ($0 << 8) | UInt32($1) }
        XCTAssertEqual(count1, 1)

        // Verify DER ECDSA P-256 signature over authData || SHA256(clientDataJSON)
        var signedPayload1 = Data(authData1)
        signedPayload1.append(contentsOf: SHA256.hash(data: clientData1))
        let ecdsaSig1 = try P256.Signing.ECDSASignature(derRepresentation: derSig1)
        XCTAssertTrue(verifyKey.isValidSignature(ecdsaSig1, for: signedPayload1))

        // Second assertion -> signCount == 2 (strictly monotonic)
        let getResp2 = try await auth.get(
            origin: testOrigin,
            options: GetPasskeyOptions(
                challenge: Base64URL.encode(Data("release-digest-2".utf8)),
                rpId: rp,
                allowCredentials: []
            )
        )
        let authData2 = try XCTUnwrap(Base64URL.decode(getResp2.response.authenticatorData))
        let clientData2 = try XCTUnwrap(Base64URL.decode(getResp2.response.clientDataJSON))
        let derSig2 = try XCTUnwrap(Base64URL.decode(getResp2.response.signature))
        let count2 = authData2[33..<37].reduce(UInt32(0)) { ($0 << 8) | UInt32($1) }
        XCTAssertEqual(count2, 2)

        var signedPayload2 = Data(authData2)
        signedPayload2.append(contentsOf: SHA256.hash(data: clientData2))
        let ecdsaSig2 = try P256.Signing.ECDSASignature(derRepresentation: derSig2)
        XCTAssertTrue(verifyKey.isValidSignature(ecdsaSig2, for: signedPayload2))

        // excludeCredentials rejects without prompting Face ID.
        let promptsBeforeExclude = uv.promptCount
        do {
            _ = try await auth.create(
                origin: testOrigin,
                options: CreatePasskeyOptions(
                    challenge: Base64URL.encode(createChallenge),
                    rp: PasskeyRPEntity(id: rp, name: "Mixtape"),
                    pubKeyCredParams: [PasskeyCredParam(type: "public-key", alg: -7)],
                    excludeCredentials: [PasskeyCredentialDescriptor(id: createResp.id, type: "public-key")]
                )
            )
            XCTFail("Expected PasskeyError.invalidState")
        } catch let error as PasskeyError {
            guard case .invalidState = error else {
                return XCTFail("Expected invalidState, got \(error)")
            }
        }
        XCTAssertEqual(uv.promptCount, promptsBeforeExclude)

        // Cancelled Face ID fails closed on get.
        uv.shouldSucceed = false
        do {
            _ = try await auth.get(
                origin: testOrigin,
                options: GetPasskeyOptions(
                    challenge: Base64URL.encode(Data("cancel-test".utf8)),
                    rpId: rp,
                    allowCredentials: [PasskeyCredentialDescriptor(id: createResp.id, type: "public-key")]
                )
            )
            XCTFail("Expected PasskeyError.notAllowed on cancelled Face ID")
        } catch let error as PasskeyError {
            guard case .notAllowed = error else {
                return XCTFail("Expected notAllowed, got \(error)")
            }
        }
    }

    func testCBOREncoderLengthsAtAndAbove24And256() {
        // Length 23 -> single header byte (major 2 | 23 = 0x57)
        var enc23 = CBOREncoder()
        let b23 = Data(repeating: 0xAA, count: 23)
        enc23.writeBytes(b23)
        XCTAssertEqual(enc23.data.count, 1 + 23)
        XCTAssertEqual(enc23.data[0], 0x57)
        XCTAssertEqual(Data(enc23.data.dropFirst(1)), b23)

        // Length 24 -> 1-byte uint8 length (major 2 | 24 = 0x58, 0x18)
        var enc24 = CBOREncoder()
        let b24 = Data(repeating: 0xBB, count: 24)
        enc24.writeBytes(b24)
        XCTAssertEqual(enc24.data.count, 2 + 24)
        XCTAssertEqual(Array(enc24.data.prefix(2)), [0x58, 0x18])
        XCTAssertEqual(Data(enc24.data.dropFirst(2)), b24)

        // Length 255 -> 1-byte uint8 length (0x58, 0xFF)
        var enc255 = CBOREncoder()
        let b255 = Data(repeating: 0xCC, count: 255)
        enc255.writeBytes(b255)
        XCTAssertEqual(enc255.data.count, 2 + 255)
        XCTAssertEqual(Array(enc255.data.prefix(2)), [0x58, 0xFF])
        XCTAssertEqual(Data(enc255.data.dropFirst(2)), b255)

        // Length 256 -> 2-byte uint16 big-endian length (major 2 | 25 = 0x59, 0x01, 0x00)
        var enc256 = CBOREncoder()
        let b256 = Data(repeating: 0xDD, count: 256)
        enc256.writeBytes(b256)
        XCTAssertEqual(enc256.data.count, 3 + 256)
        XCTAssertEqual(Array(enc256.data.prefix(3)), [0x59, 0x01, 0x00])
        XCTAssertEqual(Data(enc256.data.dropFirst(3)), b256)

        // Text length 300 -> major 3 | 25 = 0x79, 0x01, 0x2C
        var encText300 = CBOREncoder()
        let text300 = String(repeating: "m", count: 300)
        encText300.writeText(text300)
        XCTAssertEqual(encText300.data.count, 3 + 300)
        XCTAssertEqual(Array(encText300.data.prefix(3)), [0x79, 0x01, 0x2C])

        // Attestation object with authData >= 256 bytes uses 0x59 + uint16 big-endian header.
        let bigAuthData = Data(repeating: 0x42, count: 300)
        let attObj = WebAuthnCodec.encodeNoneAttestationObject(authData: bigAuthData)
        XCTAssertEqual(attObj[0], 0xA3)
        let prefixBeforeAuthData = attObj.prefix(attObj.count - bigAuthData.count)
        XCTAssertEqual(Array(prefixBeforeAuthData.suffix(3)), [0x59, 0x01, 0x2C])
        XCTAssertEqual(Data(attObj.suffix(bigAuthData.count)), bigAuthData)
    }

    func testCOSEKeyPreservesLeadingZeroBytesInCoordinates() throws {
        var x = Data([0x00, 0x00, 0x01])
        x.append(Data(repeating: 0x3A, count: 29))
        var y = Data([0x00, 0x00, 0x00, 0xFF])
        y.append(Data(repeating: 0x7C, count: 28))
        XCTAssertEqual(x.count, 32)
        XCTAssertEqual(y.count, 32)

        var sec1 = Data([0x04])
        sec1.append(x)
        sec1.append(y)

        let cose = try WebAuthnCodec.encodeES256COSEKey(uncompressedSEC1: sec1)
        XCTAssertEqual(cose.count, 77)
        XCTAssertEqual(Array(cose[8..<10]), [0x58, 0x20]) // 32-byte bstr for x
        XCTAssertEqual(Data(cose[10..<42]), x)
        XCTAssertEqual(Array(cose[10..<13]), [0x00, 0x00, 0x01])
        XCTAssertEqual(Array(cose[42..<45]), [0x22, 0x58, 0x20]) // -3 => 32-byte bstr for y
        XCTAssertEqual(Data(cose[45..<77]), y)
        XCTAssertEqual(Array(cose[45..<49]), [0x00, 0x00, 0x00, 0xFF])
    }

    func testCopySigningKeyNonNotFoundErrorsPreserveMetadata() async throws {
        let suffix = UUID().uuidString.lowercased()
        let service = "dev.mixtape.ios.passkey.test.meta.\(suffix)"
        let keyPrefix = "dev.mixtape.ios.passkey.test.key.\(suffix)."
        let uv = StubUserVerification(shouldSucceed: true)

        let creator = NativePasskeyAuthenticator(
            metadataService: service,
            keyTagPrefix: keyPrefix,
            accessGroup: nil,
            userVerification: uv
        )
        defer { creator.deleteAllCredentials(forRP: testRPId) }

        let created = try await creator.create(
            origin: testOrigin,
            options: CreatePasskeyOptions(
                challenge: Base64URL.encode(Data("create-challenge".utf8)),
                rp: PasskeyRPEntity(id: testRPId, name: "Mixtape"),
                pubKeyCredParams: [PasskeyCredParam(type: "public-key", alg: -7)]
            )
        )
        XCTAssertTrue(creator.status(rpId: testRPId, allowIds: [created.id]).hasCredential)

        let getOptions = GetPasskeyOptions(
            challenge: Base64URL.encode(Data("get-challenge".utf8)),
            rpId: testRPId,
            allowCredentials: [PasskeyCredentialDescriptor(id: created.id, type: "public-key")]
        )

        // errSecUserCanceled & errSecAuthFailed -> PasskeyError.notAllowed, metadata preserved.
        for authErr in [errSecUserCanceled, errSecAuthFailed] {
            let auth = NativePasskeyAuthenticator(
                metadataService: service,
                keyTagPrefix: keyPrefix,
                accessGroup: nil,
                userVerification: uv,
                signingKeyLookupOverride: { _, _ in .failure(authErr) }
            )
            do {
                _ = try await auth.get(origin: testOrigin, options: getOptions)
                XCTFail("Expected PasskeyError.notAllowed for status \(authErr)")
            } catch let error as PasskeyError {
                guard case .notAllowed = error else {
                    return XCTFail("Expected .notAllowed for status \(authErr), got \(error)")
                }
            }
            let st = creator.status(rpId: testRPId, allowIds: [created.id])
            XCTAssertTrue(st.hasCredential, "Metadata must be preserved on status \(authErr)")
            XCTAssertEqual(st.credentialCount, 1)
        }

        // Other Keychain errors (e.g. errSecInteractionNotAllowed, errSecMissingEntitlement)
        // -> PasskeyError.store, metadata preserved.
        for storeErr in [errSecInteractionNotAllowed, errSecMissingEntitlement] {
            let auth = NativePasskeyAuthenticator(
                metadataService: service,
                keyTagPrefix: keyPrefix,
                accessGroup: nil,
                userVerification: uv,
                signingKeyLookupOverride: { _, _ in .failure(storeErr) }
            )
            do {
                _ = try await auth.get(origin: testOrigin, options: getOptions)
                XCTFail("Expected PasskeyError.store for status \(storeErr)")
            } catch let error as PasskeyError {
                guard case .store = error else {
                    return XCTFail("Expected .store for status \(storeErr), got \(error)")
                }
            }
            let st = creator.status(rpId: testRPId, allowIds: [created.id])
            XCTAssertTrue(st.hasCredential, "Metadata must be preserved on status \(storeErr)")
            XCTAssertEqual(st.credentialCount, 1)
        }

        // ONLY errSecItemNotFound deletes stale metadata and throws .noLocalCredential.
        let notFoundAuth = NativePasskeyAuthenticator(
            metadataService: service,
            keyTagPrefix: keyPrefix,
            accessGroup: nil,
            userVerification: uv,
            signingKeyLookupOverride: { _, _ in .failure(errSecItemNotFound) }
        )
        do {
            _ = try await notFoundAuth.get(origin: testOrigin, options: getOptions)
            XCTFail("Expected PasskeyError.noLocalCredential for errSecItemNotFound")
        } catch let error as PasskeyError {
            XCTAssertEqual(error, .noLocalCredential)
        }
        let afterMissing = creator.status(rpId: testRPId, allowIds: [created.id])
        XCTAssertFalse(afterMissing.hasCredential)
        XCTAssertEqual(afterMissing.credentialCount, 0)
    }

    func testConcurrentGetCeremoniesAreSerializedWithUniqueSignCounts() async throws {
        let uv = StubUserVerification(shouldSucceed: true, delayNanoseconds: 30_000_000)
        let (auth, rp) = makeIsolatedAuthenticator(uv: uv)
        defer { auth.deleteAllCredentials(forRP: rp) }

        let created = try await auth.create(
            origin: testOrigin,
            options: CreatePasskeyOptions(
                challenge: Base64URL.encode(Data("serial-create".utf8)),
                rp: PasskeyRPEntity(id: rp, name: "Mixtape"),
                pubKeyCredParams: [PasskeyCredParam(type: "public-key", alg: -7)]
            )
        )

        let opts1 = GetPasskeyOptions(
            challenge: Base64URL.encode(Data("concurrent-1".utf8)),
            rpId: rp,
            allowCredentials: [PasskeyCredentialDescriptor(id: created.id, type: "public-key")]
        )
        let opts2 = GetPasskeyOptions(
            challenge: Base64URL.encode(Data("concurrent-2".utf8)),
            rpId: rp,
            allowCredentials: [PasskeyCredentialDescriptor(id: created.id, type: "public-key")]
        )

        async let r1 = auth.get(origin: testOrigin, options: opts1)
        async let r2 = auth.get(origin: testOrigin, options: opts2)
        let (resp1, resp2) = try await (r1, r2)

        let ad1 = try XCTUnwrap(Base64URL.decode(resp1.response.authenticatorData))
        let ad2 = try XCTUnwrap(Base64URL.decode(resp2.response.authenticatorData))
        let c1 = ad1[33..<37].reduce(UInt32(0)) { ($0 << 8) | UInt32($1) }
        let c2 = ad2[33..<37].reduce(UInt32(0)) { ($0 << 8) | UInt32($1) }
        XCTAssertEqual(Set([c1, c2]), Set([1, 2]), "Concurrent get() calls must never reuse signCount")
    }

    func testExtractAppIdentifierPrefixAndPrivateAccessGroupComposition() {
        XCTAssertEqual(
            NativePasskeyAuthenticator.extractAppIdentifierPrefix(fromAccessGroup: "ABCDE12345.dev.mixtape.ios"),
            "ABCDE12345"
        )
        XCTAssertEqual(
            NativePasskeyAuthenticator.extractAppIdentifierPrefix(fromAccessGroup: " 9Z8Y7X6W5V.com.example.app.passkeys "),
            "9Z8Y7X6W5V"
        )
        XCTAssertNil(NativePasskeyAuthenticator.extractAppIdentifierPrefix(fromAccessGroup: "no-dot-group"))
        XCTAssertNil(NativePasskeyAuthenticator.extractAppIdentifierPrefix(fromAccessGroup: ".leading.dot"))
        XCTAssertNil(NativePasskeyAuthenticator.extractAppIdentifierPrefix(fromAccessGroup: "ABCDE12345."))
        XCTAssertNil(NativePasskeyAuthenticator.extractAppIdentifierPrefix(fromAccessGroup: ""))
        XCTAssertNil(NativePasskeyAuthenticator.extractAppIdentifierPrefix(fromAccessGroup: "$(AppIdentifierPrefix).dev.mixtape.ios"))
        XCTAssertNil(NativePasskeyAuthenticator.extractAppIdentifierPrefix(fromAccessGroup: "BAD SPACE.dev.mixtape.ios"))

        XCTAssertEqual(
            NativePasskeyAuthenticator.composePrivateAccessGroup(
                prefix: "ABCDE12345",
                suffix: "dev.mixtape.ios.passkeys"
            ),
            "ABCDE12345.dev.mixtape.ios.passkeys"
        )
        XCTAssertEqual(
            NativePasskeyAuthenticator.composePrivateAccessGroup(
                prefix: "ABCDE12345",
                suffix: "ABCDE12345.dev.mixtape.ios.passkeys"
            ),
            "ABCDE12345.dev.mixtape.ios.passkeys"
        )
        XCTAssertNil(NativePasskeyAuthenticator.composePrivateAccessGroup(prefix: nil, suffix: "dev.mixtape.ios.passkeys"))
        XCTAssertNil(NativePasskeyAuthenticator.composePrivateAccessGroup(prefix: "ABCDE12345", suffix: "$(MIXTAPE_BUNDLE_ID).passkeys"))
    }

    func testBridgeScriptContainsOriginLockAndArtifactGuard() {
        let script = PasskeyBridgeScript.build(hubOrigin: testOrigin)
        XCTAssertTrue(script.contains("window !== window.top || window.location.origin !== HUB_ORIGIN"))
        XCTAssertTrue(script.contains("path === \"/a\""))
        XCTAssertTrue(script.contains("__MIXTAPE_NATIVE_PASSKEY__"))
        XCTAssertTrue(script.contains("onHandoffDone"))
        XCTAssertTrue(script.contains("mixtapeNoLocalPasskey = true"))
        XCTAssertTrue(script.contains("msg.allowIds = allowIds.map(toB64)"))
        XCTAssertTrue(script.contains("return PromiseCtor.reject(e)"))
    }
}
