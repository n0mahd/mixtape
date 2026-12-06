import Foundation
import Security

/// Pairing credentials shared strictly between the Mixtape iOS app and its Safari Web Extension
/// via an iOS Keychain Access Group. Never stored in UserDefaults and never passed to JavaScript.
public struct PairedHub: Codable, Equatable, Sendable {
    public let hub: String
    public let clientId: String
    public let machine: String
    public let token: String

    public init(hub: String, clientId: String, machine: String, token: String) {
        self.hub = hub
        self.clientId = clientId
        self.machine = machine
        self.token = token
    }

    public var hubHost: String? {
        URL(string: hub)?.host?.lowercased()
    }

    public var cookiesPageURL: URL? {
        URL(string: hub.trimmingCharacters(in: CharacterSet(charactersIn: "/")) + "/cookies")
    }

    public var settingsPageURL: URL? {
        URL(string: hub.trimmingCharacters(in: CharacterSet(charactersIn: "/")) + "/settings")
    }
}

public enum KeychainStoreError: LocalizedError, Equatable {
    case encodingFailed
    case decodingFailed
    case osStatus(OSStatus)

    public var errorDescription: String? {
        switch self {
        case .encodingFailed:
            return "Could not encode pairing credentials."
        case .decodingFailed:
            return "Stored pairing credentials were unreadable. Pair again."
        case .osStatus(let status):
            return "Keychain error (\(status))."
        }
    }
}

public final class KeychainStore: Sendable {
    public static let shared = KeychainStore()

    private let service: String
    private let account: String
    private let accessGroup: String?

    public init(
        service: String = "dev.mixtape.ios.pairing",
        account: String = "hub-credentials",
        accessGroup: String? = KeychainStore.defaultAccessGroup()
    ) {
        self.service = service
        self.account = account
        self.accessGroup = accessGroup
    }

    /// Resolves `MixtapeKeychainGroup` from Info.plist (substituted at build time as
    /// `$(AppIdentifierPrefix)$(MIXTAPE_BUNDLE_ID)`). Returns nil if empty or unexpanded.
    public static func defaultAccessGroup(bundle: Bundle = .main) -> String? {
        guard let raw = bundle.object(forInfoDictionaryKey: "MixtapeKeychainGroup") as? String else {
            return nil
        }
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, !trimmed.contains("$(") else {
            return nil
        }
        return trimmed
    }

    private func baseQuery(includeGroup: Bool) -> [String: Any] {
        var query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        if includeGroup, let group = accessGroup {
            query[kSecAttrAccessGroup as String] = group
        }
        return query
    }

    public func load() -> PairedHub? {
        if let found = load(includeGroup: true) {
            return found
        }
        if accessGroup != nil {
            return load(includeGroup: false)
        }
        return nil
    }

    private func load(includeGroup: Bool) -> PairedHub? {
        var query = baseQuery(includeGroup: includeGroup)
        query[kSecReturnData as String] = kCFBooleanTrue
        query[kSecMatchLimit as String] = kSecMatchLimitOne

        var item: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &item)
        guard status == errSecSuccess, let data = item as? Data else {
            return nil
        }
        return try? JSONDecoder().decode(PairedHub.self, from: data)
    }

    public func save(_ paired: PairedHub) throws {
        guard let data = try? JSONEncoder().encode(paired) else {
            throw KeychainStoreError.encodingFailed
        }
        let status = saveData(data, includeGroup: accessGroup != nil)
        if status == errSecMissingEntitlement, accessGroup != nil {
            let fallback = saveData(data, includeGroup: false)
            guard fallback == errSecSuccess else {
                throw KeychainStoreError.osStatus(fallback)
            }
            return
        }
        guard status == errSecSuccess else {
            throw KeychainStoreError.osStatus(status)
        }
    }

    private func saveData(_ data: Data, includeGroup: Bool) -> OSStatus {
        let query = baseQuery(includeGroup: includeGroup)
        SecItemDelete(query as CFDictionary)

        var add = query
        add[kSecValueData as String] = data
        add[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
        return SecItemAdd(add as CFDictionary, nil)
    }

    public func clear() {
        SecItemDelete(baseQuery(includeGroup: true) as CFDictionary)
        if accessGroup != nil {
            SecItemDelete(baseQuery(includeGroup: false) as CFDictionary)
        }
    }
}
