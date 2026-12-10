import Foundation
import LocalAuthentication
import Security

/// Wire DTOs matching `desktop/src/passkey.rs` and `crates/mixtape-web/static/passkey.js`.
struct PasskeyRPEntity: Codable, Equatable {
    let id: String?
    let name: String?
}

struct PasskeyUserEntity: Codable, Equatable {
    let id: String?
    let name: String?
    let displayName: String?
}

struct PasskeyCredParam: Codable, Equatable {
    let type: String
    let alg: Int64
}

struct PasskeyCredentialDescriptor: Codable, Equatable {
    let id: String
    let type: String?
}

struct CreatePasskeyOptions: Codable, Equatable {
    let challenge: String
    let rp: PasskeyRPEntity?
    let user: PasskeyUserEntity?
    let pubKeyCredParams: [PasskeyCredParam]
    let excludeCredentials: [PasskeyCredentialDescriptor]
    let timeout: UInt64?

    init(
        challenge: String,
        rp: PasskeyRPEntity? = nil,
        user: PasskeyUserEntity? = nil,
        pubKeyCredParams: [PasskeyCredParam] = [],
        excludeCredentials: [PasskeyCredentialDescriptor] = [],
        timeout: UInt64? = nil
    ) {
        self.challenge = challenge
        self.rp = rp
        self.user = user
        self.pubKeyCredParams = pubKeyCredParams
        self.excludeCredentials = excludeCredentials
        self.timeout = timeout
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        challenge = try c.decode(String.self, forKey: .challenge)
        rp = try c.decodeIfPresent(PasskeyRPEntity.self, forKey: .rp)
        user = try c.decodeIfPresent(PasskeyUserEntity.self, forKey: .user)
        pubKeyCredParams = try c.decodeIfPresent([PasskeyCredParam].self, forKey: .pubKeyCredParams) ?? []
        excludeCredentials = try c.decodeIfPresent([PasskeyCredentialDescriptor].self, forKey: .excludeCredentials) ?? []
        timeout = try c.decodeIfPresent(UInt64.self, forKey: .timeout)
    }
}

struct GetPasskeyOptions: Codable, Equatable {
    let challenge: String
    let rpId: String?
    let allowCredentials: [PasskeyCredentialDescriptor]
    let userVerification: String?
    let timeout: UInt64?

    init(
        challenge: String,
        rpId: String? = nil,
        allowCredentials: [PasskeyCredentialDescriptor] = [],
        userVerification: String? = nil,
        timeout: UInt64? = nil
    ) {
        self.challenge = challenge
        self.rpId = rpId
        self.allowCredentials = allowCredentials
        self.userVerification = userVerification
        self.timeout = timeout
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        challenge = try c.decode(String.self, forKey: .challenge)
        rpId = try c.decodeIfPresent(String.self, forKey: .rpId)
        allowCredentials = try c.decodeIfPresent([PasskeyCredentialDescriptor].self, forKey: .allowCredentials) ?? []
        userVerification = try c.decodeIfPresent(String.self, forKey: .userVerification)
        timeout = try c.decodeIfPresent(UInt64.self, forKey: .timeout)
    }
}

struct PasskeyStatusResponse: Codable, Equatable {
    let available: Bool
    let backend: String
    let hasCredential: Bool
    let credentialBackend: String?
    let credentialCount: Int

    func toDictionary() -> [String: Any] {
        var dict: [String: Any] = [
            "available": available,
            "backend": backend,
            "hasCredential": hasCredential,
            "credentialCount": credentialCount,
        ]
        if let credentialBackend {
            dict["credentialBackend"] = credentialBackend
        } else {
            dict["credentialBackend"] = NSNull()
        }
        return dict
    }
}

struct AttestationResponsePayload: Codable, Equatable {
    let attestationObject: String
    let clientDataJSON: String
    let transports: [String]
}

struct CreatePasskeyResponse: Codable, Equatable {
    let id: String
    let rawId: String
    let type: String
    let response: AttestationResponsePayload

    func toDictionary() -> [String: Any] {
        [
            "id": id,
            "rawId": rawId,
            "type": type,
            "response": [
                "attestationObject": response.attestationObject,
                "clientDataJSON": response.clientDataJSON,
                "transports": response.transports,
            ],
        ]
    }
}

struct AssertionResponsePayload: Codable, Equatable {
    let authenticatorData: String
    let clientDataJSON: String
    let signature: String
    let userHandle: String?
}

struct GetPasskeyResponse: Codable, Equatable {
    let id: String
    let rawId: String
    let type: String
    let response: AssertionResponsePayload

    func toDictionary() -> [String: Any] {
        var resp: [String: Any] = [
            "authenticatorData": response.authenticatorData,
            "clientDataJSON": response.clientDataJSON,
            "signature": response.signature,
        ]
        resp["userHandle"] = response.userHandle ?? NSNull()
        return [
            "id": id,
            "rawId": rawId,
            "type": type,
            "response": resp,
        ]
    }
}

/// Non-secret metadata stored per RP in the app's private Keychain (NOT shared with the Safari
/// extension access group). Reading metadata never touches private keys and never prompts Face ID.
struct StoredPasskeyRecord: Codable, Equatable {
    let credentialId: String
    let rpId: String
    let userId: String?
    let publicKeyCose: String
    let keyTag: String
    var signCount: UInt32
    let backend: String
    let createdAt: UInt64
    let requiresBiometryOnly: Bool?
}

/// Result of looking up a passkey private signing key in the Keychain.
enum SigningKeyLookupResult {
    case found(SecKey)
    case failure(OSStatus)
}

/// FIFO async gate ensuring at most one passkey `create` or `get` ceremony executes at a time
/// across `await` suspension points so concurrent `get()` calls never reuse the same `signCount`.
private actor AsyncSerialGate {
    private var isLocked = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func acquire() async {
        if !isLocked {
            isLocked = true
            return
        }
        await withCheckedContinuation { continuation in
            waiters.append(continuation)
        }
    }

    func release() {
        if !waiters.isEmpty {
            let next = waiters.removeFirst()
            next.resume()
        } else {
            isLocked = false
        }
    }
}

/// Injectable local user verification provider (Face ID / Touch ID / device passcode in production;
/// deterministic stub in unit tests).
protocol PasskeyUserVerificationProvider: Sendable {
    func verifyUser(reason: String, preferBiometryOnly: Bool) async throws -> LAContext?
}

/// Production `LAContext` provider requiring fresh biometric / device passcode verification on
/// physical devices before every create and sign.
final class LiveUserVerificationProvider: PasskeyUserVerificationProvider {
    static let shared = LiveUserVerificationProvider()

    func verifyUser(reason: String, preferBiometryOnly: Bool) async throws -> LAContext? {
        let context = LAContext()
        context.localizedFallbackTitle = "Use Passcode"
        context.touchIDAuthenticationAllowableReuseDuration = 0

        let policy: LAPolicy = preferBiometryOnly
            ? .deviceOwnerAuthenticationWithBiometrics
            : .deviceOwnerAuthentication

        var authError: NSError?
        let canEvalPrimary = context.canEvaluatePolicy(policy, error: &authError)

        let effectivePolicy: LAPolicy
        if canEvalPrimary {
            effectivePolicy = policy
        } else if preferBiometryOnly, context.canEvaluatePolicy(.deviceOwnerAuthentication, error: &authError) {
            effectivePolicy = .deviceOwnerAuthentication
        } else {
            #if targetEnvironment(simulator)
            // On a fresh iOS Simulator without Face ID / passcode enrolled, allow Simulator
            // verification flows without failing on LAError.passcodeNotSet. Physical devices
            // always fail closed below.
            return nil
            #else
            throw PasskeyError.notAllowed(
                "Face ID, Touch ID, or a device passcode is required to use Mixtape passkeys."
            )
            #endif
        }

        do {
            let ok = try await context.evaluatePolicy(effectivePolicy, localizedReason: reason)
            guard ok else {
                throw PasskeyError.notAllowed("Authentication was not completed.")
            }
            return context
        } catch let error as PasskeyError {
            throw error
        } catch let laError as LAError {
            switch laError.code {
            case .userCancel, .appCancel, .systemCancel:
                throw PasskeyError.notAllowed("Authentication was cancelled.")
            default:
                throw PasskeyError.notAllowed("Authentication failed.")
            }
        } catch {
            throw PasskeyError.notAllowed("Authentication failed.")
        }
    }
}

/// Native iOS WebAuthn ES256 authenticator backed by the Secure Enclave on physical devices
/// and the app's private Keychain on iOS Simulator.
final class NativePasskeyAuthenticator {
    static let backendName = "ios-secure-enclave"
    static let shared = NativePasskeyAuthenticator(bundle: .main)

    private enum AccessGroupMode {
        case fixed(String?)
        case runtimePrivate(bundle: Bundle, prefixProvider: () -> String?)
    }

    private let metadataService: String
    private let keyTagPrefix: String
    private let accessGroupMode: AccessGroupMode
    private let userVerification: PasskeyUserVerificationProvider
    private let signingKeyLookupOverride: ((String, LAContext?) -> SigningKeyLookupResult)?
    private let stateLock = NSLock()
    private let accessGroupLock = NSLock()
    private var cachedRuntimeAccessGroup: String?
    private let ceremonyGate = AsyncSerialGate()

    /// Production initializer that resolves the app-private Keychain access group
    /// (`"<TEAM_ID>.<bundleId>.passkeys"`) at runtime from the real App Identifier Prefix.
    init(
        metadataService: String = "dev.mixtape.ios.passkey.meta",
        keyTagPrefix: String = "dev.mixtape.ios.passkey.key.",
        bundle: Bundle,
        userVerification: PasskeyUserVerificationProvider = LiveUserVerificationProvider.shared,
        prefixProvider: @escaping () -> String? = NativePasskeyAuthenticator.probeAppIdentifierPrefix,
        signingKeyLookupOverride: ((String, LAContext?) -> SigningKeyLookupResult)? = nil
    ) {
        self.metadataService = metadataService
        self.keyTagPrefix = keyTagPrefix
        self.accessGroupMode = .runtimePrivate(bundle: bundle, prefixProvider: prefixProvider)
        self.userVerification = userVerification
        self.signingKeyLookupOverride = signingKeyLookupOverride
    }

    /// Initializer with an explicit Keychain access group (primarily for isolated unit tests).
    init(
        metadataService: String = "dev.mixtape.ios.passkey.meta",
        keyTagPrefix: String = "dev.mixtape.ios.passkey.key.",
        accessGroup: String?,
        userVerification: PasskeyUserVerificationProvider = LiveUserVerificationProvider.shared,
        signingKeyLookupOverride: ((String, LAContext?) -> SigningKeyLookupResult)? = nil
    ) {
        self.metadataService = metadataService
        self.keyTagPrefix = keyTagPrefix
        self.accessGroupMode = .fixed(accessGroup)
        self.userVerification = userVerification
        self.signingKeyLookupOverride = signingKeyLookupOverride
    }

    /// Extracts the `<TEAM_ID>` App Identifier Prefix (the segment before the first `.`)
    /// from a Keychain `kSecAttrAccessGroup` attribute such as `"ABCDE12345.dev.mixtape.ios"`.
    static func extractAppIdentifierPrefix(fromAccessGroup raw: String) -> String? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let dotIndex = trimmed.firstIndex(of: ".") else {
            return nil
        }
        let prefix = String(trimmed[..<dotIndex])
        let rest = String(trimmed[trimmed.index(after: dotIndex)...])
        guard !prefix.isEmpty, !rest.isEmpty else {
            return nil
        }
        guard isValidAppIdentifierPrefix(prefix) else {
            return nil
        }
        return prefix
    }

    /// Composes `"<prefix>.<bundleId>.passkeys"` from a runtime App Identifier Prefix and
    /// bundle-id suffix (avoiding double-prefixing if `suffix` already starts with `prefix.`).
    static func composePrivateAccessGroup(prefix: String?, suffix: String?) -> String? {
        guard let rawPrefix = prefix?.trimmingCharacters(in: .whitespacesAndNewlines),
              isValidAppIdentifierPrefix(rawPrefix),
              let rawSuffix = suffix?.trimmingCharacters(in: .whitespacesAndNewlines),
              !rawSuffix.isEmpty,
              !rawSuffix.contains("$("),
              !rawSuffix.contains(where: { $0.isWhitespace })
        else {
            return nil
        }
        if rawSuffix.hasPrefix("\(rawPrefix).") {
            return rawSuffix
        }
        return "\(rawPrefix).\(rawSuffix)"
    }

    /// Reads the unprefixed private Keychain group suffix from `Info.plist`
    /// (`MixtapePasskeyKeychainGroup` = `$(MIXTAPE_BUNDLE_ID).passkeys`) or falls back
    /// to `<bundleIdentifier>.passkeys`.
    static func privateAccessGroupSuffix(bundle: Bundle = .main) -> String? {
        if let raw = bundle.object(forInfoDictionaryKey: "MixtapePasskeyKeychainGroup") as? String {
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty, !trimmed.contains("$(") {
                return trimmed
            }
        }
        if let bundleId = bundle.bundleIdentifier?.trimmingCharacters(in: .whitespacesAndNewlines),
           !bundleId.isEmpty
        {
            return "\(bundleId).passkeys"
        }
        return nil
    }

    /// Probes the real `<TEAM_ID>` App Identifier Prefix at runtime by reading `kSecAttrAccessGroup`
    /// from a temporary non-sensitive Keychain item (immediately deleted).
    ///
    /// `$(AppIdentifierPrefix)` does not expand in `Info.plist` (it becomes `""`), which would
    /// cause `-34018` (`errSecMissingEntitlement`) on physical iPhones / TestFlight.
    static func probeAppIdentifierPrefix() -> String? {
        let baseQuery: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: "dev.mixtape.ios.passkey.prefix-probe",
            kSecAttrAccount as String: "app-identifier-prefix",
            kSecAttrSynchronizable as String: kCFBooleanFalse as Any,
        ]

        defer {
            SecItemDelete(baseQuery as CFDictionary)
        }

        var readQuery = baseQuery
        readQuery[kSecReturnAttributes as String] = kCFBooleanTrue
        readQuery[kSecMatchLimit as String] = kSecMatchLimitOne

        var existing: CFTypeRef?
        if SecItemCopyMatching(readQuery as CFDictionary, &existing) == errSecSuccess,
           let attrs = existing as? [String: Any],
           let group = attrs[kSecAttrAccessGroup as String] as? String
        {
            return extractAppIdentifierPrefix(fromAccessGroup: group)
        }

        var addQuery = baseQuery
        addQuery[kSecValueData as String] = Data()
        addQuery[kSecAttrAccessible as String] = kSecAttrAccessibleWhenUnlockedThisDeviceOnly
        addQuery[kSecReturnAttributes as String] = kCFBooleanTrue

        var added: CFTypeRef?
        let addStatus = SecItemAdd(addQuery as CFDictionary, &added)
        if addStatus == errSecSuccess,
           let attrs = added as? [String: Any],
           let group = attrs[kSecAttrAccessGroup as String] as? String
        {
            return extractAppIdentifierPrefix(fromAccessGroup: group)
        }

        if addStatus == errSecSuccess || addStatus == errSecDuplicateItem {
            var retry: CFTypeRef?
            if SecItemCopyMatching(readQuery as CFDictionary, &retry) == errSecSuccess,
               let attrs = retry as? [String: Any],
               let group = attrs[kSecAttrAccessGroup as String] as? String
            {
                return extractAppIdentifierPrefix(fromAccessGroup: group)
            }
        }

        return nil
    }

    /// Resolves `"<TEAM_ID>.<bundleId>.passkeys"` using the runtime App Identifier Prefix and
    /// `MixtapePasskeyKeychainGroup` from `Info.plist`.
    static func defaultPrivateAccessGroup(
        bundle: Bundle = .main,
        prefixProvider: () -> String? = probeAppIdentifierPrefix
    ) -> String? {
        composePrivateAccessGroup(
            prefix: prefixProvider(),
            suffix: privateAccessGroupSuffix(bundle: bundle)
        )
    }

    private static func isValidAppIdentifierPrefix(_ prefix: String) -> Bool {
        guard !prefix.isEmpty else { return false }
        return prefix.unicodeScalars.allSatisfy { scalar in
            (scalar.value >= 48 && scalar.value <= 57)      // 0-9
                || (scalar.value >= 65 && scalar.value <= 90) // A-Z
                || (scalar.value >= 97 && scalar.value <= 122) // a-z
        }
    }

    private func resolvedAccessGroup() -> String? {
        switch accessGroupMode {
        case .fixed(let group):
            return group
        case .runtimePrivate(let bundle, let prefixProvider):
            accessGroupLock.lock()
            defer { accessGroupLock.unlock() }
            if let cached = cachedRuntimeAccessGroup {
                return cached
            }
            if let resolved = Self.defaultPrivateAccessGroup(bundle: bundle, prefixProvider: prefixProvider) {
                cachedRuntimeAccessGroup = resolved
                return resolved
            }
            return nil
        }
    }

    /// Returns status for `rpId` (optionally filtered to `allowIds`) without ever prompting Face ID.
    func status(rpId: String, allowIds: [String]? = nil) -> PasskeyStatusResponse {
        #if !targetEnvironment(simulator)
        guard resolvedAccessGroup() != nil else {
            return PasskeyStatusResponse(
                available: false,
                backend: Self.backendName,
                hasCredential: false,
                credentialBackend: nil,
                credentialCount: 0
            )
        }
        #endif
        let normalizedRP = rpId.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalizedRP.isEmpty else {
            return PasskeyStatusResponse(
                available: true,
                backend: Self.backendName,
                hasCredential: false,
                credentialBackend: nil,
                credentialCount: 0
            )
        }
        let records = withLock { loadRecords(rpId: normalizedRP) }
        let matched = matchingRecords(in: records, allowIds: allowIds ?? [])
        let hasCred = !matched.isEmpty
        return PasskeyStatusResponse(
            available: true,
            backend: Self.backendName,
            hasCredential: hasCred,
            credentialBackend: hasCred ? (matched.last?.backend ?? Self.backendName) : nil,
            credentialCount: records.count
        )
    }

    /// Creates a new hardware-backed ES256 passkey (`webauthn.create`).
    func create(origin: String, options: CreatePasskeyOptions) async throws -> CreatePasskeyResponse {
        await ceremonyGate.acquire()
        do {
            let response = try await performCreate(origin: origin, options: options)
            await ceremonyGate.release()
            return response
        } catch {
            await ceremonyGate.release()
            throw error
        }
    }

    private func performCreate(origin: String, options: CreatePasskeyOptions) async throws -> CreatePasskeyResponse {
        let verified = try PasskeySecurityGate.validateOriginAndRP(
            origin: origin,
            requestedRPId: options.rp?.id
        )
        let challengeB64 = try WebAuthnCodec.validateChallenge(options.challenge)

        let allowsES256 = options.pubKeyCredParams.contains {
            $0.type == "public-key" && $0.alg == WebAuthnCodec.coseAlgES256
        }
        guard allowsES256 else {
            throw PasskeyError.notSupported("Only ES256 (alg -7) passkeys are supported.")
        }

        // Validate and check excludeCredentials BEFORE triggering Face ID.
        let excludedIDs = try decodeCredentialDescriptors(options.excludeCredentials, field: "excludeCredentials")
        if !excludedIDs.isEmpty {
            let existing = withLock { loadRecords(rpId: verified.rpId) }
            if existing.contains(where: { rec in
                guard let decoded = Base64URL.decode(rec.credentialId) else { return false }
                return excludedIDs.contains(decoded)
            }) {
                throw PasskeyError.invalidState("A Mixtape iOS passkey for this hub is already enrolled.")
            }
        }

        // Require fresh Face ID / Touch ID / device passcode user verification before key creation.
        _ = try await userVerification.verifyUser(
            reason: "Save a Mixtape passkey for \(verified.rpId)",
            preferBiometryOnly: false
        )

        let credId = try randomBytes(count: WebAuthnCodec.credentialIDLength)
        let credIdB64 = Base64URL.encode(credId)
        let keyTag = keyTagPrefix + credIdB64

        let generated = try generateSigningKey(tag: keyTag)
        let cosePublicKey: Data
        let authData: Data
        let attestationObject: Data
        let clientDataJSON: Data
        do {
            cosePublicKey = try WebAuthnCodec.encodeES256COSEKey(uncompressedSEC1: generated.publicKeySEC1)
            authData = try WebAuthnCodec.buildCreateAuthData(
                rpId: verified.rpId,
                credentialId: credId,
                cosePublicKey: cosePublicKey,
                signCount: 0
            )
            attestationObject = WebAuthnCodec.encodeNoneAttestationObject(authData: authData)
            clientDataJSON = try WebAuthnCodec.encodeClientDataJSON(
                type: "webauthn.create",
                challengeB64: challengeB64,
                origin: verified.canonicalOrigin
            )
        } catch {
            deleteSigningKey(tag: keyTag)
            throw error
        }

        let userId = options.user?.id?.trimmingCharacters(in: .whitespacesAndNewlines)
        let record = StoredPasskeyRecord(
            credentialId: credIdB64,
            rpId: verified.rpId,
            userId: (userId?.isEmpty == false) ? userId : nil,
            publicKeyCose: Base64URL.encode(cosePublicKey),
            keyTag: keyTag,
            signCount: 0,
            backend: Self.backendName,
            createdAt: UInt64(Date().timeIntervalSince1970),
            requiresBiometryOnly: generated.biometryOnly
        )

        do {
            try withLock {
                var records = loadRecords(rpId: verified.rpId)
                if !excludedIDs.isEmpty, records.contains(where: { rec in
                    guard let decoded = Base64URL.decode(rec.credentialId) else { return false }
                    return excludedIDs.contains(decoded)
                }) {
                    throw PasskeyError.invalidState("A Mixtape iOS passkey for this hub is already enrolled.")
                }
                records.append(record)
                try saveRecords(records, rpId: verified.rpId)
            }
        } catch {
            deleteSigningKey(tag: keyTag)
            throw error
        }

        return CreatePasskeyResponse(
            id: credIdB64,
            rawId: credIdB64,
            type: "public-key",
            response: AttestationResponsePayload(
                attestationObject: Base64URL.encode(attestationObject),
                clientDataJSON: Base64URL.encode(clientDataJSON),
                transports: ["internal"]
            )
        )
    }

    /// Signs a WebAuthn assertion (`webauthn.get`).
    ///
    /// CRITICAL: If no local credential matches `rpId` / `allowCredentials`, immediately throws
    /// `PasskeyError.noLocalCredential` WITHOUT prompting Face ID so `passkey.js` can seamlessly
    /// hand off to 1Password / Safari.
    func get(origin: String, options: GetPasskeyOptions) async throws -> GetPasskeyResponse {
        await ceremonyGate.acquire()
        do {
            let response = try await performGet(origin: origin, options: options)
            await ceremonyGate.release()
            return response
        } catch {
            await ceremonyGate.release()
            throw error
        }
    }

    private func performGet(origin: String, options: GetPasskeyOptions) async throws -> GetPasskeyResponse {
        let verified = try PasskeySecurityGate.validateOriginAndRP(
            origin: origin,
            requestedRPId: options.rpId
        )
        let challengeB64 = try WebAuthnCodec.validateChallenge(options.challenge)
        let allowedIDs = try decodeCredentialDescriptors(options.allowCredentials, field: "allowCredentials")

        let matchedRecord: StoredPasskeyRecord? = withLock {
            let records = loadRecords(rpId: verified.rpId)
            return findBestMatchingRecord(in: records, allowedIDs: allowedIDs)
        }
        guard let record = matchedRecord else {
            throw PasskeyError.noLocalCredential
        }

        // Prompt fresh Face ID / Touch ID / device passcode user verification.
        let authContext = try await userVerification.verifyUser(
            reason: "Approve Mixtape passkey request for \(verified.rpId)",
            preferBiometryOnly: record.requiresBiometryOnly ?? false
        )

        let privateKey: SecKey
        switch loadSigningKey(tag: record.keyTag, context: authContext) {
        case .found(let key):
            privateKey = key
        case .failure(errSecItemNotFound):
            // ONLY delete stale credential metadata when the Keychain explicitly reports
            // the signing key does not exist; never delete on transient or auth errors.
            withLock {
                var records = loadRecords(rpId: verified.rpId)
                records.removeAll { $0.credentialId == record.credentialId }
                try? saveRecords(records, rpId: verified.rpId)
            }
            throw PasskeyError.noLocalCredential
        case .failure(errSecUserCanceled), .failure(errSecAuthFailed):
            throw PasskeyError.notAllowed("Authentication was cancelled or failed.")
        case .failure(let status):
            throw PasskeyError.store("Could not access passkey signing key (\(status)).")
        }

        let nextCount: UInt32 = try withLock {
            let records = loadRecords(rpId: verified.rpId)
            guard let current = records.first(where: { $0.credentialId == record.credentialId }) else {
                throw PasskeyError.noLocalCredential
            }
            let (sum, overflow) = current.signCount.addingReportingOverflow(1)
            if overflow {
                throw PasskeyError.store("Passkey sign counter overflow.")
            }
            return sum
        }

        let payload = try WebAuthnCodec.buildAssertionPayload(
            canonicalOrigin: verified.canonicalOrigin,
            rpId: verified.rpId,
            challengeB64: challengeB64,
            signCount: nextCount
        )

        var signError: Unmanaged<CFError>?
        guard let signatureCF = SecKeyCreateSignature(
            privateKey,
            .ecdsaSignatureMessageX962SHA256,
            payload.signedPayload as CFData,
            &signError
        ) else {
            let errDesc = (signError?.takeRetainedValue() as Error?)?.localizedDescription ?? "Signing cancelled."
            throw PasskeyError.notAllowed("Face ID signing failed: \(errDesc)")
        }
        let derSignature = signatureCF as Data

        // Persist incremented signCount after signature succeeds.
        try withLock {
            var records = loadRecords(rpId: verified.rpId)
            guard let idx = records.firstIndex(where: { $0.credentialId == record.credentialId }) else {
                throw PasskeyError.noLocalCredential
            }
            records[idx].signCount = nextCount
            try saveRecords(records, rpId: verified.rpId)
        }

        return GetPasskeyResponse(
            id: record.credentialId,
            rawId: record.credentialId,
            type: "public-key",
            response: AssertionResponsePayload(
                authenticatorData: Base64URL.encode(payload.authData),
                clientDataJSON: Base64URL.encode(payload.clientDataJSON),
                signature: Base64URL.encode(derSignature),
                userHandle: nil
            )
        )
    }

    /// Deletes all stored credentials and private keys for `rpId` (used in tests or explicit cleanup).
    func deleteAllCredentials(forRP rpId: String) {
        let normalizedRP = rpId.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        withLock {
            let records = loadRecords(rpId: normalizedRP)
            for rec in records {
                deleteSigningKey(tag: rec.keyTag)
            }
            deleteMetadataItem(rpId: normalizedRP)
        }
    }

    // MARK: - Key Generation & Lookup

    private struct GeneratedKey {
        let publicKeySEC1: Data
        let biometryOnly: Bool
    }

    private func generateSigningKey(tag: String) throws -> GeneratedKey {
        guard let tagData = tag.data(using: .utf8) else {
            throw PasskeyError.store("Invalid key tag.")
        }
        deleteSigningKey(tag: tag)

        #if targetEnvironment(simulator)
        // Secure Enclave hardware is unavailable in iOS Simulator; use Keychain P-256 with
        // WhenUnlockedThisDeviceOnly so Simulator and unit tests execute real P-256 signing.
        let key = try generateSoftwareKeychainP256Key(tagData: tagData)
        let pubData = try exportPublicKeySEC1(privateKey: key, tag: tag)
        return GeneratedKey(publicKeySEC1: pubData, biometryOnly: false)
        #else
        // Physical iOS device: enforce Secure Enclave hardware custody in the app-private
        // passkeys Keychain access group (NEVER fall back to omitting kSecAttrAccessGroup,
        // because index 0 in Mixtape.entitlements is shared with MixtapeExtension).
        guard let privateGroup = resolvedAccessGroup() else {
            throw PasskeyError.store("Could not resolve app-private passkey Keychain access group.")
        }
        // Use `[.privateKeyUsage, .userPresence]` to match `.deviceOwnerAuthentication` so
        // Face ID, Touch ID, "Use Passcode", and biometry lockout all work with a single prompt.
        let key = try generateSecureEnclaveP256Key(
            tagData: tagData,
            flags: [.privateKeyUsage, .userPresence],
            accessGroup: privateGroup
        )
        let pubData = try exportPublicKeySEC1(privateKey: key, tag: tag)
        return GeneratedKey(publicKeySEC1: pubData, biometryOnly: false)
        #endif
    }

    #if !targetEnvironment(simulator)
    private func generateSecureEnclaveP256Key(
        tagData: Data,
        flags: SecAccessControlCreateFlags,
        accessGroup: String
    ) throws -> SecKey {
        var acError: Unmanaged<CFError>?
        guard let accessControl = SecAccessControlCreateWithFlags(
            kCFAllocatorDefault,
            kSecAttrAccessibleWhenUnlockedThisDeviceOnly,
            flags,
            &acError
        ) else {
            throw PasskeyError.store("Could not configure Secure Enclave access control.")
        }

        let privateKeyAttrs: [String: Any] = [
            kSecAttrIsPermanent as String: true,
            kSecAttrApplicationTag as String: tagData,
            kSecAttrAccessControl as String: accessControl,
            kSecAttrAccessGroup as String: accessGroup,
        ]

        let attributes: [String: Any] = [
            kSecAttrKeyType as String: kSecAttrKeyTypeECSECPrimeRandom,
            kSecAttrKeySizeInBits as String: 256,
            kSecAttrTokenID as String: kSecAttrTokenIDSecureEnclave,
            kSecPrivateKeyAttrs as String: privateKeyAttrs,
        ]

        var cfError: Unmanaged<CFError>?
        guard let key = SecKeyCreateRandomKey(attributes as CFDictionary, &cfError) else {
            let desc = (cfError?.takeRetainedValue() as Error?)?.localizedDescription ?? "Unknown error"
            throw PasskeyError.store("Secure Enclave key generation failed: \(desc)")
        }
        return key
    }
    #endif

    #if targetEnvironment(simulator)
    private func generateSoftwareKeychainP256Key(tagData: Data) throws -> SecKey {
        let group = resolvedAccessGroup()
        func makeAttrs(accessGroup: String?) -> [String: Any] {
            var privateKeyAttrs: [String: Any] = [
                kSecAttrIsPermanent as String: true,
                kSecAttrApplicationTag as String: tagData,
                kSecAttrAccessible as String: kSecAttrAccessibleWhenUnlockedThisDeviceOnly,
            ]
            if let accessGroup {
                privateKeyAttrs[kSecAttrAccessGroup as String] = accessGroup
            }
            return [
                kSecAttrKeyType as String: kSecAttrKeyTypeECSECPrimeRandom,
                kSecAttrKeySizeInBits as String: 256,
                kSecPrivateKeyAttrs as String: privateKeyAttrs,
            ]
        }

        var cfError: Unmanaged<CFError>?
        if let key = SecKeyCreateRandomKey(makeAttrs(accessGroup: group) as CFDictionary, &cfError) {
            return key
        }
        if group != nil {
            cfError = nil
            if let fallback = SecKeyCreateRandomKey(makeAttrs(accessGroup: nil) as CFDictionary, &cfError) {
                return fallback
            }
        }
        let desc = (cfError?.takeRetainedValue() as Error?)?.localizedDescription ?? "Unknown error"
        throw PasskeyError.store("P-256 key generation failed: \(desc)")
    }
    #endif

    private func exportPublicKeySEC1(privateKey: SecKey, tag: String) throws -> Data {
        guard let pubKey = SecKeyCopyPublicKey(privateKey) else {
            deleteSigningKey(tag: tag)
            throw PasskeyError.store("Could not derive P-256 public key.")
        }
        var exportError: Unmanaged<CFError>?
        guard let pubData = SecKeyCopyExternalRepresentation(pubKey, &exportError) as Data? else {
            deleteSigningKey(tag: tag)
            throw PasskeyError.store("Could not export P-256 public key.")
        }
        return pubData
    }

    private func loadSigningKey(tag: String, context: LAContext?) -> SigningKeyLookupResult {
        if let override = signingKeyLookupOverride {
            return override(tag, context)
        }
        guard let tagData = tag.data(using: .utf8) else {
            return .failure(errSecParam)
        }
        #if targetEnvironment(simulator)
        if let group = resolvedAccessGroup() {
            let primary = copySigningKey(tagData: tagData, context: context, accessGroup: group)
            switch primary {
            case .found:
                return primary
            case .failure(let status) where status == errSecItemNotFound || status == errSecMissingEntitlement:
                return copySigningKey(tagData: tagData, context: context, accessGroup: nil)
            case .failure:
                return primary
            }
        }
        return copySigningKey(tagData: tagData, context: context, accessGroup: nil)
        #else
        guard let group = resolvedAccessGroup() else {
            return .failure(errSecMissingEntitlement)
        }
        return copySigningKey(tagData: tagData, context: context, accessGroup: group)
        #endif
    }

    private func copySigningKey(tagData: Data, context: LAContext?, accessGroup: String?) -> SigningKeyLookupResult {
        var query: [String: Any] = [
            kSecClass as String: kSecClassKey,
            kSecAttrKeyClass as String: kSecAttrKeyClassPrivate,
            kSecAttrKeyType as String: kSecAttrKeyTypeECSECPrimeRandom,
            kSecAttrApplicationTag as String: tagData,
            kSecReturnRef as String: true,
        ]
        if let accessGroup {
            query[kSecAttrAccessGroup as String] = accessGroup
        }
        if let context {
            query[kSecUseAuthenticationContext as String] = context
        }
        var item: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &item)
        guard status == errSecSuccess, let ref = item else {
            return .failure(status == errSecSuccess ? errSecInternalComponent : status)
        }
        guard CFGetTypeID(ref) == SecKeyGetTypeID() else {
            return .failure(errSecInternalComponent)
        }
        return .found(ref as! SecKey)
    }

    private func deleteSigningKey(tag: String) {
        guard let tagData = tag.data(using: .utf8) else { return }
        func delete(accessGroup: String?) {
            var query: [String: Any] = [
                kSecClass as String: kSecClassKey,
                kSecAttrKeyClass as String: kSecAttrKeyClassPrivate,
                kSecAttrApplicationTag as String: tagData,
            ]
            if let accessGroup {
                query[kSecAttrAccessGroup as String] = accessGroup
            }
            SecItemDelete(query as CFDictionary)
        }
        #if targetEnvironment(simulator)
        if let group = resolvedAccessGroup() {
            delete(accessGroup: group)
        }
        delete(accessGroup: nil)
        #else
        guard let group = resolvedAccessGroup() else { return }
        delete(accessGroup: group)
        #endif
    }

    // MARK: - Private Keychain Metadata Store

    private func metadataQuery(rpId: String, accessGroup: String?) -> [String: Any] {
        var query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: metadataService,
            kSecAttrAccount as String: rpId,
        ]
        if let accessGroup {
            query[kSecAttrAccessGroup as String] = accessGroup
        }
        return query
    }

    private func loadRecords(rpId: String) -> [StoredPasskeyRecord] {
        #if targetEnvironment(simulator)
        if let group = resolvedAccessGroup(), let found = loadRecords(rpId: rpId, accessGroup: group) {
            return found
        }
        if let fallback = loadRecords(rpId: rpId, accessGroup: nil) {
            return fallback
        }
        return []
        #else
        guard let group = resolvedAccessGroup() else {
            return []
        }
        return loadRecords(rpId: rpId, accessGroup: group) ?? []
        #endif
    }

    private func loadRecords(rpId: String, accessGroup: String?) -> [StoredPasskeyRecord]? {
        var query = metadataQuery(rpId: rpId, accessGroup: accessGroup)
        query[kSecReturnData as String] = kCFBooleanTrue
        query[kSecMatchLimit as String] = kSecMatchLimitOne
        var item: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &item)
        guard status == errSecSuccess, let data = item as? Data else {
            return nil
        }
        return try? JSONDecoder().decode([StoredPasskeyRecord].self, from: data)
    }

    private func saveRecords(_ records: [StoredPasskeyRecord], rpId: String) throws {
        let data: Data
        do {
            data = try JSONEncoder().encode(records)
        } catch {
            throw PasskeyError.store("Could not encode passkey metadata.")
        }
        #if targetEnvironment(simulator)
        let group = resolvedAccessGroup()
        let status = writeMetadata(data, rpId: rpId, accessGroup: group)
        if status == errSecMissingEntitlement, group != nil {
            let fallback = writeMetadata(data, rpId: rpId, accessGroup: nil)
            guard fallback == errSecSuccess else {
                throw PasskeyError.store("Keychain write failed (\(fallback)).")
            }
            return
        }
        guard status == errSecSuccess else {
            throw PasskeyError.store("Keychain write failed (\(status)).")
        }
        #else
        guard let group = resolvedAccessGroup() else {
            throw PasskeyError.store("Could not resolve app-private passkey Keychain access group.")
        }
        let status = writeMetadata(data, rpId: rpId, accessGroup: group)
        guard status == errSecSuccess else {
            throw PasskeyError.store("Keychain write failed (\(status)).")
        }
        #endif
    }

    /// Atomically updates Keychain metadata using `SecItemUpdate` first, falling back to
    /// `SecItemAdd` only when `errSecItemNotFound` (never `SecItemDelete` before `SecItemAdd`).
    private func writeMetadata(_ data: Data, rpId: String, accessGroup: String?) -> OSStatus {
        let query = metadataQuery(rpId: rpId, accessGroup: accessGroup)
        let updateAttrs: [String: Any] = [
            kSecValueData as String: data,
            kSecAttrAccessible as String: kSecAttrAccessibleWhenUnlockedThisDeviceOnly,
        ]
        let updateStatus = SecItemUpdate(query as CFDictionary, updateAttrs as CFDictionary)
        if updateStatus != errSecItemNotFound {
            return updateStatus
        }
        var add = query
        add[kSecValueData as String] = data
        add[kSecAttrAccessible as String] = kSecAttrAccessibleWhenUnlockedThisDeviceOnly
        return SecItemAdd(add as CFDictionary, nil)
    }

    private func deleteMetadataItem(rpId: String) {
        #if targetEnvironment(simulator)
        if let group = resolvedAccessGroup() {
            SecItemDelete(metadataQuery(rpId: rpId, accessGroup: group) as CFDictionary)
        }
        SecItemDelete(metadataQuery(rpId: rpId, accessGroup: nil) as CFDictionary)
        #else
        guard let group = resolvedAccessGroup() else { return }
        SecItemDelete(metadataQuery(rpId: rpId, accessGroup: group) as CFDictionary)
        #endif
    }

    // MARK: - Helpers

    private func matchingRecords(in records: [StoredPasskeyRecord], allowIds: [String]) -> [StoredPasskeyRecord] {
        guard !allowIds.isEmpty else { return records }
        let decodedAllowed = allowIds.compactMap { Base64URL.decode($0) }
        guard !decodedAllowed.isEmpty else { return [] }
        return records.filter { rec in
            guard let id = Base64URL.decode(rec.credentialId) else { return false }
            return decodedAllowed.contains(id)
        }
    }

    private func findBestMatchingRecord(
        in records: [StoredPasskeyRecord],
        allowedIDs: [Data]
    ) -> StoredPasskeyRecord? {
        records.reversed().first { rec in
            if allowedIDs.isEmpty { return true }
            guard let storedID = Base64URL.decode(rec.credentialId) else { return false }
            return allowedIDs.contains(storedID)
        }
    }

    private func decodeCredentialDescriptors(
        _ descriptors: [PasskeyCredentialDescriptor],
        field: String
    ) throws -> [Data] {
        try descriptors.map { desc in
            guard let decoded = Base64URL.decode(desc.id), !decoded.isEmpty else {
                throw PasskeyError.invalidInput("Invalid base64url in \(field).")
            }
            return decoded
        }
    }

    private func randomBytes(count: Int) throws -> Data {
        var bytes = Data(count: count)
        let status = bytes.withUnsafeMutableBytes { buf -> OSStatus in
            guard let ptr = buf.baseAddress else { return errSecParam }
            return SecRandomCopyBytes(kSecRandomDefault, count, ptr)
        }
        guard status == errSecSuccess else {
            throw PasskeyError.store("Could not generate random credential ID.")
        }
        return bytes
    }

    private func withLock<T>(_ body: () throws -> T) rethrows -> T {
        stateLock.lock()
        defer { stateLock.unlock() }
        return try body()
    }
}
