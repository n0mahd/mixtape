import SafariServices
import SwiftUI
import UIKit
import WebKit

struct HubWebView: View {
    @ObservedObject var state: AppState
    let initialPath: String
    @StateObject private var controller = WebViewController()

    init(state: AppState, initialPath: String = "/") {
        self.state = state
        self.initialPath = initialPath
    }

    private var handledTab: AppState.AppTab {
        AppState.targetTab(forHubPath: initialPath)
    }

    var body: some View {
        ZStack {
            StudioColor.ground.ignoresSafeArea()

            if let hubURL = initialURL, let pairedOrigin = canonicalPairedOrigin {
                MixtapeWebViewRepresentable(
                    url: hubURL,
                    pairedOrigin: pairedOrigin,
                    authSessionGeneration: state.authSessionGeneration,
                    onAuthSessionChanged: { [weak state] in
                        state?.noteAuthSessionChanged() ?? 0
                    },
                    controller: controller
                )
                .id("\(pairedOrigin)#\(initialPath)")
            } else {
                VStack(spacing: 10) {
                    Text("Hub address unavailable")
                        .font(.headline)
                        .foregroundStyle(StudioColor.ink)
                    Text("Pair this iPhone again to open your hub.")
                        .font(.footnote)
                        .foregroundStyle(StudioColor.muted)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .sheet(item: $controller.safariSheet) { sheet in
            SafariSheetView(url: sheet.url)
                .ignoresSafeArea()
        }
        .onChange(of: state.requestedHubPath) { _, newPath in
            consumeRequestedPathIfMatching(newPath, skipIfAlreadyCurrent: false)
        }
        .onAppear {
            controller.onAuthSessionChanged = { [weak state] in
                state?.noteAuthSessionChanged() ?? 0
            }
            consumeRequestedPathIfMatching(state.requestedHubPath, skipIfAlreadyCurrent: true)
            controller.syncAuthSessionIfNeeded(currentGeneration: state.authSessionGeneration)
        }
        .onChange(of: state.pairedHub?.hub) { _, newHub in
            if newHub == nil {
                controller.teardown()
            }
        }
    }

    private func consumeRequestedPathIfMatching(_ path: String?, skipIfAlreadyCurrent: Bool) {
        guard let path,
              AppState.targetTab(forHubPath: path) == handledTab
        else {
            return
        }
        if let origin = canonicalPairedOrigin,
           let target = Self.resolvePairedURL(origin: origin, path: path)
        {
            if !skipIfAlreadyCurrent || controller.currentURL != target {
                controller.load(url: target, authSessionGeneration: state.authSessionGeneration)
            }
        }
        state.requestedHubPath = nil
    }

    private var canonicalPairedOrigin: String? {
        guard let raw = state.pairedHub?.hub,
              let parsed = PasskeySecurityGate.parseHTTPSOrigin(raw)
        else {
            return nil
        }
        return parsed.canonicalString
    }

    private var initialURL: URL? {
        guard let origin = canonicalPairedOrigin else { return nil }
        if let path = state.requestedHubPath,
           AppState.targetTab(forHubPath: path) == handledTab,
           let target = Self.resolvePairedURL(origin: origin, path: path)
        {
            return target
        }
        return Self.resolvePairedURL(origin: origin, path: initialPath)
            ?? URL(string: origin + "/")
    }

    static func resolvePairedURL(origin: String, path: String) -> URL? {
        let trimmedOrigin = origin.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        let trimmedPath = path.trimmingCharacters(in: .whitespacesAndNewlines)
        let suffix: String
        if trimmedPath.isEmpty {
            suffix = "/"
        } else if trimmedPath.hasPrefix("/") {
            suffix = trimmedPath
        } else {
            suffix = "/" + trimmedPath
        }
        guard let target = URL(string: trimmedOrigin + suffix),
              PasskeySecurityGate.matchesPairedOrigin(url: target, pairedOrigin: origin)
        else {
            return nil
        }
        return target
    }
}

enum HubNavigationDecision: Equatable {
    case allow
    case cancel
    case openTargetBlank(URL)
    case openExternal(URL)
}

enum HubNavigationPolicy {
    static func decide(
        url: URL?,
        hasTargetFrame: Bool,
        isMainFrame: Bool,
        pairedOrigin: String?
    ) -> HubNavigationDecision {
        guard let url else {
            return .cancel
        }

        // target="_blank" links: open inside in-app SFSafariViewController (never spawn a popup WKWebView).
        if !hasTargetFrame {
            return .openTargetBlank(url)
        }

        let scheme = url.scheme?.lowercased() ?? ""
        let isAllowedOrigin = scheme == "about"
            || PasskeySecurityGate.matchesPairedOrigin(url: url, pairedOrigin: pairedOrigin)

        // Subframe loads (including sandboxed /board/preview/... and /a/~grant/... previews)
        // stay inside WKWebView ONLY for about: or the paired Hub origin; external subframe
        // navigations are cancelled so untrusted preview HTML cannot redirect to third-party hosts.
        if !isMainFrame {
            return isAllowedOrigin ? .allow : .cancel
        }

        if isAllowedOrigin {
            return .allow
        }

        // External top-level navigations never load inside the passkey-capable Hub WKWebView.
        return .openExternal(url)
    }
}

struct SafariSheetItem: Identifiable, Equatable {
    let id = UUID()
    let url: URL
    let isHandoff: Bool
}

@MainActor
final class WebViewController: NSObject, ObservableObject, WKNavigationDelegate, WKUIDelegate {
    @Published var isLoading = false
    @Published var currentURL: URL?
    @Published var safariSheet: SafariSheetItem?

    weak var webView: WKWebView?
    private weak var refreshControl: UIRefreshControl?
    private var pairedOrigin: String?
    private var loadedOrigin: String?
    private var lastPath: String?
    private var lastLoadedAuthGeneration: Int?
    private var isReloadingForAuthSync = false
    private let authenticator: NativePasskeyAuthenticator
    var onAuthSessionChanged: (() -> Int)?

    init(authenticator: NativePasskeyAuthenticator = .shared) {
        self.authenticator = authenticator
        super.init()
    }

    func attach(
        webView: WKWebView,
        pairedOrigin: String,
        initialURL: URL,
        authSessionGeneration: Int
    ) {
        if self.webView !== webView || self.pairedOrigin != pairedOrigin {
            teardown()
            self.webView = webView
            self.pairedOrigin = pairedOrigin

            let rc = UIRefreshControl()
            rc.tintColor = StudioColor.accentUIColor
            rc.addTarget(self, action: #selector(handlePullToRefresh), for: .valueChanged)
            webView.scrollView.refreshControl = rc
            self.refreshControl = rc
        }
        if loadedOrigin != pairedOrigin {
            loadedOrigin = pairedOrigin
            load(url: initialURL, authSessionGeneration: authSessionGeneration)
        }
    }

    func syncAuthSessionIfNeeded(currentGeneration: Int) {
        guard let loadedGeneration = lastLoadedAuthGeneration,
              loadedGeneration != currentGeneration
        else {
            return
        }
        lastLoadedAuthGeneration = currentGeneration
        isReloadingForAuthSync = true
        webView?.reload()
    }

    private func notifyAuthSessionChanged() {
        if let nextGeneration = onAuthSessionChanged?() {
            lastLoadedAuthGeneration = nextGeneration
        }
    }

    func teardown() {
        if let ucc = webView?.configuration.userContentController {
            ucc.removeScriptMessageHandler(forName: PasskeyBridgeScript.handlerName, contentWorld: .page)
            ucc.removeAllUserScripts()
        }
        refreshControl?.endRefreshing()
        safariSheet = nil
        pairedOrigin = nil
        loadedOrigin = nil
        lastPath = nil
        lastLoadedAuthGeneration = nil
        isReloadingForAuthSync = false
        webView = nil
    }

    func load(url: URL, authSessionGeneration: Int? = nil) {
        if let authSessionGeneration {
            lastLoadedAuthGeneration = authSessionGeneration
        }
        isReloadingForAuthSync = false
        currentURL = url
        webView?.load(URLRequest(url: url))
    }

    @objc private func handlePullToRefresh() {
        webView?.reload()
    }

    func dismissHandoffSheetIfNeeded() {
        if safariSheet?.isHandoff == true {
            safariSheet = nil
        }
    }

    // MARK: - Navigation & Origin Lock

    func webView(
        _ webView: WKWebView,
        decidePolicyFor navigationAction: WKNavigationAction,
        decisionHandler: @escaping (WKNavigationActionPolicy) -> Void
    ) {
        let decision = HubNavigationPolicy.decide(
            url: navigationAction.request.url,
            hasTargetFrame: navigationAction.targetFrame != nil,
            isMainFrame: navigationAction.targetFrame?.isMainFrame ?? false,
            pairedOrigin: pairedOrigin
        )
        switch decision {
        case .allow:
            decisionHandler(.allow)
        case .cancel:
            decisionHandler(.cancel)
        case .openTargetBlank(let url):
            handleTargetBlankNavigation(navigationAction, url: url)
            decisionHandler(.cancel)
        case .openExternal(let url):
            openExternalURL(url)
            decisionHandler(.cancel)
        }
    }

    func webView(
        _ webView: WKWebView,
        createWebViewWith configuration: WKWebViewConfiguration,
        for navigationAction: WKNavigationAction,
        windowFeatures: WKWindowFeatures
    ) -> WKWebView? {
        guard let url = navigationAction.request.url else {
            return nil
        }
        handleTargetBlankNavigation(navigationAction, url: url)
        return nil
    }

    /// Unified fail-closed gate for both `decidePolicyFor` (`targetFrame == nil`) and
    /// `createWebViewWith`. Non-main-frame sources are always denied; direct `<a target="_blank">`
    /// clicks (`.linkActivated`) open in the appropriate sheet/browser; every other navigation type
    /// (`.other` `window.open`, `.formSubmitted` programmatic `form.submit()`, etc.) is restricted
    /// strictly to paired-origin hand-off / approval paths.
    private func handleTargetBlankNavigation(_ navigationAction: WKNavigationAction, url: URL) {
        guard navigationAction.sourceFrame.isMainFrame else {
            return
        }
        if navigationAction.navigationType == .linkActivated {
            openTargetBlankURL(url)
            return
        }
        if PasskeySecurityGate.shouldAllowProgrammaticPopup(
            url: url,
            sourceIsMainFrame: navigationAction.sourceFrame.isMainFrame,
            pairedOrigin: pairedOrigin
        ) {
            safariSheet = SafariSheetItem(url: url, isHandoff: true)
        }
    }

    private func openTargetBlankURL(_ url: URL) {
        if PasskeySecurityGate.matchesPairedOrigin(url: url, pairedOrigin: pairedOrigin) {
            let isHandoff = PasskeySecurityGate.isHandoffOrApprovalPath(url.path)
            safariSheet = SafariSheetItem(url: url, isHandoff: isHandoff)
            return
        }
        openExternalURL(url)
    }

    private func openExternalURL(_ url: URL) {
        let scheme = url.scheme?.lowercased() ?? ""
        if PasskeySecurityGate.isValidSafariSheetURL(url) {
            safariSheet = SafariSheetItem(url: url, isHandoff: false)
        } else if scheme == "mailto" || scheme == "tel" {
            UIApplication.shared.open(url)
        }
    }

    func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation!) {
        isLoading = true
        currentURL = webView.url ?? currentURL
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        isLoading = false
        refreshControl?.endRefreshing()
        let finishedURL = webView.url
        currentURL = finishedURL ?? currentURL

        let previousPath = lastPath
        let newPath = finishedURL?.path
        lastPath = newPath

        let wasSyncReload = isReloadingForAuthSync
        isReloadingForAuthSync = false

        // Auto-dismiss the 1Password / Safari hand-off sheet as soon as the Hub WKWebView
        // finishes navigating away from /signin after approval, and notify sibling tabs
        // sharing WKWebsiteDataStore.default() so they refresh with the new session cookie.
        if let newPath,
           !newPath.hasPrefix("/signin"),
           previousPath?.hasPrefix("/signin") == true
        {
            if safariSheet?.isHandoff == true {
                safariSheet = nil
            }
            if !wasSyncReload {
                notifyAuthSessionChanged()
            }
        } else if safariSheet?.isHandoff == true,
                  let newPath,
                  !newPath.hasPrefix("/signin"),
                  previousPath == nil
        {
            safariSheet = nil
            if !wasSyncReload {
                notifyAuthSessionChanged()
            }
        }
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        isLoading = false
        isReloadingForAuthSync = false
        refreshControl?.endRefreshing()
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        isReloadingForAuthSync = false
        isLoading = false
        refreshControl?.endRefreshing()
    }

    // MARK: - Fail-Closed Passkey IPC Handler

    func handlePasskeyMessage(_ message: WKScriptMessage) async -> [String: Any] {
        guard let body = message.body as? [String: Any],
              let action = body["action"] as? String
        else {
            return PasskeyError.invalidInput("Malformed passkey IPC payload.").toIPCErrorDictionary()
        }

        let requestedRPId: String? = {
            guard let opts = body["options"] as? [String: Any] else { return nil }
            if action == "create", let rp = opts["rp"] as? [String: Any] {
                return rp["id"] as? String
            }
            if action == "get" {
                return opts["rpId"] as? String
            }
            return nil
        }()

        let frameOrigin = message.frameInfo.securityOrigin
        let verified: PasskeySecurityGate.VerifiedOrigin
        do {
            verified = try PasskeySecurityGate.verifyIPCRequest(
                isMainFrame: message.frameInfo.isMainFrame,
                frameScheme: frameOrigin.protocol,
                frameHost: frameOrigin.host,
                framePort: frameOrigin.port,
                frameURL: message.frameInfo.request.url,
                webViewURL: message.webView?.url,
                pairedOrigin: pairedOrigin,
                requestedRPId: requestedRPId
            )
        } catch let error as PasskeyError {
            return error.toIPCErrorDictionary()
        } catch {
            return PasskeyError.security("Passkey IPC origin verification failed.").toIPCErrorDictionary()
        }

        switch action {
        case "handoffDone":
            dismissHandoffSheetIfNeeded()
            notifyAuthSessionChanged()
            return ["ok": true, "result": ["dismissed": true]]

        case "status":
            let allowIds = body["allowIds"] as? [String]
            let st = authenticator.status(rpId: verified.rpId, allowIds: allowIds)
            return ["ok": true, "result": st.toDictionary()]

        case "create":
            do {
                let options = try decodeOptions(CreatePasskeyOptions.self, from: body["options"])
                let response = try await authenticator.create(origin: verified.canonicalOrigin, options: options)
                notifyAuthSessionChanged()
                return ["ok": true, "result": response.toDictionary()]
            } catch let error as PasskeyError {
                return error.toIPCErrorDictionary()
            } catch {
                return PasskeyError.store("Passkey creation failed.").toIPCErrorDictionary()
            }

        case "get":
            do {
                let options = try decodeOptions(GetPasskeyOptions.self, from: body["options"])
                let response = try await authenticator.get(origin: verified.canonicalOrigin, options: options)
                notifyAuthSessionChanged()
                return ["ok": true, "result": response.toDictionary()]
            } catch let error as PasskeyError {
                return error.toIPCErrorDictionary()
            } catch {
                return PasskeyError.store("Passkey assertion failed.").toIPCErrorDictionary()
            }

        default:
            return PasskeyError.invalidInput("Unknown passkey IPC action.").toIPCErrorDictionary()
        }
    }

    private func decodeOptions<T: Decodable>(_ type: T.Type, from raw: Any?) throws -> T {
        guard let dict = raw as? [String: Any],
              JSONSerialization.isValidJSONObject(dict)
        else {
            throw PasskeyError.invalidInput("Missing or invalid WebAuthn options.")
        }
        do {
            let data = try JSONSerialization.data(withJSONObject: dict)
            return try JSONDecoder().decode(T.self, from: data)
        } catch {
            throw PasskeyError.invalidInput("Could not decode WebAuthn options.")
        }
    }
}

/// Weak trampoline avoiding a retain cycle between `WKUserContentController` and `WebViewController`.
private final class WeakPasskeyMessageHandler: NSObject, WKScriptMessageHandlerWithReply {
    weak var controller: WebViewController?

    init(controller: WebViewController) {
        self.controller = controller
    }

    func userContentController(
        _ userContentController: WKUserContentController,
        didReceive message: WKScriptMessage,
        replyHandler: @escaping (Any?, String?) -> Void
    ) {
        guard let controller else {
            replyHandler(PasskeyError.security("Hub view is no longer active.").toIPCErrorDictionary(), nil)
            return
        }
        Task { @MainActor in
            let reply = await controller.handlePasskeyMessage(message)
            replyHandler(reply, nil)
        }
    }
}

private struct MixtapeWebViewRepresentable: UIViewRepresentable {
    let url: URL
    let pairedOrigin: String
    let authSessionGeneration: Int
    let onAuthSessionChanged: () -> Int
    let controller: WebViewController

    func makeUIView(context: Context) -> WKWebView {
        controller.onAuthSessionChanged = onAuthSessionChanged
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .default()
        config.applicationNameForUserAgent = "MixtapeIOS/1"
        config.preferences.javaScriptCanOpenWindowsAutomatically = true

        let rpId = PasskeySecurityGate.parseHTTPSOrigin(pairedOrigin)?.host ?? ""
        let initialStatus = NativePasskeyAuthenticator.shared.status(rpId: rpId)
        let bridgeSource = PasskeyBridgeScript.build(
            hubOrigin: pairedOrigin,
            backend: initialStatus.backend,
            credentialBackend: initialStatus.credentialBackend
        )
        let userScript = WKUserScript(
            source: bridgeSource,
            injectionTime: .atDocumentStart,
            forMainFrameOnly: true,
            in: .page
        )

        let ucc = WKUserContentController()
        ucc.addUserScript(userScript)
        ucc.addScriptMessageHandler(
            WeakPasskeyMessageHandler(controller: controller),
            contentWorld: .page,
            name: PasskeyBridgeScript.handlerName
        )
        config.userContentController = ucc

        let webView = WKWebView(frame: .zero, configuration: config)
        webView.navigationDelegate = controller
        webView.uiDelegate = controller
        webView.allowsBackForwardNavigationGestures = true
        webView.isOpaque = false
        webView.backgroundColor = .clear
        webView.scrollView.backgroundColor = .clear
        webView.underPageBackgroundColor = StudioColor.groundUIColor

        controller.attach(
            webView: webView,
            pairedOrigin: pairedOrigin,
            initialURL: url,
            authSessionGeneration: authSessionGeneration
        )
        return webView
    }

    func updateUIView(_ uiView: WKWebView, context: Context) {}

    static func dismantleUIView(_ uiView: WKWebView, coordinator: ()) {
        uiView.configuration.userContentController.removeScriptMessageHandler(
            forName: PasskeyBridgeScript.handlerName,
            contentWorld: .page
        )
        uiView.configuration.userContentController.removeAllUserScripts()
    }
}

private struct SafariSheetView: UIViewControllerRepresentable {
    let url: URL

    func makeUIViewController(context: Context) -> SFSafariViewController {
        let config = SFSafariViewController.Configuration()
        config.entersReaderIfAvailable = false
        config.barCollapsingEnabled = true
        let vc = SFSafariViewController(url: url, configuration: config)
        vc.dismissButtonStyle = .close
        vc.preferredControlTintColor = StudioColor.accentUIColor
        return vc
    }

    func updateUIViewController(_ uiViewController: SFSafariViewController, context: Context) {}
}
