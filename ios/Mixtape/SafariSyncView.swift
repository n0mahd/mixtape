import SwiftUI

struct SafariSyncView: View {
    @ObservedObject var state: AppState
    @State private var confirmUnpair = false

    var body: some View {
        ZStack {
            StudioColor.ground.ignoresSafeArea()

            VStack(spacing: 0) {
                StripeTrimBar()

                ScrollView {
                    VStack(alignment: .leading, spacing: 16) {
                        masthead
                        connectionSheet
                        safariExtensionSheet
                        securitySheet
                        unpairSection
                    }
                    .padding(.horizontal, 16)
                    .padding(.vertical, 16)
                }
                .refreshable {
                    await state.refreshStatus()
                }
            }
        }
        .confirmationDialog(
            "Unpair this iPhone?",
            isPresented: $confirmUnpair,
            titleVisibility: .visible
        ) {
            Button("Unpair", role: .destructive) {
                state.unpair()
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("Removes the hub token from this iPhone's Keychain. Cookies already on your hub stay until you clear them there.")
        }
    }

    private var masthead: some View {
        HStack(alignment: .center, spacing: 12) {
            CassetteMark(size: 32)
            VStack(alignment: .leading, spacing: 1) {
                Text("MIXTAPE")
                    .font(.headline.weight(.black))
                    .tracking(1.0)
                    .foregroundStyle(StudioColor.ink)
                Text("Safari Sync")
                    .font(.caption)
                    .foregroundStyle(StudioColor.muted)
            }
            Spacer()
            StatusBadge(label: statusLabel, tone: statusTone)
        }
    }

    private var statusLabel: String {
        if state.errorMessage != nil { return "Offline" }
        guard let policy = state.policy else { return "Checking" }
        if !policy.enabled { return "Cookies off" }
        if !policy.role.isSource { return "Allow source" }
        return "Ready"
    }

    private var statusTone: StatusBadge.Tone {
        if state.errorMessage != nil { return .problem }
        guard let policy = state.policy else { return .neutral }
        if !policy.enabled || !policy.role.isSource { return .waiting }
        return .live
    }

    private var connectionSheet: some View {
        StudioSheet(title: "Hub connection", pill: state.pairedHub?.machine) {
            if let paired = state.pairedHub {
                infoRow(label: "Hub", value: paired.hub, monospaced: true)
                if let policy = state.policy {
                    infoRow(label: "Cookie sync", value: policy.enabled ? "On" : "Off in Hub Settings")
                    infoRow(label: "This iPhone's role", value: policy.role.displayLabel)
                    infoRow(label: "Kept websites", value: keptSummary(policy: policy))
                } else if state.isBusy {
                    HStack(spacing: 8) {
                        ProgressView()
                        Text("Checking hub status...")
                            .font(.footnote)
                            .foregroundStyle(StudioColor.muted)
                    }
                }
            }

            if let callout = actionCallout {
                HStack(alignment: .top, spacing: 8) {
                    Image(systemName: callout.isProblem ? "exclamationmark.circle.fill" : "info.circle.fill")
                        .foregroundStyle(callout.isProblem ? StudioColor.problem : StudioColor.accent)
                        .padding(.top, 1)
                    Text(callout.message)
                        .font(.footnote)
                        .foregroundStyle(callout.isProblem ? StudioColor.problem : StudioColor.ink)
                        .fixedSize(horizontal: false, vertical: true)
                }
                .padding(10)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(
                    (callout.isProblem ? StudioColor.problem : StudioColor.accent).opacity(0.1),
                    in: RoundedRectangle(cornerRadius: 8)
                )
            }

            HStack(spacing: 10) {
                Button {
                    Task { await state.refreshStatus() }
                } label: {
                    HStack(spacing: 6) {
                        if state.isBusy {
                            ProgressView()
                                .controlSize(.small)
                        } else {
                            Image(systemName: "arrow.clockwise")
                        }
                        Text("Refresh")
                    }
                }
                .buttonStyle(SecondaryHardwareButtonStyle())
                .disabled(state.isBusy)

                Button {
                    let target = (state.policy?.enabled == false) ? "/settings#cookies" : "/cookies"
                    state.openHub(path: target)
                } label: {
                    Text(state.policy?.enabled == false ? "Hub Settings" : "Open Cookies")
                }
                .buttonStyle(PrimaryHardwareButtonStyle())
            }
        }
    }

    private var actionCallout: (message: String, isProblem: Bool)? {
        if let err = state.errorMessage {
            return (err, true)
        }
        guard let policy = state.policy else { return nil }
        if !policy.enabled {
            return ("Cookie sync is currently off on your hub. Open Hub Settings to turn it on.", false)
        }
        if !policy.role.isSource {
            return ("One last step: open Cookies on your hub and set this iPhone's role to Source so Safari can push sites you keep.", false)
        }
        return nil
    }

    private func keptSummary(policy: PolicyAnswer) -> String {
        if policy.policy.mode == .blocklist {
            let revoked = policy.policy.rules.filter { $0.verdict == .revoke }.count
            return revoked == 0 ? "All websites" : "All except \(revoked) revoked"
        }
        let kept = policy.policy.rules.filter { $0.verdict == .keep }.count
        return kept == 1 ? "1 website" : "\(kept) websites"
    }

    private var safariExtensionSheet: some View {
        StudioSheet(title: "Turn on Safari extension", pill: "iOS Safari") {
            stepRow(
                number: "1",
                title: "Enable Mixtape in Safari",
                detail: "Open iOS Settings → Apps → Safari → Extensions → Mixtape and switch Allow Extension on."
            )
            stepRow(
                number: "2",
                title: "Sign in like normal",
                detail: "Open any website in Safari and sign in with Face ID, passkeys, 1Password, or SMS codes."
            )
            stepRow(
                number: "3",
                title: "Tap Mixtape in the address bar",
                detail: "Tap the extensions icon in Safari's address bar, pick Mixtape, and tap Sync to send that site's cookies to your hub."
            )

            if let settingsURL = URL(string: UIApplication.openSettingsURLString) {
                Button {
                    UIApplication.shared.open(settingsURL)
                } label: {
                    HStack(spacing: 6) {
                        Image(systemName: "gear")
                        Text("Open iOS Settings")
                    }
                }
                .buttonStyle(SecondaryHardwareButtonStyle())
            }
        }
    }

    private var securitySheet: some View {
        StudioSheet(title: "How your sessions stay private") {
            bullet("Your hub token lives only in this iPhone's Keychain and is never exposed to web pages or extension JavaScript.")
            bullet("Nothing syncs automatically in the background. A site only pushes when you tap Sync in Safari.")
            bullet("Sites you haven't kept on your hub, and your hub's own session cookies, are blocked on-device before anything is sent.")
        }
    }

    private var unpairSection: some View {
        Button {
            confirmUnpair = true
        } label: {
            Text("Unpair this iPhone")
        }
        .buttonStyle(SecondaryHardwareButtonStyle(destructive: true))
    }

    private func infoRow(label: String, value: String, monospaced: Bool = false) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 12) {
            Text(label)
                .font(.footnote)
                .foregroundStyle(StudioColor.muted)
            Spacer()
            Text(value)
                .font(monospaced ? .caption.monospaced() : .footnote.weight(.medium))
                .foregroundStyle(StudioColor.ink)
                .multilineTextAlignment(.trailing)
                .lineLimit(2)
        }
    }

    private func stepRow(number: String, title: String, detail: String) -> some View {
        HStack(alignment: .top, spacing: 10) {
            Text(number)
                .font(.caption.monospaced().weight(.bold))
                .foregroundStyle(StudioColor.ink)
                .frame(width: 22, height: 22)
                .background(StudioColor.well, in: Circle())
            VStack(alignment: .leading, spacing: 2) {
                Text(title)
                    .font(.footnote.weight(.semibold))
                    .foregroundStyle(StudioColor.ink)
                Text(detail)
                    .font(.caption)
                    .foregroundStyle(StudioColor.muted)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private func bullet(_ text: String) -> some View {
        HStack(alignment: .top, spacing: 8) {
            Circle()
                .fill(StudioColor.accent)
                .frame(width: 5, height: 5)
                .padding(.top, 6)
            Text(text)
                .font(.caption)
                .foregroundStyle(StudioColor.muted)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}
