import CryptoKit
import Foundation

/// Unpadded base64url encoder/decoder matching WebAuthn Level 2 wire format.
enum Base64URL {
    static func encode(_ data: Data) -> String {
        data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }

    static func decode(_ string: String) -> Data? {
        let trimmed = string.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return Data() }
        // Reject characters outside the base64url alphabet (plus optional '=' padding).
        for scalar in trimmed.unicodeScalars {
            let v = scalar.value
            let ok = (v >= 65 && v <= 90)   // A-Z
                || (v >= 97 && v <= 122)    // a-z
                || (v >= 48 && v <= 57)     // 0-9
                || v == 45                  // -
                || v == 95                  // _
                || v == 61                  // =
            if !ok { return nil }
        }
        var standard = trimmed
            .replacingOccurrences(of: "-", with: "+")
            .replacingOccurrences(of: "_", with: "/")
        let remainder = standard.count % 4
        switch remainder {
        case 0:
            break
        case 2:
            standard.append("==")
        case 3:
            standard.append("=")
        default:
            return nil
        }
        return Data(base64Encoded: standard)
    }
}

/// Minimal deterministic CBOR encoder (RFC 8949) for WebAuthn COSE_Key and attestationObject.
struct CBOREncoder {
    private(set) var data = Data()

    mutating func writeHeader(majorType: UInt8, value: UInt64) {
        let major = majorType << 5
        if value < 24 {
            data.append(major | UInt8(value))
        } else if value <= UInt64(UInt8.max) {
            data.append(major | 24)
            data.append(UInt8(value))
        } else if value <= UInt64(UInt16.max) {
            data.append(major | 25)
            var be = UInt16(value).bigEndian
            withUnsafeBytes(of: &be) { data.append(contentsOf: $0) }
        } else if value <= UInt64(UInt32.max) {
            data.append(major | 26)
            var be = UInt32(value).bigEndian
            withUnsafeBytes(of: &be) { data.append(contentsOf: $0) }
        } else {
            data.append(major | 27)
            var be = value.bigEndian
            withUnsafeBytes(of: &be) { data.append(contentsOf: $0) }
        }
    }

    mutating func writeInt(_ value: Int64) {
        if value >= 0 {
            writeHeader(majorType: 0, value: UInt64(value))
        } else {
            // Major type 1 encodes -1 - n. Avoid signed overflow for Int64.min.
            let magnitude = UInt64(bitPattern: -(value &+ 1))
            writeHeader(majorType: 1, value: magnitude)
        }
    }

    mutating func writeBytes(_ bytes: Data) {
        writeHeader(majorType: 2, value: UInt64(bytes.count))
        data.append(bytes)
    }

    mutating func writeText(_ text: String) {
        let utf8 = Data(text.utf8)
        writeHeader(majorType: 3, value: UInt64(utf8.count))
        data.append(utf8)
    }

    mutating func writeMapHeader(count: Int) {
        writeHeader(majorType: 5, value: UInt64(count))
    }
}

/// Structured authenticator error mapped to WebAuthn `DOMException` names over the WKWebView bridge.
enum PasskeyError: Error, Equatable, LocalizedError {
    case security(String)
    case invalidInput(String)
    case notSupported(String)
    case invalidState(String)
    case noLocalCredential
    case notAllowed(String)
    case store(String)

    var code: String {
        switch self {
        case .security: return "security_error"
        case .invalidInput: return "invalid_input"
        case .notSupported: return "not_supported"
        case .invalidState: return "invalid_state"
        case .noLocalCredential: return "no_local_credential"
        case .notAllowed: return "not_allowed"
        case .store: return "store_error"
        }
    }

    var domName: String {
        switch self {
        case .security: return "SecurityError"
        case .invalidInput: return "TypeError"
        case .notSupported: return "NotSupportedError"
        case .invalidState: return "InvalidStateError"
        case .noLocalCredential, .notAllowed: return "NotAllowedError"
        case .store: return "UnknownError"
        }
    }

    var message: String {
        switch self {
        case .security(let m),
             .invalidInput(let m),
             .notSupported(let m),
             .invalidState(let m),
             .notAllowed(let m),
             .store(let m):
            return m
        case .noLocalCredential:
            return "No local iOS passkey enrolled."
        }
    }

    var errorDescription: String? { message }

    func toIPCErrorDictionary() -> [String: Any] {
        [
            "ok": false,
            "error": message,
            "code": code,
            "domName": domName,
        ]
    }
}

/// Pure-Swift WebAuthn ES256 (P-256, COSE alg -7) wire codec compatible with `webauthn-rs`
/// and `mixtape-verify`.
enum WebAuthnCodec {
    static let coseAlgES256: Int64 = -7
    /// UP (0x01) | UV (0x04) | AT (0x40)
    static let flagsCreate: UInt8 = 0x45
    /// UP (0x01) | UV (0x04)
    static let flagsGet: UInt8 = 0x05
    static let credentialIDLength = 32
    static let maxChallengeLength = 4096

    struct CollectedClientData: Encodable {
        let type: String
        let challenge: String
        let origin: String
        let crossOrigin: Bool
    }

    struct AssertionPayload {
        let authData: Data
        let clientDataJSON: Data
        let signedPayload: Data
    }

    /// Validates a base64url challenge and returns its canonical unpadded base64url form.
    static func validateChallenge(_ raw: String) throws -> String {
        guard let bytes = Base64URL.decode(raw),
              !bytes.isEmpty,
              bytes.count <= maxChallengeLength
        else {
            throw PasskeyError.invalidInput("Challenge must be valid base64url between 1 and 4096 bytes.")
        }
        return Base64URL.encode(bytes)
    }

    /// Encodes a 65-byte uncompressed SEC1 P-256 public key (`0x04 || x(32) || y(32)`)
    /// into a canonical CBOR `COSE_Key` map: `{ 1: 2, 3: -7, -1: 1, -2: x, -3: y }`.
    static func encodeES256COSEKey(uncompressedSEC1: Data) throws -> Data {
        guard uncompressedSEC1.count == 65, uncompressedSEC1[uncompressedSEC1.startIndex] == 0x04 else {
            throw PasskeyError.store("Unexpected P-256 public key format.")
        }
        let xStart = uncompressedSEC1.index(after: uncompressedSEC1.startIndex)
        let yStart = uncompressedSEC1.index(xStart, offsetBy: 32)
        let x = Data(uncompressedSEC1[xStart..<yStart])
        let y = Data(uncompressedSEC1[yStart..<uncompressedSEC1.endIndex])
        return try encodeES256COSEKey(x: x, y: y)
    }

    /// Encodes P-256 coordinates `(x, y)` into a canonical CBOR `COSE_Key` map.
    static func encodeES256COSEKey(x: Data, y: Data) throws -> Data {
        guard x.count == 32, y.count == 32 else {
            throw PasskeyError.store("Unexpected P-256 coordinate length.")
        }
        var enc = CBOREncoder()
        enc.writeMapHeader(count: 5)
        enc.writeInt(1); enc.writeInt(2)            // kty: EC2
        enc.writeInt(3); enc.writeInt(coseAlgES256) // alg: ES256 (-7)
        enc.writeInt(-1); enc.writeInt(1)           // crv: P-256
        enc.writeInt(-2); enc.writeBytes(x)         // x coordinate
        enc.writeInt(-3); enc.writeBytes(y)         // y coordinate
        return enc.data
    }

    /// Builds WebAuthn registration `authData`:
    /// `SHA256(rpId) || flags(0x45) || signCount(BE u32) || zeroAAGUID(16) || credIdLen(BE u16) || credId || cosePubKey`.
    static func buildCreateAuthData(
        rpId: String,
        credentialId: Data,
        cosePublicKey: Data,
        signCount: UInt32 = 0
    ) throws -> Data {
        guard credentialId.count <= Int(UInt16.max) else {
            throw PasskeyError.store("Credential ID length overflow.")
        }
        var out = Data(capacity: 32 + 1 + 4 + 16 + 2 + credentialId.count + cosePublicKey.count)
        let rpHash = SHA256.hash(data: Data(rpId.utf8))
        out.append(contentsOf: rpHash)
        out.append(flagsCreate)
        var countBE = signCount.bigEndian
        withUnsafeBytes(of: &countBE) { out.append(contentsOf: $0) }
        out.append(Data(repeating: 0, count: 16)) // Zero AAGUID for none attestation
        var lenBE = UInt16(credentialId.count).bigEndian
        withUnsafeBytes(of: &lenBE) { out.append(contentsOf: $0) }
        out.append(credentialId)
        out.append(cosePublicKey)
        return out
    }

    /// Builds WebAuthn assertion `authData`:
    /// `SHA256(rpId) || flags(0x05) || signCount(BE u32)`.
    static func buildGetAuthData(rpId: String, signCount: UInt32) -> Data {
        var out = Data(capacity: 37)
        let rpHash = SHA256.hash(data: Data(rpId.utf8))
        out.append(contentsOf: rpHash)
        out.append(flagsGet)
        var countBE = signCount.bigEndian
        withUnsafeBytes(of: &countBE) { out.append(contentsOf: $0) }
        return out
    }

    /// Encodes `attestationObject = CBOR({ "fmt": "none", "attStmt": {}, "authData": authData })`.
    static func encodeNoneAttestationObject(authData: Data) -> Data {
        var enc = CBOREncoder()
        enc.writeMapHeader(count: 3)
        enc.writeText("fmt"); enc.writeText("none")
        enc.writeText("attStmt"); enc.writeMapHeader(count: 0)
        enc.writeText("authData"); enc.writeBytes(authData)
        return enc.data
    }

    /// Encodes `CollectedClientData` JSON without escaped forward slashes.
    static func encodeClientDataJSON(
        type: String,
        challengeB64: String,
        origin: String
    ) throws -> Data {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.withoutEscapingSlashes]
        let payload = CollectedClientData(
            type: type,
            challenge: challengeB64,
            origin: origin,
            crossOrigin: false
        )
        do {
            return try encoder.encode(payload)
        } catch {
            throw PasskeyError.store("Could not encode clientDataJSON.")
        }
    }

    /// Builds assertion `authData`, `clientDataJSON`, and the exact `authData || SHA256(clientDataJSON)`
    /// payload signed by ECDSA P-256 (`ecdsaSignatureMessageX962SHA256`).
    static func buildAssertionPayload(
        canonicalOrigin: String,
        rpId: String,
        challengeB64: String,
        signCount: UInt32
    ) throws -> AssertionPayload {
        let authData = buildGetAuthData(rpId: rpId, signCount: signCount)
        let clientDataJSON = try encodeClientDataJSON(
            type: "webauthn.get",
            challengeB64: challengeB64,
            origin: canonicalOrigin
        )
        let clientDataHash = SHA256.hash(data: clientDataJSON)
        var signedPayload = Data(capacity: authData.count + 32)
        signedPayload.append(authData)
        signedPayload.append(contentsOf: clientDataHash)
        return AssertionPayload(
            authData: authData,
            clientDataJSON: clientDataJSON,
            signedPayload: signedPayload
        )
    }
}

/// Fail-closed origin, artifact-path, frame, and RP-ID security gate matching `desktop/src/hub_window.rs`.
enum PasskeySecurityGate {
    struct OriginTuple: Equatable {
        let scheme: String
        let host: String
        let port: Int

        var canonicalString: String {
            port == 443 ? "\(scheme)://\(host)" : "\(scheme)://\(host):\(port)"
        }
    }

    struct VerifiedOrigin: Equatable {
        let canonicalOrigin: String
        let rpId: String
    }

    /// Parses a strict HTTPS canonical origin (`https://domain[:port]`, no IP literals, no userinfo).
    static func parseHTTPSOrigin(_ raw: String) -> OriginTuple? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, let url = URL(string: trimmed) else { return nil }
        return parseHTTPSOrigin(url: url, requireExactOriginOnly: false)
    }

    /// Extracts an HTTPS `OriginTuple` from a URL, rejecting non-HTTPS schemes, userinfo,
    /// missing hosts, and IP literals.
    static func parseHTTPSOrigin(url: URL, requireExactOriginOnly: Bool = false) -> OriginTuple? {
        guard let components = URLComponents(url: url, resolvingAgainstBaseURL: true),
              let rawScheme = components.scheme?.lowercased(),
              rawScheme == "https",
              components.user == nil,
              components.password == nil,
              let rawHost = components.host?.lowercased(),
              !rawHost.isEmpty,
              !isIPLiteral(rawHost)
        else {
            return nil
        }
        if requireExactOriginOnly {
            let path = components.path
            if (!path.isEmpty && path != "/") || components.query != nil || components.fragment != nil {
                return nil
            }
        }
        let port = normalizedHTTPSPort(components.port)
        return OriginTuple(scheme: "https", host: rawHost, port: port)
    }

    static func normalizedHTTPSPort(_ port: Int?) -> Int {
        guard let p = port, p > 0 else { return 443 }
        return p
    }

    /// Returns true when `url` is strictly HTTPS and matches `pairedOrigin`'s exact scheme, host, and port.
    static func matchesPairedOrigin(url: URL, pairedOrigin: String?) -> Bool {
        guard let pairedOrigin,
              let expected = parseHTTPSOrigin(pairedOrigin),
              let actual = parseHTTPSOrigin(url: url)
        else {
            return false
        }
        return actual == expected
    }

    /// Normalizes a URL path for fail-closed security checks:
    /// percent-decodes (iteratively, handling invalid `%` sequences safely), normalizes backslashes,
    /// lowercases, collapses repeated slashes, and lexically resolves `.` and `..` segments.
    static func normalizePath(_ rawPath: String) -> String {
        let withoutQuery = rawPath.split(separator: "?", maxSplits: 1, omittingEmptySubsequences: false)
            .first.map(String.init) ?? rawPath
        let withoutFragment = withoutQuery.split(separator: "#", maxSplits: 1, omittingEmptySubsequences: false)
            .first.map(String.init) ?? withoutQuery

        var decoded = withoutFragment
        for _ in 0..<3 {
            let next = percentDecode(decoded)
            if next == decoded { break }
            decoded = next
        }

        let unified = decoded
            .replacingOccurrences(of: "\\", with: "/")
            .lowercased()

        var segments: [String] = []
        for part in unified.split(separator: "/", omittingEmptySubsequences: true) {
            if part == "." {
                continue
            } else if part == ".." {
                if !segments.isEmpty {
                    segments.removeLast()
                }
            } else {
                segments.append(String(part))
            }
        }
        return "/" + segments.joined(separator: "/")
    }

    /// Returns true for user/agent-authored artifact or board preview paths
    /// (`/a`, `/a/*`, `/s`, `/s/*`, `/board/preview`, `/board/preview/*`)
    /// where passkey IPC must always stay disabled.
    static func isUntrustedArtifactPath(_ path: String) -> Bool {
        let p = normalizePath(path)
        return p == "/a" || p.hasPrefix("/a/")
            || p == "/s" || p.hasPrefix("/s/")
            || p == "/board/preview" || p.hasPrefix("/board/preview/")
    }

    /// Checks a URL's raw percent-encoded path, decoded path, and standardized path
    /// against untrusted artifact prefixes.
    static func isUntrustedArtifactURL(_ url: URL) -> Bool {
        if isUntrustedArtifactPath(url.path) || isUntrustedArtifactPath(url.standardized.path) {
            return true
        }
        if let rawPath = URLComponents(url: url, resolvingAgainstBaseURL: true)?.percentEncodedPath,
           isUntrustedArtifactPath(rawPath)
        {
            return true
        }
        return false
    }

    /// Returns true for paired-hub sign-in / hand-off / approval paths that open inside
    /// an in-app `SFSafariViewController` sheet for one-time 1Password / iCloud Keychain bootstrap.
    static func isHandoffOrApprovalPath(_ path: String) -> Bool {
        let p = normalizePath(path)
        return p == "/auth/app" || p.hasPrefix("/auth/app/")
            || p == "/send" || p.hasPrefix("/send/")
            || p == "/signin" || p.hasPrefix("/signin/")
    }

    /// Validates that a URL is safe to pass to `SFSafariViewController` (HTTP/HTTPS with a non-empty host).
    static func isValidSafariSheetURL(_ url: URL) -> Bool {
        let scheme = url.scheme?.lowercased() ?? ""
        guard scheme == "https" || scheme == "http" else { return false }
        guard let host = url.host, !host.isEmpty else { return false }
        return true
    }

    /// Decides whether a programmatic popup (`window.open` / `navigationType == .other`)
    /// from the Hub WKWebView is permitted to auto-present `SFSafariViewController`.
    static func shouldAllowProgrammaticPopup(
        url: URL,
        sourceIsMainFrame: Bool,
        pairedOrigin: String?
    ) -> Bool {
        guard sourceIsMainFrame else { return false }
        guard matchesPairedOrigin(url: url, pairedOrigin: pairedOrigin) else { return false }
        if isUntrustedArtifactURL(url) { return false }
        let rawPath = URLComponents(url: url, resolvingAgainstBaseURL: true)?.percentEncodedPath ?? url.path
        return isHandoffOrApprovalPath(url.path) && isHandoffOrApprovalPath(rawPath)
    }

    /// Fail-closed gate invoked before every passkey IPC call.
    static func verifyIPCRequest(
        isMainFrame: Bool,
        frameScheme: String,
        frameHost: String,
        framePort: Int,
        frameURL: URL?,
        webViewURL: URL?,
        pairedOrigin: String?,
        requestedRPId: String? = nil
    ) throws -> VerifiedOrigin {
        guard isMainFrame else {
            throw PasskeyError.security("Passkey IPC is restricted to the main frame.")
        }
        guard let pairedOrigin, let expected = parseHTTPSOrigin(pairedOrigin) else {
            throw PasskeyError.security("No valid HTTPS paired hub origin is active.")
        }
        let actualFrame = OriginTuple(
            scheme: frameScheme.lowercased(),
            host: frameHost.lowercased(),
            port: normalizedHTTPSPort(framePort)
        )
        guard actualFrame == expected else {
            throw PasskeyError.security("Frame origin does not match the paired hub.")
        }
        guard let fURL = frameURL,
              let actualFrameURLOrigin = parseHTTPSOrigin(url: fURL),
              actualFrameURLOrigin == expected
        else {
            throw PasskeyError.security("Frame URL does not match the paired hub.")
        }
        if isUntrustedArtifactURL(fURL) {
            throw PasskeyError.security("Passkey IPC is disabled on artifact pages.")
        }
        guard let url = webViewURL, let actualURLOrigin = parseHTTPSOrigin(url: url), actualURLOrigin == expected else {
            throw PasskeyError.security("Webview URL does not match the paired hub.")
        }
        if isUntrustedArtifactURL(url) {
            throw PasskeyError.security("Passkey IPC is disabled on artifact pages.")
        }
        if let rawRP = requestedRPId?.trimmingCharacters(in: .whitespacesAndNewlines), !rawRP.isEmpty {
            let rp = rawRP.lowercased()
            guard rp == expected.host else {
                throw PasskeyError.security("RP ID '\(rp)' does not match paired hub host '\(expected.host)'.")
            }
        }
        return VerifiedOrigin(canonicalOrigin: expected.canonicalString, rpId: expected.host)
    }

    /// Validates a canonical HTTPS origin + optional RP ID directly for authenticator calls.
    static func validateOriginAndRP(origin: String, requestedRPId: String?) throws -> VerifiedOrigin {
        guard let url = URL(string: origin.trimmingCharacters(in: .whitespacesAndNewlines)),
              let parsed = parseHTTPSOrigin(url: url, requireExactOriginOnly: true),
              parsed.canonicalString == origin.trimmingCharacters(in: .whitespacesAndNewlines)
        else {
            throw PasskeyError.security("Origin must be an exact canonical HTTPS domain origin.")
        }
        if let rawRP = requestedRPId?.trimmingCharacters(in: .whitespacesAndNewlines), !rawRP.isEmpty {
            let rp = rawRP.lowercased()
            guard rp == parsed.host else {
                throw PasskeyError.security("RP ID '\(rp)' does not match origin host '\(parsed.host)'.")
            }
        }
        return VerifiedOrigin(canonicalOrigin: parsed.canonicalString, rpId: parsed.host)
    }

    private static func percentDecode(_ input: String) -> String {
        let bytes = Array(input.utf8)
        var out = [UInt8]()
        out.reserveCapacity(bytes.count)
        var i = 0
        while i < bytes.count {
            if bytes[i] == 0x25, i + 2 < bytes.count,
               let hi = hexNibble(bytes[i + 1]),
               let lo = hexNibble(bytes[i + 2])
            {
                out.append((hi << 4) | lo)
                i += 3
            } else {
                out.append(bytes[i])
                i += 1
            }
        }
        return String(decoding: out, as: UTF8.self)
    }

    private static func hexNibble(_ byte: UInt8) -> UInt8? {
        switch byte {
        case 48...57: return byte - 48       // 0-9
        case 65...70: return byte - 65 + 10  // A-F
        case 97...102: return byte - 97 + 10 // a-f
        default: return nil
        }
    }

    private static func isIPLiteral(_ host: String) -> Bool {
        let stripped = host.trimmingCharacters(in: CharacterSet(charactersIn: "[]"))
        var ipv4 = in_addr()
        if inet_pton(AF_INET, stripped, &ipv4) == 1 {
            return true
        }
        var ipv6 = in6_addr()
        if inet_pton(AF_INET6, stripped, &ipv6) == 1 {
            return true
        }
        return host.contains(":")
    }
}
