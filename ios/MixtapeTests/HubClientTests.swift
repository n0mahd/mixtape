import XCTest
@testable import Mixtape

final class HubClientTests: XCTestCase {
    func testSyncRequestPayloadMatchesHubWireFormat() throws {
        let cookie = WireCookie(
            domain: "github.com",
            name: "user_session",
            path: "/",
            hostOnly: true,
            secure: true,
            httpOnly: true,
            sameSite: "lax",
            expires: 1_767_225_600,
            boundHint: false,
            value: "demo-value"
        )
        let payload = SyncRequestPayload(
            consent: CookieConsentPayload(source: true, sink: false),
            browsers: ["safari"],
            since: 0,
            seen: [SeenDomainPayload(domain: "github.com", cookies: 1)],
            cookies: [cookie],
            partial: true
        )

        let data = try JSONEncoder().encode(payload)
        let json = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])

        XCTAssertEqual(json["protocol"] as? Int, 1)
        XCTAssertEqual(json["partial"] as? Bool, true)
        XCTAssertEqual(json["browsers"] as? [String], ["safari"])
        XCTAssertEqual(json["since"] as? Int, 0)

        let consent = try XCTUnwrap(json["consent"] as? [String: Bool])
        XCTAssertEqual(consent["source"], true)
        XCTAssertEqual(consent["sink"], false)

        let cookies = try XCTUnwrap(json["cookies"] as? [[String: Any]])
        XCTAssertEqual(cookies.count, 1)
        XCTAssertEqual(cookies[0]["host_only"] as? Bool, true)
        XCTAssertEqual(cookies[0]["http_only"] as? Bool, true)
        XCTAssertEqual(cookies[0]["same_site"] as? String, "lax")
        XCTAssertEqual(cookies[0]["bound_hint"] as? Bool, false)
    }

    func testDecodesHubPolicyAnswer() throws {
        let raw = """
        {
          "protocol": 1,
          "enabled": true,
          "role": "source",
          "browser": "safari",
          "policy": {
            "mode": "allowlist",
            "rules": [{ "pattern": "linear.app", "verdict": "keep" }],
            "revoked": [],
            "version": 7
          },
          "hard_block_hosts": ["hub.example.ts.net"],
          "hard_block_names": ["__Host-mixtape"]
        }
        """
        let decoded = try JSONDecoder().decode(PolicyAnswer.self, from: Data(raw.utf8))
        XCTAssertEqual(decoded.protocolVersion, 1)
        XCTAssertTrue(decoded.enabled)
        XCTAssertEqual(decoded.role, .source)
        XCTAssertEqual(decoded.browser, "safari")
        XCTAssertEqual(decoded.policy.version, 7)
        XCTAssertEqual(decoded.policy.rules.first?.pattern, "linear.app")
        XCTAssertEqual(decoded.hardBlockHosts, ["hub.example.ts.net"])
    }

    func testPushSiteSendsBearerAuthAndNoStore() async throws {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubURLProtocol.self]
        let session = URLSession(configuration: config)
        let client = HubClient(session: session)

        var capturedAuth: String?
        var capturedCacheControl: String?
        var capturedPartial: Bool?

        StubURLProtocol.handler = { req in
            capturedAuth = req.value(forHTTPHeaderField: "Authorization")
            capturedCacheControl = req.value(forHTTPHeaderField: "Cache-Control")
            if let body = req.httpBody ?? Self.readStream(req.httpBodyStream),
               let obj = try? JSONSerialization.jsonObject(with: body) as? [String: Any]
            {
                capturedPartial = obj["partial"] as? Bool
            }
            let reply = """
            {
              "protocol": 1,
              "enabled": true,
              "role": "source",
              "browser": "safari",
              "policy": {
                "protocol": 1,
                "enabled": true,
                "role": "source",
                "browser": "safari",
                "policy": { "mode": "allowlist", "rules": [], "revoked": [], "version": 1 },
                "hard_block_hosts": [],
                "hard_block_names": ["__Host-mixtape"]
              },
              "accepted": 2,
              "dropped": 0,
              "generation": 4
            }
            """
            let resp = HTTPURLResponse(
                url: req.url!,
                statusCode: 200,
                httpVersion: nil,
                headerFields: ["Content-Type": "application/json"]
            )!
            return (resp, Data(reply.utf8))
        }

        let paired = PairedHub(
            hub: "https://hub.example.ts.net:7443",
            clientId: "c1",
            machine: "iPhone",
            token: "tok-secret"
        )
        let answer = try await client.pushSite(
            paired: paired,
            domain: "linear.app",
            totalValidCookies: 2,
            cookies: []
        )

        XCTAssertEqual(capturedAuth, "Bearer tok-secret")
        XCTAssertEqual(capturedCacheControl, "no-store")
        XCTAssertEqual(capturedPartial, true)
        XCTAssertEqual(answer.accepted, 2)
        XCTAssertEqual(answer.generation, 4)
    }

    private static func readStream(_ stream: InputStream?) -> Data? {
        guard let stream else { return nil }
        stream.open()
        defer { stream.close() }
        var data = Data()
        var buffer = [UInt8](repeating: 0, count: 4096)
        while stream.hasBytesAvailable {
            let count = stream.read(&buffer, maxLength: buffer.count)
            if count > 0 { data.append(buffer, count: count) }
            else { break }
        }
        return data
    }
}

private final class StubURLProtocol: URLProtocol {
    static var handler: ((URLRequest) -> (HTTPURLResponse, Data))?

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        guard let handler = Self.handler else {
            client?.urlProtocol(self, didFailWithError: URLError(.badServerResponse))
            return
        }
        let (resp, data) = handler(request)
        client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: data)
        client?.urlProtocolDidFinishLoading(self)
    }

    override func stopLoading() {}
}
