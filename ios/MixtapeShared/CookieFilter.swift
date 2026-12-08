import Foundation

public enum CookieRole: String, Codable, Equatable, Sendable {
    case off
    case source
    case sink
    case both

    public var isSource: Bool {
        self == .source || self == .both
    }

    public var displayLabel: String {
        switch self {
        case .off: return "Off"
        case .source: return "Source"
        case .sink: return "Sink"
        case .both: return "Source & Sink"
        }
    }
}

public enum CookiePolicyMode: String, Codable, Equatable, Sendable {
    case allowlist
    case blocklist
}

public enum CookieVerdict: String, Codable, Equatable, Sendable {
    case keep
    case revoke
}

public enum DomainStatus: String, Equatable, Sendable {
    case kept
    case revoked
    case notSynced
    case hardBlocked
}

public struct CookieRule: Codable, Equatable, Sendable {
    public let pattern: String
    public let verdict: CookieVerdict

    public init(pattern: String, verdict: CookieVerdict) {
        self.pattern = pattern
        self.verdict = verdict
    }
}

public struct CookieKey: Codable, Equatable, Hashable, Sendable {
    public let domain: String
    public let name: String
    public let path: String

    public init(domain: String, name: String, path: String) {
        self.domain = domain
        self.name = name
        self.path = path
    }
}

public struct CookiePolicy: Codable, Equatable, Sendable {
    public let mode: CookiePolicyMode
    public let rules: [CookieRule]
    public let revoked: [CookieKey]
    public let version: UInt64

    public init(
        mode: CookiePolicyMode = .allowlist,
        rules: [CookieRule] = [],
        revoked: [CookieKey] = [],
        version: UInt64 = 0
    ) {
        self.mode = mode
        self.rules = rules
        self.revoked = revoked
        self.version = version
    }

    public func ruleFor(domain: String) -> CookieVerdict? {
        let lower = domain.lowercased()
        let matching = rules.filter { CookieFilter.ruleMatches(pattern: $0.pattern, domain: lower) }
        guard let best = matching.max(by: { lhs, rhs in
            let lLen = CookieFilter.patternCore(lhs.pattern).count
            let rLen = CookieFilter.patternCore(rhs.pattern).count
            if lLen != rLen { return lLen < rLen }
            // On equal specificity, revoke beats keep (matches mixtape-core).
            return lhs.verdict != .revoke && rhs.verdict == .revoke
        }) else {
            return nil
        }
        return best.verdict
    }

    /// Whether any domain can match this policy.
    /// In `.allowlist` mode, returns `false` when there are no `.keep` rules.
    public var mayKeepAny: Bool {
        mode == .blocklist || rules.contains { $0.verdict == .keep }
    }

    /// Whether `domain` may be observed or reported in `seen` under this policy.
    /// Hard-blocked hosts are never observed. In `.allowlist` mode, only `.kept` domains
    /// may be observed so non-allowlisted sites and cookie counts never leave the device.
    public func mayObserve(domain: String, hardBlockHosts: [String]) -> Bool {
        let lower = domain.lowercased()
        if hardBlockHosts.contains(where: { CookieFilter.within(domain: lower, parent: $0.lowercased()) }) {
            return false
        }
        switch mode {
        case .allowlist:
            return domainStatus(domain: lower, hardBlockHosts: hardBlockHosts) == .kept
        case .blocklist:
            return true
        }
    }

    public func domainStatus(domain: String, hardBlockHosts: [String]) -> DomainStatus {
        let lower = domain.lowercased()
        if hardBlockHosts.contains(where: { CookieFilter.within(domain: lower, parent: $0.lowercased()) }) {
            return .hardBlocked
        }
        if let verdict = ruleFor(domain: lower) {
            return verdict == .keep ? .kept : .revoked
        }
        return mode == .blocklist ? .kept : .notSynced
    }

    public func decides(
        key: CookieKey,
        hardBlockHosts: [String],
        hardBlockNames: [String]
    ) -> CookieVerdict {
        let lower = key.domain.lowercased()
        if hardBlockHosts.contains(where: { CookieFilter.within(domain: lower, parent: $0.lowercased()) }) {
            return .revoke
        }
        if hardBlockNames.contains(where: { $0.caseInsensitiveCompare(key.name) == .orderedSame }) {
            return .revoke
        }
        if revoked.contains(where: {
            $0.domain.caseInsensitiveCompare(lower) == .orderedSame
                && $0.name == key.name
                && $0.path == key.path
        }) {
            return .revoke
        }
        if let verdict = ruleFor(domain: lower) {
            return verdict
        }
        return mode == .blocklist ? .keep : .revoke
    }
}

public struct PolicyAnswer: Codable, Equatable, Sendable {
    public let protocolVersion: UInt32
    public let enabled: Bool
    public let role: CookieRole
    public let browser: String?
    public let policy: CookiePolicy
    public let hardBlockHosts: [String]
    public let hardBlockNames: [String]

    enum CodingKeys: String, CodingKey {
        case protocolVersion = "protocol"
        case enabled
        case role
        case browser
        case policy
        case hardBlockHosts = "hard_block_hosts"
        case hardBlockNames = "hard_block_names"
    }

    public init(
        protocolVersion: UInt32 = 1,
        enabled: Bool,
        role: CookieRole,
        browser: String? = nil,
        policy: CookiePolicy = CookiePolicy(),
        hardBlockHosts: [String] = [],
        hardBlockNames: [String] = []
    ) {
        self.protocolVersion = protocolVersion
        self.enabled = enabled
        self.role = role
        self.browser = browser
        self.policy = policy
        self.hardBlockHosts = hardBlockHosts
        self.hardBlockNames = hardBlockNames
    }
}

/// Raw cookie shape sent from Safari's `browser.cookies.getAll` over native messaging.
public struct BrowserCookie: Codable, Equatable, Sendable {
    public let domain: String
    public let name: String
    public let value: String
    public let path: String
    public let hostOnly: Bool
    public let secure: Bool
    public let httpOnly: Bool
    public let sameSite: String?
    public let expirationDate: Double?

    public init(
        domain: String,
        name: String,
        value: String,
        path: String = "/",
        hostOnly: Bool = false,
        secure: Bool = false,
        httpOnly: Bool = false,
        sameSite: String? = nil,
        expirationDate: Double? = nil
    ) {
        self.domain = domain
        self.name = name
        self.value = value
        self.path = path
        self.hostOnly = hostOnly
        self.secure = secure
        self.httpOnly = httpOnly
        self.sameSite = sameSite
        self.expirationDate = expirationDate
    }
}

/// Wire cookie shape expected by `POST /api/cookies/sync` (`crates/mixtape-web/src/cookies/wire.rs`).
public struct WireCookie: Codable, Equatable, Sendable {
    public let domain: String
    public let name: String
    public let path: String
    public let hostOnly: Bool
    public let secure: Bool
    public let httpOnly: Bool
    public let sameSite: String
    public let expires: Int64?
    public let boundHint: Bool
    public let value: String

    enum CodingKeys: String, CodingKey {
        case domain
        case name
        case path
        case hostOnly = "host_only"
        case secure
        case httpOnly = "http_only"
        case sameSite = "same_site"
        case expires
        case boundHint = "bound_hint"
        case value
    }

    public init(
        domain: String,
        name: String,
        path: String,
        hostOnly: Bool,
        secure: Bool,
        httpOnly: Bool,
        sameSite: String,
        expires: Int64?,
        boundHint: Bool = false,
        value: String
    ) {
        self.domain = domain
        self.name = name
        self.path = path
        self.hostOnly = hostOnly
        self.secure = secure
        self.httpOnly = httpOnly
        self.sameSite = sameSite
        self.expires = expires
        self.boundHint = boundHint
        self.value = value
    }
}

public struct PreparedSiteSync: Equatable, Sendable {
    public let siteDomain: String
    public let status: DomainStatus
    public let totalValidCookies: Int
    public let keptCookies: [WireCookie]
    public let skippedCount: Int
}

public enum CookieFilter {
    public static let hardBlockDefaultNames = ["__Host-mixtape"]
    public static let maxNameBytes = 256
    public static let maxPathBytes = 1024
    public static let maxDomainBytes = 253
    public static let maxNamePlusValueBytes = 4096

    public static func patternCore(_ pattern: String) -> String {
        var p = pattern.lowercased()
        if p.hasPrefix("*.") { p.removeFirst(2) }
        if p.hasPrefix(".") { p.removeFirst() }
        if p.hasSuffix(".") { p.removeLast() }
        return p
    }

    public static func within(domain: String, parent: String) -> Bool {
        let d = domain.lowercased()
        let p = patternCore(parent)
        guard !p.isEmpty else { return false }
        return d == p || d.hasSuffix("." + p)
    }

    public static func ruleMatches(pattern: String, domain: String) -> Bool {
        within(domain: domain, parent: pattern)
    }

    /// Normalizes a domain like `mixtape_core::cookies::normalize_domain`:
    /// lowercase ASCII, strips one leading dot and trailing dot, rejects IP literals and localhost.
    public static func normalizeDomain(_ raw: String) -> String? {
        var s = raw.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if s.hasPrefix(".") { s.removeFirst() }
        if s.hasSuffix(".") { s.removeLast() }
        guard !s.isEmpty, s.utf8.count <= maxDomainBytes else { return nil }
        if s == "localhost" || s.hasSuffix(".localhost") { return nil }
        if s.contains(":") { return nil } // IPv6 literal or host:port

        let labels = s.split(separator: ".", omittingEmptySubsequences: false)
        guard !labels.isEmpty else { return nil }

        // Reject IPv4 literals (all numeric labels).
        if labels.allSatisfy({ !$0.isEmpty && $0.allSatisfy(\.isNumber) }) {
            return nil
        }

        for label in labels {
            guard !label.isEmpty, label.utf8.count <= 63 else { return nil }
            guard label.first != "-", label.last != "-" else { return nil }
            for scalar in label.unicodeScalars {
                let v = scalar.value
                let isAZ = v >= 0x61 && v <= 0x7A
                let is09 = v >= 0x30 && v <= 0x39
                let isDash = v == 0x2D
                guard isAZ || is09 || isDash else { return nil }
            }
        }
        return s
    }

    public static func mapSameSite(_ raw: String?) -> String {
        switch raw?.lowercased() {
        case "no_restriction", "none":
            return "none"
        case "lax":
            return "lax"
        case "strict":
            return "strict"
        default:
            return "unspecified"
        }
    }

    public static func effectiveHardBlockHosts(pairedHubHost: String?, policy: PolicyAnswer) -> [String] {
        var hosts = Set(policy.hardBlockHosts.map { $0.lowercased() })
        if let hubHost = pairedHubHost?.lowercased(), !hubHost.isEmpty {
            hosts.insert(hubHost)
        }
        return Array(hosts)
    }

    public static func effectiveHardBlockNames(policy: PolicyAnswer) -> [String] {
        var names = Set(policy.hardBlockNames)
        for name in hardBlockDefaultNames {
            names.insert(name)
        }
        return Array(names)
    }

    /// Whether a source may report `domain` in `seen` metadata under `policy`.
    public static func shouldReportSeen(
        domain: String,
        pairedHubHost: String?,
        policy: PolicyAnswer
    ) -> Bool {
        guard let normalized = normalizeDomain(domain) else { return false }
        let hardHosts = effectiveHardBlockHosts(pairedHubHost: pairedHubHost, policy: policy)
        return policy.policy.mayObserve(domain: normalized, hardBlockHosts: hardHosts)
    }

    /// Filters a Safari tab's cookies against local safety rules and the hub's policy
    /// so no hard-blocked, invalid, expired, or unkept cookie ever leaves the device.
    /// In Allowlist mode, non-allowlisted domains are never counted in `totalValidCookies`
    /// or reported in `seen`.
    public static func prepareSiteSync(
        pageHost: String,
        cookies: [BrowserCookie],
        pairedHubHost: String?,
        policy: PolicyAnswer,
        now: TimeInterval = Date().timeIntervalSince1970
    ) -> PreparedSiteSync? {
        guard let siteDomain = normalizeDomain(pageHost) else {
            return nil
        }

        let hardHosts = effectiveHardBlockHosts(pairedHubHost: pairedHubHost, policy: policy)
        let hardNames = effectiveHardBlockNames(policy: policy)
        let status = policy.policy.domainStatus(domain: siteDomain, hardBlockHosts: hardHosts)

        if status == .hardBlocked || !policy.policy.mayKeepAny {
            return PreparedSiteSync(
                siteDomain: siteDomain,
                status: status,
                totalValidCookies: 0,
                keptCookies: [],
                skippedCount: cookies.count
            )
        }

        var deduped: [CookieKey: WireCookie] = [:]
        var validCount = 0
        var skipped = 0
        let nowSec = Int64(now)

        for raw in cookies {
            guard let cookieDomain = normalizeDomain(raw.domain) else {
                skipped += 1
                continue
            }
            guard isValidName(raw.name), isValidPath(raw.path), isValidValue(raw.value) else {
                skipped += 1
                continue
            }
            guard raw.name.utf8.count + raw.value.utf8.count <= maxNamePlusValueBytes else {
                skipped += 1
                continue
            }

            let expires: Int64?
            if let exp = raw.expirationDate, exp.isFinite, exp > 0 {
                let sec = Int64(exp.rounded(.down))
                if sec <= nowSec {
                    skipped += 1
                    continue
                }
                expires = sec
            } else {
                expires = nil
            }

            let sameSite = mapSameSite(raw.sameSite)
            if sameSite == "none" && !raw.secure {
                skipped += 1
                continue
            }
            if raw.name.hasPrefix("__Secure-") && !raw.secure {
                skipped += 1
                continue
            }
            if raw.name.hasPrefix("__Host-") && (!raw.secure || !raw.hostOnly || raw.path != "/") {
                skipped += 1
                continue
            }

            // Never count or keep hard-blocked cookies, or non-allowlisted domains in Allowlist mode.
            if !policy.policy.mayObserve(domain: cookieDomain, hardBlockHosts: hardHosts)
                || hardNames.contains(where: { $0.caseInsensitiveCompare(raw.name) == .orderedSame })
            {
                skipped += 1
                continue
            }

            validCount += 1

            let key = CookieKey(domain: cookieDomain, name: raw.name, path: raw.path)
            let verdict = policy.policy.decides(
                key: key,
                hardBlockHosts: hardHosts,
                hardBlockNames: hardNames
            )
            guard verdict == .keep else {
                skipped += 1
                continue
            }

            deduped[key] = WireCookie(
                domain: cookieDomain,
                name: raw.name,
                path: raw.path,
                hostOnly: raw.hostOnly,
                secure: raw.secure,
                httpOnly: raw.httpOnly,
                sameSite: sameSite,
                expires: expires,
                boundHint: false,
                value: raw.value
            )
        }

        let ordered = deduped.values.sorted {
            if $0.domain != $1.domain { return $0.domain < $1.domain }
            if $0.name != $1.name { return $0.name < $1.name }
            return $0.path < $1.path
        }

        return PreparedSiteSync(
            siteDomain: siteDomain,
            status: status,
            totalValidCookies: validCount,
            keptCookies: ordered,
            skippedCount: skipped
        )
    }

    private static func isValidName(_ name: String) -> Bool {
        guard !name.isEmpty, name.utf8.count <= maxNameBytes else { return false }
        return name.unicodeScalars.allSatisfy { scalar in
            let v = scalar.value
            return v > 0x20 && v < 0x7F && scalar != ";" && scalar != "="
        }
    }

    private static func isValidPath(_ path: String) -> Bool {
        guard path.hasPrefix("/"), path.utf8.count <= maxPathBytes else { return false }
        return path.unicodeScalars.allSatisfy { scalar in
            let v = scalar.value
            return v >= 0x20 && v != 0x7F && scalar != ";"
        }
    }

    private static func isValidValue(_ value: String) -> Bool {
        value.unicodeScalars.allSatisfy { scalar in
            let v = scalar.value
            return v >= 0x20 && v != 0x7F && scalar != ";"
        }
    }
}
