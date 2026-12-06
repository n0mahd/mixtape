import XCTest
@testable import Mixtape

final class CookieFilterTests: XCTestCase {
    func testNormalizeDomain() {
        XCTAssertEqual(CookieFilter.normalizeDomain(".Linear.App."), "linear.app")
        XCTAssertEqual(CookieFilter.normalizeDomain("app.github.com"), "app.github.com")
        XCTAssertNil(CookieFilter.normalizeDomain("127.0.0.1"))
        XCTAssertNil(CookieFilter.normalizeDomain("192.168.1.5"))
        XCTAssertNil(CookieFilter.normalizeDomain("::1"))
        XCTAssertNil(CookieFilter.normalizeDomain("localhost"))
        XCTAssertNil(CookieFilter.normalizeDomain("dev.localhost"))
    }

    func testHardBlocksHubHostEvenInBlocklistMode() {
        let policy = PolicyAnswer(
            enabled: true,
            role: .source,
            policy: CookiePolicy(mode: .blocklist, rules: [], revoked: [], version: 1),
            hardBlockHosts: [],
            hardBlockNames: ["__Host-mixtape"]
        )
        let cookies = [
            BrowserCookie(
                domain: "hub.example.ts.net",
                name: "__Host-mixtape",
                value: "secret-session",
                path: "/",
                hostOnly: true,
                secure: true,
                httpOnly: true,
                sameSite: "lax"
            ),
        ]

        let prepared = CookieFilter.prepareSiteSync(
            pageHost: "hub.example.ts.net",
            cookies: cookies,
            pairedHubHost: "hub.example.ts.net",
            policy: policy,
            now: 1_700_000_000
        )

        XCTAssertEqual(prepared?.status, .hardBlocked)
        XCTAssertEqual(prepared?.keptCookies.count, 0)
    }

    func testHardBlocksMixtapeCookieNameOnKeptSite() {
        let policy = PolicyAnswer(
            enabled: true,
            role: .source,
            policy: CookiePolicy(
                mode: .allowlist,
                rules: [CookieRule(pattern: "linear.app", verdict: .keep)],
                revoked: [],
                version: 2
            ),
            hardBlockHosts: ["hub.example.ts.net"],
            hardBlockNames: ["__Host-mixtape"]
        )
        let cookies = [
            BrowserCookie(
                domain: ".linear.app",
                name: "lin_session",
                value: "tok123",
                path: "/",
                hostOnly: false,
                secure: true,
                httpOnly: true,
                sameSite: "lax",
                expirationDate: 1_800_000_000
            ),
            BrowserCookie(
                domain: "linear.app",
                name: "__Host-mixtape",
                value: "never-send",
                path: "/",
                hostOnly: true,
                secure: true,
                httpOnly: true,
                sameSite: "lax"
            ),
        ]

        let prepared = CookieFilter.prepareSiteSync(
            pageHost: "app.linear.app",
            cookies: cookies,
            pairedHubHost: "hub.example.ts.net",
            policy: policy,
            now: 1_700_000_000
        )

        XCTAssertEqual(prepared?.status, .kept)
        XCTAssertEqual(prepared?.totalValidCookies, 1)
        XCTAssertEqual(prepared?.keptCookies.count, 1)
        XCTAssertEqual(prepared?.keptCookies.first?.name, "lin_session")
        XCTAssertEqual(prepared?.keptCookies.first?.domain, "linear.app")
        XCTAssertEqual(prepared?.keptCookies.first?.sameSite, "lax")
        XCTAssertEqual(prepared?.keptCookies.first?.expires, 1_800_000_000)
    }

    func testDropsExpiredAndInvalidPrefixCookiesAndRespectsLongestRule() {
        let policy = PolicyAnswer(
            enabled: true,
            role: .source,
            policy: CookiePolicy(
                mode: .allowlist,
                rules: [
                    CookieRule(pattern: "example.com", verdict: .keep),
                    CookieRule(pattern: "pay.example.com", verdict: .revoke),
                ],
                revoked: [CookieKey(domain: "example.com", name: "revoked_one", path: "/")],
                version: 3
            ),
            hardBlockHosts: [],
            hardBlockNames: ["__Host-mixtape"]
        )

        let cookies = [
            // Kept valid cookie
            BrowserCookie(domain: "example.com", name: "sid", value: "ok", path: "/", hostOnly: true, secure: true, httpOnly: true, sameSite: "no_restriction", expirationDate: 1_800_000_000),
            // Expired cookie
            BrowserCookie(domain: "example.com", name: "old", value: "x", path: "/", hostOnly: true, secure: true, httpOnly: true, sameSite: "lax", expirationDate: 1_600_000_000),
            // SameSite=None without Secure
            BrowserCookie(domain: "example.com", name: "bad_ss", value: "x", path: "/", hostOnly: true, secure: false, httpOnly: false, sameSite: "no_restriction"),
            // __Host- with non-root path
            BrowserCookie(domain: "example.com", name: "__Host-bad", value: "x", path: "/app", hostOnly: true, secure: true, httpOnly: true, sameSite: "lax"),
            // Individually revoked cookie
            BrowserCookie(domain: "example.com", name: "revoked_one", value: "x", path: "/", hostOnly: true, secure: true, httpOnly: true, sameSite: "lax"),
            // Subdomain revoked by more specific rule
            BrowserCookie(domain: "pay.example.com", name: "card", value: "x", path: "/", hostOnly: true, secure: true, httpOnly: true, sameSite: "strict"),
        ]

        let prepared = CookieFilter.prepareSiteSync(
            pageHost: "example.com",
            cookies: cookies,
            pairedHubHost: nil,
            policy: policy,
            now: 1_700_000_000
        )

        XCTAssertEqual(prepared?.keptCookies.count, 1)
        XCTAssertEqual(prepared?.keptCookies.first?.name, "sid")
        XCTAssertEqual(prepared?.keptCookies.first?.sameSite, "none")
    }
}
