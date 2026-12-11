import SwiftUI

struct ContentView: View {
    @StateObject private var state = AppState()
    @Environment(\.scenePhase) private var scenePhase

    var body: some View {
        Group {
            if state.pairedHub == nil {
                PairingView(state: state)
            } else {
                TabView(selection: $state.selectedTab) {
                    HubWebView(state: state, initialPath: "/board")
                        .tabItem {
                            Label("Board", systemImage: "square.grid.2x2")
                        }
                        .tag(AppState.AppTab.board)

                    HubWebView(state: state, initialPath: "/")
                        .tabItem {
                            Label("Hub", systemImage: "rectangle.stack")
                        }
                        .tag(AppState.AppTab.hub)

                    SafariSyncView(state: state)
                        .tabItem {
                            Label("Safari Sync", systemImage: "safari")
                        }
                        .tag(AppState.AppTab.safariSync)
                }
                .tint(StudioColor.accent)
            }
        }
        .task {
            if state.pairedHub != nil {
                await state.refreshStatus()
            }
        }
        .onChange(of: scenePhase) { _, newPhase in
            if newPhase == .active, state.pairedHub != nil {
                Task { await state.refreshStatus() }
            }
        }
        .onOpenURL { url in
            Task {
                await state.handleIncomingURL(url)
            }
        }
        .alert(
            "Replace hub pairing?",
            isPresented: Binding(
                get: { state.pendingRePair != nil },
                set: { if !$0 { state.pendingRePair = nil } }
            ),
            presenting: state.pendingRePair
        ) { _ in
            Button("Pair with new hub", role: .destructive) {
                Task { await state.confirmPendingRePair() }
            }
            Button("Cancel", role: .cancel) {
                state.pendingRePair = nil
            }
        } message: { input in
            Text("This iPhone is already paired. Switch to \(input.hubURL)?")
        }
    }
}
