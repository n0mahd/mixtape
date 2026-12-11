import Foundation
import SwiftUI
import UIKit

@MainActor
final class AppState: ObservableObject {
    @Published private(set) var pairedHub: PairedHub?
    @Published private(set) var policy: PolicyAnswer?
    @Published private(set) var isBusy: Bool = false
    @Published private(set) var lastRefreshed: Date?
    @Published var errorMessage: String?
    @Published var selectedTab: AppTab = .board
    @Published var requestedHubPath: String?
    @Published var pendingRePair: PairingInput?
    @Published private(set) var authSessionGeneration: Int = 0

    enum AppTab: Hashable, CaseIterable {
        case board
        case hub
        case safariSync
    }

    /// Routes `/board` (including trailing slash, query string, or fragment) to `.board`,
    /// and all other Hub paths to `.hub`.
    static func targetTab(forHubPath path: String) -> AppTab {
        let trimmed = path.trimmingCharacters(in: .whitespacesAndNewlines)
        let withLeadingSlash = trimmed.hasPrefix("/") ? trimmed : "/" + trimmed
        let withoutQuery = withLeadingSlash
            .split(separator: "?", maxSplits: 1, omittingEmptySubsequences: false)
            .first
            .map(String.init) ?? withLeadingSlash
        let withoutFragment = withoutQuery
            .split(separator: "#", maxSplits: 1, omittingEmptySubsequences: false)
            .first
            .map(String.init) ?? withoutQuery
        let normalized = withoutFragment
            .lowercased()
            .trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        return normalized == "board" ? .board : .hub
    }

    private let keychain: KeychainStore
    private let client: HubClient

    init(keychain: KeychainStore = .shared, client: HubClient = .shared) {
        self.keychain = keychain
        self.client = client
        self.pairedHub = keychain.load()
    }

    var defaultDeviceName: String {
        let name = UIDevice.current.name.trimmingCharacters(in: .whitespacesAndNewlines)
        return name.isEmpty ? "iPhone" : name
    }

    func pair(usingCommand command: String, machineName: String) async {
        errorMessage = nil
        switch PairingParser.parseCommand(command) {
        case .success(let input):
            await performPair(input: input, machineName: machineName)
        case .failure(let err):
            errorMessage = err.localizedDescription
        }
    }

    func pair(hubURL: String, code: String, machineName: String) async {
        errorMessage = nil
        switch PairingParser.parse(hubURL: hubURL, code: code) {
        case .success(let input):
            await performPair(input: input, machineName: machineName)
        case .failure(let err):
            errorMessage = err.localizedDescription
        }
    }

    func handleIncomingURL(_ url: URL) async {
        errorMessage = nil
        switch PairingParser.parseURL(url) {
        case .success(let input):
            if pairedHub == nil {
                await performPair(input: input, machineName: defaultDeviceName)
            } else {
                pendingRePair = input
            }
        case .failure(let err):
            errorMessage = err.localizedDescription
        }
    }

    func confirmPendingRePair() async {
        guard let input = pendingRePair else { return }
        pendingRePair = nil
        await performPair(input: input, machineName: pairedHub?.machine ?? defaultDeviceName)
    }

    private func performPair(input: PairingInput, machineName: String) async {
        let trimmedMachine = machineName.trimmingCharacters(in: .whitespacesAndNewlines)
        let finalMachine = trimmedMachine.isEmpty ? defaultDeviceName : trimmedMachine

        isBusy = true
        defer { isBusy = false }

        do {
            let replaces = (pairedHub?.hub == input.hubURL) ? pairedHub?.token : nil
            let paired = try await client.pair(
                hubURL: input.hubURL,
                code: input.code,
                machineName: finalMachine,
                replaces: replaces
            )
            try keychain.save(paired)
            pairedHub = paired

            // Immediately advertise Safari + local source consent so this iPhone appears on /cookies.
            if let syncAnswer = try? await client.registerSafariSource(paired: paired) {
                policy = syncAnswer.policy
            } else {
                policy = try? await client.fetchPolicy(paired: paired)
            }
            lastRefreshed = Date()
            selectedTab = .board
        } catch {
            errorMessage = error.localizedDescription
        }
    }

    func refreshStatus() async {
        guard let paired = pairedHub else { return }
        isBusy = true
        errorMessage = nil
        defer { isBusy = false }

        do {
            // Re-affirm Safari + local source consent while fetching latest policy in one round-trip.
            let syncAnswer = try await client.registerSafariSource(paired: paired)
            policy = syncAnswer.policy
            lastRefreshed = Date()
        } catch let err as HubClientError where err == .unauthorized {
            errorMessage = err.localizedDescription
        } catch {
            // Fall back to read-only policy fetch if sync failed for any reason.
            do {
                policy = try await client.fetchPolicy(paired: paired)
                lastRefreshed = Date()
            } catch {
                errorMessage = error.localizedDescription
            }
        }
    }

    func openHub(path: String) {
        requestedHubPath = path
        selectedTab = Self.targetTab(forHubPath: path)
    }

    @discardableResult
    func noteAuthSessionChanged() -> Int {
        authSessionGeneration &+= 1
        return authSessionGeneration
    }

    func unpair() {
        keychain.clear()
        pairedHub = nil
        policy = nil
        lastRefreshed = nil
        errorMessage = nil
        requestedHubPath = nil
        authSessionGeneration = 0
        selectedTab = .board
    }
}
