import Foundation

public struct PairRequestPayload: Codable, Equatable, Sendable {
    public let code: String
    public let hub: String
    public let machine: String
    public let user: String
    public let replaces: String?

    public init(code: String, hub: String, machine: String, user: String = "ios", replaces: String? = nil) {
        self.code = code
        self.hub = hub
        self.machine = machine
        self.user = user
        self.replaces = replaces
    }
}

public struct PairResponsePayload: Codable, Equatable, Sendable {
    public let clientId: String
    public let token: String
    public let hub: String
    public let machine: String?

    enum CodingKeys: String, CodingKey {
        case clientId = "client_id"
        case token
        case hub
        case machine
    }
}

public struct CookieConsentPayload: Codable, Equatable, Sendable {
    public let source: Bool
    public let sink: Bool

    public init(source: Bool, sink: Bool) {
        self.source = source
        self.sink = sink
    }
}

public struct SeenDomainPayload: Codable, Equatable, Sendable {
    public let domain: String
    public let cookies: Int

    public init(domain: String, cookies: Int) {
        self.domain = domain
        self.cookies = cookies
    }
}

public struct SyncRequestPayload: Codable, Equatable, Sendable {
    public let protocolVersion: UInt32
    public let consent: CookieConsentPayload
    public let browsers: [String]
    public let since: UInt64
    public let seen: [SeenDomainPayload]
    public let cookies: [WireCookie]?
    public let partial: Bool

    enum CodingKeys: String, CodingKey {
        case protocolVersion = "protocol"
        case consent
        case browsers
        case since
        case seen
        case cookies
        case partial
    }

    public init(
        protocolVersion: UInt32 = 1,
        consent: CookieConsentPayload = CookieConsentPayload(source: true, sink: false),
        browsers: [String] = ["safari"],
        since: UInt64 = 0,
        seen: [SeenDomainPayload] = [],
        cookies: [WireCookie]? = nil,
        partial: Bool = true
    ) {
        self.protocolVersion = protocolVersion
        self.consent = consent
        self.browsers = browsers
        self.since = since
        self.seen = seen
        self.cookies = cookies
        self.partial = partial
    }
}

public struct SyncAnswerPayload: Codable, Equatable, Sendable {
    public let protocolVersion: UInt32
    public let enabled: Bool
    public let role: CookieRole
    public let browser: String?
    public let policy: PolicyAnswer
    public let accepted: Int
    public let dropped: Int
    public let generation: UInt64

    enum CodingKeys: String, CodingKey {
        case protocolVersion = "protocol"
        case enabled
        case role
        case browser
        case policy
        case accepted
        case dropped
        case generation
    }
}

public enum HubClientError: LocalizedError, Equatable {
    case invalidURL
    case unauthorized
    case serverMessage(Int, String)
    case decodingFailed
    case network(String)

    public var errorDescription: String? {
        switch self {
        case .invalidURL:
            return "Invalid hub address."
        case .unauthorized:
            return "This iPhone was unpaired or its token expired. Pair again in the Mixtape app."
        case .serverMessage(_, let message):
            return message
        case .decodingFailed:
            return "Unexpected response from hub. Make sure your hub is up to date."
        case .network(let detail):
            return "Could not reach your hub (\(detail)). Check that Tailscale is connected."
        }
    }
}

/// Native URLSession client for Mixtape Hub APIs. Uses an ephemeral URLSessionConfiguration
/// so cookie sync requests and responses are never cached to disk.
public final class HubClient: Sendable {
    public static let shared = HubClient()

    private let session: URLSession

    public init(session: URLSession? = nil) {
        if let session {
            self.session = session
        } else {
            let config = URLSessionConfiguration.ephemeral
            config.timeoutIntervalForRequest = 15
            config.timeoutIntervalForResource = 30
            config.requestCachePolicy = .reloadIgnoringLocalAndRemoteCacheData
            config.urlCache = nil
            config.httpCookieStorage = nil
            config.httpShouldSetCookies = false
            self.session = URLSession(configuration: config)
        }
    }

    public func pair(
        hubURL: String,
        code: String,
        machineName: String,
        replaces: String? = nil
    ) async throws -> PairedHub {
        let base = hubURL.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        guard let url = URL(string: base + "/api/pair") else {
            throw HubClientError.invalidURL
        }

        let payload = PairRequestPayload(
            code: code,
            hub: base,
            machine: machineName,
            user: "ios",
            replaces: replaces
        )
        var req = URLRequest(url: url)
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.setValue("no-store", forHTTPHeaderField: "Cache-Control")
        req.httpBody = try JSONEncoder().encode(payload)

        let (data, http) = try await send(req)
        guard (200 ..< 300).contains(http.statusCode) else {
            throw mapHTTPError(status: http.statusCode, data: data)
        }
        guard let decoded = try? JSONDecoder().decode(PairResponsePayload.self, from: data) else {
            throw HubClientError.decodingFailed
        }
        return PairedHub(
            hub: decoded.hub,
            clientId: decoded.clientId,
            machine: decoded.machine ?? machineName,
            token: decoded.token
        )
    }

    public func fetchPolicy(paired: PairedHub) async throws -> PolicyAnswer {
        let base = paired.hub.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        guard let url = URL(string: base + "/api/cookies/policy") else {
            throw HubClientError.invalidURL
        }
        var req = URLRequest(url: url)
        req.httpMethod = "GET"
        req.setValue("Bearer \(paired.token)", forHTTPHeaderField: "Authorization")
        req.setValue("no-store", forHTTPHeaderField: "Cache-Control")

        let (data, http) = try await send(req)
        guard (200 ..< 300).contains(http.statusCode) else {
            throw mapHTTPError(status: http.statusCode, data: data)
        }
        guard let decoded = try? JSONDecoder().decode(PolicyAnswer.self, from: data) else {
            throw HubClientError.decodingFailed
        }
        return decoded
    }

    /// Registers this iPhone's Safari browser and local source consent on the hub without sending cookies.
    @discardableResult
    public func registerSafariSource(paired: PairedHub) async throws -> SyncAnswerPayload {
        let payload = SyncRequestPayload(
            consent: CookieConsentPayload(source: true, sink: false),
            browsers: ["safari"],
            since: 0,
            seen: [],
            cookies: nil,
            partial: true
        )
        return try await postSync(paired: paired, payload: payload)
    }

    /// Reports a domain's cookie count only (zero values sent) so the owner can tap Keep on the hub.
    @discardableResult
    public func reportSeen(paired: PairedHub, domain: String, cookieCount: Int) async throws -> SyncAnswerPayload {
        let payload = SyncRequestPayload(
            consent: CookieConsentPayload(source: true, sink: false),
            browsers: ["safari"],
            since: 0,
            seen: [SeenDomainPayload(domain: domain, cookies: cookieCount)],
            cookies: [],
            partial: true
        )
        return try await postSync(paired: paired, payload: payload)
    }

    /// Pushes one site's filtered cookies with `partial: true` so other sites synced from this iPhone remain intact.
    @discardableResult
    public func pushSite(
        paired: PairedHub,
        domain: String,
        totalValidCookies: Int,
        cookies: [WireCookie]
    ) async throws -> SyncAnswerPayload {
        let payload = SyncRequestPayload(
            consent: CookieConsentPayload(source: true, sink: false),
            browsers: ["safari"],
            since: 0,
            seen: [SeenDomainPayload(domain: domain, cookies: totalValidCookies)],
            cookies: cookies,
            partial: true
        )
        return try await postSync(paired: paired, payload: payload)
    }

    private func postSync(paired: PairedHub, payload: SyncRequestPayload) async throws -> SyncAnswerPayload {
        let base = paired.hub.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        guard let url = URL(string: base + "/api/cookies/sync") else {
            throw HubClientError.invalidURL
        }
        var req = URLRequest(url: url)
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.setValue("Bearer \(paired.token)", forHTTPHeaderField: "Authorization")
        req.setValue("no-store", forHTTPHeaderField: "Cache-Control")
        req.httpBody = try JSONEncoder().encode(payload)

        let (data, http) = try await send(req)
        guard (200 ..< 300).contains(http.statusCode) else {
            throw mapHTTPError(status: http.statusCode, data: data)
        }
        guard let decoded = try? JSONDecoder().decode(SyncAnswerPayload.self, from: data) else {
            throw HubClientError.decodingFailed
        }
        return decoded
    }

    private func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
        do {
            let (data, response) = try await session.data(for: request)
            guard let http = response as? HTTPURLResponse else {
                throw HubClientError.decodingFailed
            }
            return (data, http)
        } catch let err as HubClientError {
            throw err
        } catch {
            throw HubClientError.network(error.localizedDescription)
        }
    }

    private func mapHTTPError(status: Int, data: Data) -> HubClientError {
        if status == 401 {
            return .unauthorized
        }
        let body = String(data: data, encoding: .utf8)?
            .trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if !body.isEmpty {
            return .serverMessage(status, body)
        }
        return .serverMessage(status, "Hub returned HTTP \(status).")
    }
}
