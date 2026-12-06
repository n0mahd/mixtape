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
                    SafariSyncView(state: state)
                        .tabItem {
                            Label("Safari Sync", systemImage: "safari")
                        }
                        .tag(AppState.AppTab.safariSync)

                    HubWebView(state: state)
                        .tabItem {
                            Label("Hub", systemImage: "rectangle.stack")
                        }
                        .tag(AppState.AppTab.hub)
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
    }
}
