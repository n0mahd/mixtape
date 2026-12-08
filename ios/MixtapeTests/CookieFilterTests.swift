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

    func testMayKeepAnyAndMayObserveEnforceStrictAllowlistPrivacy() {
        let emptyAllowlist = CookiePolicy(mode: .allowlist, rules: [], revoked: [], version: 1)
        XCTAssertFalse(emptyAllowlist.mayKeepAny)
        XCTAssertFalse(emptyAllowlist.mayObserve(domain: "example.com", hardBlockHosts: []))

        let revokeOnlyAllowlist = CookiePolicy(
            mode: .allowlist,
            rules: [CookieRule(pattern: "example.com", verdict: .revoke)],
            revoked: [],
            version: 2
        )
        XCTAssertFalse(revokeOnlyAllowlist.mayKeepAny)
        XCTAssertFalse(revokeOnlyAllowlist.mayObserve(domain: "example.com", hardBlockHosts: []))

        let allowlist = CookiePolicy(
            mode: .allowlist,
            rules: [
                CookieRule(pattern: "github.com", verdict: .keep),
                CookieRule(pattern: "pay.github.com", verdict: .revoke),
            ],
            revoked: [],
            version: 3
        )
        XCTAssertTrue(allowlist.mayKeepAny)
        XCTAssertTrue(allowlist.mayObserve(domain: "github.com", hardBlockHosts: ["hub.example.ts.net"]))
        XCTAssertTrue(allowlist.mayObserve(domain: "api.github.com", hardBlockHosts: ["hub.example.ts.net"]))
        XCTAssertFalse(allowlist.mayObserve(domain: "pay.github.com", hardBlockHosts: ["hub.example.ts.net"]))
        XCTAssertFalse(allowlist.mayObserve(domain: "private-bank.example", hardBlockHosts: ["hub.example.ts.net"]))
        XCTAssertFalse(allowlist.mayObserve(domain: "hub.example.ts.net", hardBlockHosts: ["hub.example.ts.net"]))

        let blocklist = CookiePolicy(
            mode: .blocklist,
            rules: [CookieRule(pattern: "private-bank.example", verdict: .revoke)],
            revoked: [],
            version: 4
        )
        XCTAssertTrue(blocklist.mayKeepAny)
        XCTAssertTrue(blocklist.mayObserve(domain: "github.com", hardBlockHosts: ["hub.example.ts.net"]))
        XCTAssertTrue(blocklist.mayObserve(domain: "private-bank.example", hardBlockHosts: ["hub.example.ts.net"]))
        XCTAssertFalse(blocklist.mayObserve(domain: "hub.example.ts.net", hardBlockHosts: ["hub.example.ts.net"]))
    }

    func testShouldReportSeenAndPrepareSiteSyncHideUnlistedAllowlistSites() {
        let allowlistPolicy = PolicyAnswer(
            enabled: true,
            role: .source,
            policy: CookiePolicy(
                mode: .allowlist,
                rules: [CookieRule(pattern: "linear.app", verdict: .keep)],
                revoked: [],
                version: 1
            ),
            hardBlockHosts: ["hub.example.ts.net"],
            hardBlockNames: ["__Host-mixtape"]
        )
        XCTAssertTrue(CookieFilter.shouldReportSeen(domain: "linear.app", pairedHubHost: "hub.example.ts.net", policy: allowlistPolicy))
        XCTAssertTrue(CookieFilter.shouldReportSeen(domain: "app.linear.app", pairedHubHost: "hub.example.ts.net", policy: allowlistPolicy))
        XCTAssertFalse(CookieFilter.shouldReportSeen(domain: "unlisted.example", pairedHubHost: "hub.example.ts.net", policy: allowlistPolicy))
        XCTAssertFalse(CookieFilter.shouldReportSeen(domain: "hub.example.ts.net", pairedHubHost: "hub.example.ts.net", policy: allowlistPolicy))
        XCTAssertFalse(CookieFilter.shouldReportSeen(domain: "127.0.0.1", pairedHubHost: "hub.example.ts.net", policy: allowlistPolicy))

        let unkeptCookies = [
            BrowserCookie(domain: "unlisted.example", name: "sid", value: "secret", path: "/", hostOnly: true, secure: true, httpOnly: true, sameSite: "lax"),
        ]
        let prepared = CookieFilter.prepareSiteSync(
            pageHost: "unlisted.example",
            cookies: unkeptCookies,
            pairedHubHost: "hub.example.ts.net",
            policy: allowlistPolicy,
            now: 1_700_000_000
        )
        XCTAssertEqual(prepared?.status, .notSynced)
        XCTAssertEqual(prepared?.totalValidCookies, 0)
        XCTAssertEqual(prepared?.keptCookies.count, 0)

        let emptyAllowlist = PolicyAnswer(
            enabled: true,
            role: .source,
            policy: CookiePolicy(mode: .allowlist, rules: [], revoked: [], version: 1),
            hardBlockHosts: ["hub.example.ts.net"],
            hardBlockNames: ["__Host-mixtape"]
        )
        let emptyPrepared = CookieFilter.prepareSiteSync(
            pageHost: "linear.app",
            cookies: unkeptCookies,
            pairedHubHost: "hub.example.ts.net",
            policy: emptyAllowlist,
            now: 1_700_000_000
        )
        XCTAssertEqual(emptyPrepared?.totalValidCookies, 0)
        XCTAssertEqual(emptyPrepared?.keptCookies.count, 0)

        let blocklistPolicy = PolicyAnswer(
            enabled: true,
            role: .source,
            policy: CookiePolicy(mode: .blocklist, rules: [], revoked: [], version: 2),
            hardBlockHosts: ["hub.example.ts.net"],
            hardBlockNames: ["__Host-mixtape"]
        )
        XCTAssertTrue(CookieFilter.shouldReportSeen(domain: "unlisted.example", pairedHubHost: "hub.example.ts.net", policy: blocklistPolicy))
        XCTAssertFalse(CookieFilter.shouldReportSeen(domain: "hub.example.ts.net", pairedHubHost: "hub.example.ts.net", policy: blocklistPolicy))
    }
}
