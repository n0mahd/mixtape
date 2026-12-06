import SwiftUI
import WebKit

struct HubWebView: View {
    @ObservedObject var state: AppState
    @StateObject private var controller = WebViewController()

    var body: some View {
        ZStack {
            StudioColor.ground.ignoresSafeArea()

            VStack(spacing: 0) {
                StripeTrimBar()
                toolbar
                Rectangle()
                    .fill(StudioColor.hair)
                    .frame(height: 1)

                if let hubURL = initialURL {
                    MixtapeWebViewRepresentable(url: hubURL, controller: controller)
                        .ignoresSafeArea(edges: .bottom)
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
        }
        .onChange(of: state.requestedHubPath) { _, newPath in
            guard let path = newPath, let base = state.pairedHub?.hub else { return }
            let trimmed = base.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
            let suffix = path.hasPrefix("/") ? path : "/" + path
            if let target = URL(string: trimmed + suffix) {
                controller.load(url: target)
            }
            state.requestedHubPath = nil
        }
    }

    private var initialURL: URL? {
        guard let base = state.pairedHub?.hub else { return nil }
        let trimmed = base.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        if let path = state.requestedHubPath {
            let suffix = path.hasPrefix("/") ? path : "/" + path
            return URL(string: trimmed + suffix)
        }
        return URL(string: trimmed + "/")
    }

    private var toolbar: some View {
        HStack(spacing: 10) {
            Button {
                controller.goBack()
            } label: {
                Image(systemName: "chevron.left")
                    .font(.subheadline.weight(.semibold))
            }
            .disabled(!controller.canGoBack)
            .foregroundStyle(controller.canGoBack ? StudioColor.ink : StudioColor.muted.opacity(0.4))

            Button {
                controller.goForward()
            } label: {
                Image(systemName: "chevron.right")
                    .font(.subheadline.weight(.semibold))
            }
            .disabled(!controller.canGoForward)
            .foregroundStyle(controller.canGoForward ? StudioColor.ink : StudioColor.muted.opacity(0.4))

            Text(controller.currentPathLabel)
                .font(.caption.monospaced())
                .foregroundStyle(StudioColor.muted)
                .lineLimit(1)
                .truncationMode(.middle)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.horizontal, 10)
                .padding(.vertical, 5)
                .background(StudioColor.well, in: RoundedRectangle(cornerRadius: 6))

            Button {
                controller.reload()
            } label: {
                if controller.isLoading {
                    ProgressView()
                        .controlSize(.small)
                } else {
                    Image(systemName: "arrow.clockwise")
                        .font(.subheadline.weight(.semibold))
                }
            }
            .foregroundStyle(StudioColor.ink)

            if let safariURL = controller.currentURL ?? initialURL {
                Button {
                    UIApplication.shared.open(safariURL)
                } label: {
                    Image(systemName: "safari")
                        .font(.subheadline.weight(.semibold))
                }
                .foregroundStyle(StudioColor.accent)
                .accessibilityLabel("Open in Safari")
            }
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
        .background(StudioColor.surfaceHead)
    }
}

@MainActor
final class WebViewController: NSObject, ObservableObject, WKNavigationDelegate {
    @Published var canGoBack = false
    @Published var canGoForward = false
    @Published var isLoading = false
    @Published var currentURL: URL?

    weak var webView: WKWebView?
    private var loadedInitial = false

    var currentPathLabel: String {
        guard let url = currentURL else { return "Hub" }
        let host = url.host ?? ""
        let path = url.path.isEmpty ? "/" : url.path
        return "\(host)\(path)"
    }

    func loadInitialIfNeeded(url: URL) {
        guard !loadedInitial else { return }
        loadedInitial = true
        load(url: url)
    }

    func load(url: URL) {
        currentURL = url
        webView?.load(URLRequest(url: url))
    }

    func goBack() {
        webView?.goBack()
    }

    func goForward() {
        webView?.goForward()
    }

    func reload() {
        webView?.reload()
    }

    func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation!) {
        isLoading = true
        syncNavState(webView)
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        isLoading = false
        syncNavState(webView)
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        isLoading = false
        syncNavState(webView)
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        isLoading = false
        syncNavState(webView)
    }

    private func syncNavState(_ webView: WKWebView) {
        canGoBack = webView.canGoBack
        canGoForward = webView.canGoForward
        currentURL = webView.url ?? currentURL
    }
}

private struct MixtapeWebViewRepresentable: UIViewRepresentable {
    let url: URL
    let controller: WebViewController

    func makeUIView(context: Context) -> WKWebView {
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .default()
        let webView = WKWebView(frame: .zero, configuration: config)
        webView.navigationDelegate = controller
        webView.allowsBackForwardNavigationGestures = true
        controller.webView = webView
        controller.loadInitialIfNeeded(url: url)
        return webView
    }

    func updateUIView(_ uiView: WKWebView, context: Context) {}
}
