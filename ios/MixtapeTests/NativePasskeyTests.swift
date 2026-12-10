import CryptoKit
import Foundation
import LocalAuthentication
import Security
import XCTest
@testable import Mixtape

private final class StubUserVerification: PasskeyUserVerificationProvider, @unchecked Sendable {
    var shouldSucceed: Bool
    private let lock = NSLock()
    private var _promptCount = 0

    init(shouldSucceed: Bool = true) {
        self.shouldSucceed = shouldSucceed
    }

    var promptCount: Int {
        lock.lock()
        defer { lock.unlock() }
        return _promptCount
    }

    func verifyUser(reason: String, preferBiometryOnly: Bool) async throws -> LAContext? {
        lock.lock()
        _promptCount += 1
        lock.unlock()
        if !shouldSucceed {
            throw PasskeyError.notAllowed("Face ID verification was cancelled.")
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
                webViewURL: url,
                pairedOrigin: testOrigin,
                requestedRPId: testRPId
            )
            XCTAssertEqual(verified.canonicalOrigin, testOrigin)
            XCTAssertEqual(verified.rpId, testRPId)
        }

        // Default HTTPS port 443 normalized from WKSecurityOrigin port 0.
        let defaultPortOrigin = "https://hub.example.com"
        let verified443 = try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "https",
            frameHost: "HUB.EXAMPLE.COM",
            framePort: 0,
            webViewURL: URL(string: "https://hub.example.com/settings")!,
            pairedOrigin: defaultPortOrigin,
            requestedRPId: "hub.example.com"
        )
        XCTAssertEqual(verified443.canonicalOrigin, defaultPortOrigin)
        XCTAssertEqual(verified443.rpId, "hub.example.com")
    }

    func testSecurityGateRejectsUntrustedArtifactPaths() {
        for badPath in ["/a", "/a/", "/a/foo", "/a/foo/index.html", "/s", "/s/", "/s/bar", "/./a/foo"] {
            let url = URL(string: "\(testOrigin)\(badPath)")!
            XCTAssertThrowsError(
                try PasskeySecurityGate.verifyIPCRequest(
                    isMainFrame: true,
                    frameScheme: "https",
                    frameHost: testRPId,
                    framePort: 7443,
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
    }

    func testSecurityGateRejectsNonMainFrameCrossOriginHTTPAndWrongRP() {
        let validURL = URL(string: "\(testOrigin)/settings")!

        // Non-main-frame rejected
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: false,
            frameScheme: "https",
            frameHost: testRPId,
            framePort: 7443,
            webViewURL: validURL,
            pairedOrigin: testOrigin
        ))

        // HTTP rejected
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "http",
            frameHost: testRPId,
            framePort: 7443,
            webViewURL: URL(string: "http://\(testRPId):7443/settings")!,
            pairedOrigin: "http://\(testRPId):7443"
        ))

        // Cross-origin frame rejected
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "https",
            frameHost: "evil.example.net",
            framePort: 7443,
            webViewURL: validURL,
            pairedOrigin: testOrigin
        ))

        // Different port rejected
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "https",
            frameHost: testRPId,
            framePort: 443,
            webViewURL: URL(string: "https://\(testRPId)/settings")!,
            pairedOrigin: testOrigin
        ))

        // Cross-RP signing rejected
        XCTAssertThrowsError(try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "https",
            frameHost: testRPId,
            framePort: 7443,
            webViewURL: validURL,
            pairedOrigin: testOrigin,
            requestedRPId: "other.example.com"
        ))

        // IP literal rejected
        XCTAssertNil(PasskeySecurityGate.parseHTTPSOrigin("https://127.0.0.1:7443"))
    }

    func testHandoffPathDetection() {
        XCTAssertTrue(PasskeySecurityGate.isHandoffOrApprovalPath("/auth/app/approve/abc"))
        XCTAssertTrue(PasskeySecurityGate.isHandoffOrApprovalPath("/auth/app/confirm/xyz"))
        XCTAssertTrue(PasskeySecurityGate.isHandoffOrApprovalPath("/send/review/123"))
        XCTAssertTrue(PasskeySecurityGate.isHandoffOrApprovalPath("/signin"))
        XCTAssertFalse(PasskeySecurityGate.isHandoffOrApprovalPath("/settings"))
        XCTAssertFalse(PasskeySecurityGate.isHandoffOrApprovalPath("/artifacts"))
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

    func testBridgeScriptContainsOriginLockAndArtifactGuard() {
        let script = PasskeyBridgeScript.build(hubOrigin: testOrigin)
        XCTAssertTrue(script.contains("window !== window.top || window.location.origin !== HUB_ORIGIN"))
        XCTAssertTrue(script.contains("path === \"/a\""))
        XCTAssertTrue(script.contains("__MIXTAPE_NATIVE_PASSKEY__"))
        XCTAssertTrue(script.contains("onHandoffDone"))
        XCTAssertTrue(script.contains("mixtapeNoLocalPasskey = true"))
    }
}
