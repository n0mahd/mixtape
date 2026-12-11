import Foundation
import XCTest
@testable import Mixtape

final class BoardTabTests: XCTestCase {
    private let testOrigin = "https://hub.example.ts.net:7443"
    private let testRPId = "hub.example.ts.net"

    private func makeIsolatedKeychain() -> KeychainStore {
        let suffix = UUID().uuidString.lowercased()
        let store = KeychainStore(
            service: "dev.mixtape.ios.boardtab.test.\(suffix)",
            account: "hub-credentials",
            accessGroup: nil
        )
        addTeardownBlock {
            store.clear()
        }
        return store
    }

    @MainActor
    func testDefaultSelectedTabIsBoardAndTabOrderIsBoardHubSafariSync() {
        let state = AppState(keychain: makeIsolatedKeychain())
        XCTAssertEqual(state.selectedTab, .board)
        XCTAssertEqual(AppState.AppTab.allCases, [.board, .hub, .safariSync])
    }

    @MainActor
    func testOpenHubRoutesBoardPathsToBoardAndOtherPathsToHub() {
        let state = AppState(keychain: makeIsolatedKeychain())

        state.openHub(path: "/skills")
        XCTAssertEqual(state.selectedTab, .hub)
        XCTAssertEqual(state.requestedHubPath, "/skills")

        state.openHub(path: "/board")
        XCTAssertEqual(state.selectedTab, .board)
        XCTAssertEqual(state.requestedHubPath, "/board")

        state.openHub(path: "/cookies")
        XCTAssertEqual(state.selectedTab, .hub)
        XCTAssertEqual(state.requestedHubPath, "/cookies")

        state.openHub(path: "/board?project=mixtape&machine=macbook")
        XCTAssertEqual(state.selectedTab, .board)
        XCTAssertEqual(state.requestedHubPath, "/board?project=mixtape&machine=macbook")

        state.openHub(path: "/board/?project=mixtape#needs")
        XCTAssertEqual(state.selectedTab, .board)

        state.openHub(path: "/BOARD")
        XCTAssertEqual(state.selectedTab, .board)

        state.openHub(path: "/settings#cookies")
        XCTAssertEqual(state.selectedTab, .hub)

        state.openHub(path: "/")
        XCTAssertEqual(state.selectedTab, .hub)

        // Sibling/sub-paths that are not the /board page stay on .hub.
        state.openHub(path: "/boards")
        XCTAssertEqual(state.selectedTab, .hub)

        state.openHub(path: "/board/preview/laptop/att_chart.html")
        XCTAssertEqual(state.selectedTab, .hub)
    }

    @MainActor
    func testUnpairResetsSelectedTabToBoardAndClearsNavigationState() {
        let keychain = makeIsolatedKeychain()
        let state = AppState(keychain: keychain)

        state.openHub(path: "/skills")
        state.selectedTab = .safariSync
        state.noteAuthSessionChanged()
        XCTAssertEqual(state.selectedTab, .safariSync)
        XCTAssertEqual(state.requestedHubPath, "/skills")
        XCTAssertGreaterThan(state.authSessionGeneration, 0)

        state.unpair()

        XCTAssertNil(state.pairedHub)
        XCTAssertNil(state.requestedHubPath)
        XCTAssertEqual(state.authSessionGeneration, 0)
        XCTAssertEqual(state.selectedTab, .board)
    }

    func testResolvePairedURLSupportsBoardAndHubInitialPaths() {
        XCTAssertEqual(
            HubWebView.resolvePairedURL(origin: testOrigin, path: "/board"),
            URL(string: "\(testOrigin)/board")
        )
        XCTAssertEqual(
            HubWebView.resolvePairedURL(origin: testOrigin, path: "/"),
            URL(string: "\(testOrigin)/")
        )
        XCTAssertEqual(
            HubWebView.resolvePairedURL(origin: testOrigin, path: "/board?project=mixtape"),
            URL(string: "\(testOrigin)/board?project=mixtape")
        )
        XCTAssertEqual(
            HubWebView.resolvePairedURL(origin: "\(testOrigin)/", path: "board"),
            URL(string: "\(testOrigin)/board")
        )
        XCTAssertNil(
            HubWebView.resolvePairedURL(origin: "http://hub.example.ts.net:7443", path: "/board")
        )
    }

    func testNavigationPolicyAllowsBoardPreviewSubframesAndHandlesExternalLinksSafely() {
        let previewURL = URL(string: "\(testOrigin)/board/preview/laptop/att_chart_01.html")!
        XCTAssertEqual(
            HubNavigationPolicy.decide(
                url: previewURL,
                hasTargetFrame: true,
                isMainFrame: false,
                pairedOrigin: testOrigin
            ),
            .allow
        )

        let artifactPreviewURL = URL(string: "\(testOrigin)/a/~grant123/index.html")!
        XCTAssertEqual(
            HubNavigationPolicy.decide(
                url: artifactPreviewURL,
                hasTargetFrame: true,
                isMainFrame: false,
                pairedOrigin: testOrigin
            ),
            .allow
        )

        let aboutBlank = URL(string: "about:blank")!
        XCTAssertEqual(
            HubNavigationPolicy.decide(
                url: aboutBlank,
                hasTargetFrame: true,
                isMainFrame: false,
                pairedOrigin: testOrigin
            ),
            .allow
        )

        let aboutSrcdoc = URL(string: "about:srcdoc")!
        XCTAssertEqual(
            HubNavigationPolicy.decide(
                url: aboutSrcdoc,
                hasTargetFrame: true,
                isMainFrame: false,
                pairedOrigin: testOrigin
            ),
            .allow
        )

        // Untrusted preview HTML must NEVER navigate its iframe to external or local-file hosts.
        for blockedSubframe in [
            "https://attacker.example/exfil",
            "http://127.0.0.1:8080/internal",
            "file:///etc/passwd",
        ] {
            let blockedURL = URL(string: blockedSubframe)!
            XCTAssertEqual(
                HubNavigationPolicy.decide(
                    url: blockedURL,
                    hasTargetFrame: true,
                    isMainFrame: false,
                    pairedOrigin: testOrigin
                ),
                .cancel,
                "Expected external subframe \(blockedSubframe) to be cancelled"
            )
        }

        let boardURL = URL(string: "\(testOrigin)/board?project=mixtape")!
        XCTAssertEqual(
            HubNavigationPolicy.decide(
                url: boardURL,
                hasTargetFrame: true,
                isMainFrame: true,
                pairedOrigin: testOrigin
            ),
            .allow
        )

        let hubHomeURL = URL(string: "\(testOrigin)/")!
        XCTAssertEqual(
            HubNavigationPolicy.decide(
                url: hubHomeURL,
                hasTargetFrame: true,
                isMainFrame: true,
                pairedOrigin: testOrigin
            ),
            .allow
        )

        let externalURL = URL(string: "https://github.com/n0mahd/mixtape/pull/143")!
        XCTAssertEqual(
            HubNavigationPolicy.decide(
                url: externalURL,
                hasTargetFrame: true,
                isMainFrame: true,
                pairedOrigin: testOrigin
            ),
            .openExternal(externalURL)
        )

        XCTAssertEqual(
            HubNavigationPolicy.decide(
                url: externalURL,
                hasTargetFrame: false,
                isMainFrame: false,
                pairedOrigin: testOrigin
            ),
            .openTargetBlank(externalURL)
        )

        XCTAssertEqual(
            HubNavigationPolicy.decide(
                url: nil,
                hasTargetFrame: true,
                isMainFrame: true,
                pairedOrigin: testOrigin
            ),
            .cancel
        )
    }

    func testPasskeySecurityGateAllowsBoardAndBlocksBoardPreviewPaths() throws {
        let boardURL = URL(string: "\(testOrigin)/board")!
        XCTAssertFalse(PasskeySecurityGate.isUntrustedArtifactPath("/board"))
        let verified = try PasskeySecurityGate.verifyIPCRequest(
            isMainFrame: true,
            frameScheme: "https",
            frameHost: testRPId,
            framePort: 7443,
            frameURL: boardURL,
            webViewURL: boardURL,
            pairedOrigin: testOrigin,
            requestedRPId: testRPId
        )
        XCTAssertEqual(verified.canonicalOrigin, testOrigin)

        let previewPaths = [
            "/board/preview",
            "/board/preview/",
            "/board/preview?x=1",
            "/board/preview#top",
            "/board/preview/laptop/att_chart.html",
            "/BOARD/PREVIEW/laptop/att_chart.html",
            "/board/%70review/laptop/att_chart.html",
            "/board//preview/laptop/att_chart.html",
            "/foo/%2e%2e/board/preview/laptop/att_chart.html",
        ]
        for badPath in previewPaths {
            XCTAssertTrue(
                PasskeySecurityGate.isUntrustedArtifactPath(badPath),
                "Expected \(badPath) to be treated as untrusted for passkey IPC"
            )
            let url = URL(string: "\(testOrigin)\(badPath)")!
            for isMain in [true, false] {
                XCTAssertThrowsError(
                    try PasskeySecurityGate.verifyIPCRequest(
                        isMainFrame: isMain,
                        frameScheme: "https",
                        frameHost: testRPId,
                        framePort: 7443,
                        frameURL: url,
                        webViewURL: url,
                        pairedOrigin: testOrigin,
                        requestedRPId: testRPId
                    )
                ) { error in
                    guard case PasskeyError.security = error else {
                        return XCTFail("Expected PasskeyError.security, got \(error)")
                    }
                }
            }
        }
        XCTAssertTrue(PasskeySecurityGate.isUntrustedArtifactPath("/board\\preview/x"))

        let bridgeScript = PasskeyBridgeScript.build(hubOrigin: testOrigin)
        XCTAssertTrue(bridgeScript.contains("/board/preview"))
    }
}
