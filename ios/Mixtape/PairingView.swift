import SwiftUI

struct PairingView: View {
    @ObservedObject var state: AppState

    enum EntryMode: String, CaseIterable, Identifiable {
        case command = "Paste command"
        case manual = "Manual"
        var id: String { rawValue }
    }

    @State private var mode: EntryMode = .command
    @State private var commandText: String = ""
    @State private var hubURL: String = ""
    @State private var pairingCode: String = ""
    @State private var deviceName: String = ""
    @State private var showingScanner: Bool = false

    var body: some View {
        ZStack {
            StudioColor.ground.ignoresSafeArea()

            VStack(spacing: 0) {
                StripeTrimBar()

                ScrollView {
                    VStack(alignment: .leading, spacing: 18) {
                        header

                        StudioSheet(title: "Pair this iPhone", pill: "Step 1 of 2") {
                            Button {
                                showingScanner = true
                            } label: {
                                HStack(spacing: 8) {
                                    Image(systemName: "qrcode.viewfinder")
                                    Text("Scan QR Code")
                                }
                            }
                            .buttonStyle(PrimaryHardwareButtonStyle())
                            .disabled(state.isBusy)

                            HStack(spacing: 10) {
                                Rectangle()
                                    .fill(StudioColor.hair)
                                    .frame(height: 1)
                                Text("or enter manually")
                                    .font(.caption)
                                    .foregroundStyle(StudioColor.muted)
                                Rectangle()
                                    .fill(StudioColor.hair)
                                    .frame(height: 1)
                            }
                            .padding(.vertical, 2)

                            Picker("Pairing mode", selection: $mode) {
                                ForEach(EntryMode.allCases) { entry in
                                    Text(entry.rawValue).tag(entry)
                                }
                            }
                            .pickerStyle(.segmented)

                            if mode == .command {
                                VStack(alignment: .leading, spacing: 6) {
                                    Text("Pairing command from your hub")
                                        .font(.caption.weight(.medium))
                                        .foregroundStyle(StudioColor.muted)
                                    TextField(
                                        "mixtaped pair https://hub.tailnet.ts.net:7443 AB12CD",
                                        text: $commandText,
                                        axis: .vertical
                                    )
                                    .lineLimit(2 ... 4)
                                    .textInputAutocapitalization(.never)
                                    .autocorrectionDisabled()
                                    .font(.callout.monospaced())
                                    .padding(10)
                                    .background(StudioColor.well, in: RoundedRectangle(cornerRadius: 8))
                                    .overlay(
                                        RoundedRectangle(cornerRadius: 8)
                                            .stroke(StudioColor.hair, lineWidth: 1)
                                    )
                                }
                            } else {
                                VStack(alignment: .leading, spacing: 10) {
                                    VStack(alignment: .leading, spacing: 6) {
                                        Text("Hub address")
                                            .font(.caption.weight(.medium))
                                            .foregroundStyle(StudioColor.muted)
                                        TextField("https://hub.tailnet.ts.net:7443", text: $hubURL)
                                            .keyboardType(.URL)
                                            .textInputAutocapitalization(.never)
                                            .autocorrectionDisabled()
                                            .font(.callout.monospaced())
                                            .padding(10)
                                            .background(StudioColor.well, in: RoundedRectangle(cornerRadius: 8))
                                            .overlay(
                                                RoundedRectangle(cornerRadius: 8)
                                                    .stroke(StudioColor.hair, lineWidth: 1)
                                            )
                                    }

                                    VStack(alignment: .leading, spacing: 6) {
                                        Text("One-time pairing code")
                                            .font(.caption.weight(.medium))
                                            .foregroundStyle(StudioColor.muted)
                                        TextField("AB12CD", text: $pairingCode)
                                            .textInputAutocapitalization(.characters)
                                            .autocorrectionDisabled()
                                            .font(.callout.monospaced())
                                            .padding(10)
                                            .background(StudioColor.well, in: RoundedRectangle(cornerRadius: 8))
                                            .overlay(
                                                RoundedRectangle(cornerRadius: 8)
                                                    .stroke(StudioColor.hair, lineWidth: 1)
                                            )
                                    }
                                }
                            }

                            VStack(alignment: .leading, spacing: 6) {
                                Text("Device name")
                                    .font(.caption.weight(.medium))
                                    .foregroundStyle(StudioColor.muted)
                                TextField("iPhone", text: $deviceName)
                                    .autocorrectionDisabled()
                                    .font(.callout)
                                    .padding(10)
                                    .background(StudioColor.well, in: RoundedRectangle(cornerRadius: 8))
                                    .overlay(
                                        RoundedRectangle(cornerRadius: 8)
                                            .stroke(StudioColor.hair, lineWidth: 1)
                                    )
                            }

                            if let error = state.errorMessage {
                                HStack(alignment: .top, spacing: 8) {
                                    Image(systemName: "exclamationmark.circle.fill")
                                        .foregroundStyle(StudioColor.problem)
                                        .padding(.top, 1)
                                    Text(error)
                                        .font(.footnote)
                                        .foregroundStyle(StudioColor.problem)
                                }
                                .padding(10)
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .background(
                                    StudioColor.problem.opacity(0.1),
                                    in: RoundedRectangle(cornerRadius: 8)
                                )
                            }

                            Button {
                                Task {
                                    if mode == .command {
                                        await state.pair(usingCommand: commandText, machineName: deviceName)
                                    } else {
                                        await state.pair(hubURL: hubURL, code: pairingCode, machineName: deviceName)
                                    }
                                }
                            } label: {
                                HStack(spacing: 8) {
                                    if state.isBusy {
                                        ProgressView()
                                            .tint(StudioColor.primaryInk)
                                    }
                                    Text(state.isBusy ? "Pairing..." : "Pair with Hub")
                                }
                            }
                            .buttonStyle(PrimaryHardwareButtonStyle())
                            .disabled(state.isBusy || !canSubmit)
                        }

                        StudioSheet(title: "Where to get a code") {
                            stepRow(
                                number: "1",
                                text: "Make sure Tailscale is on so this iPhone can reach your hub."
                            )
                            stepRow(
                                number: "2",
                                text: "Open your hub on any device, go to Machines, and tap Add a machine."
                            )
                            stepRow(
                                number: "3",
                                text: "Tap Scan QR Code above (or scan it with the iPhone Camera app)."
                            )
                        }
                    }
                    .padding(.horizontal, 16)
                    .padding(.vertical, 20)
                }
            }
        }
        .onAppear {
            if deviceName.isEmpty {
                deviceName = state.defaultDeviceName
            }
        }
        .sheet(isPresented: $showingScanner) {
            QRScannerSheet { scanned in
                Task {
                    await state.pair(usingCommand: scanned, machineName: deviceName)
                }
            }
        }
    }

    private var canSubmit: Bool {
        switch mode {
        case .command:
            return !commandText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        case .manual:
            return !hubURL.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                && !pairingCode.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }
    }

    private var header: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 12) {
                CassetteMark(size: 38)
                VStack(alignment: .leading, spacing: 2) {
                    Text("MIXTAPE")
                        .font(.title2.weight(.black))
                        .tracking(1.2)
                        .foregroundStyle(StudioColor.ink)
                    Text("Safari cookie sync & hub companion")
                        .font(.subheadline)
                        .foregroundStyle(StudioColor.muted)
                }
            }
            Text("Sign in normally in Safari with Face ID, passkeys, or 1Password, then tap the Mixtape extension to send that site's cookies to your hub.")
                .font(.footnote)
                .foregroundStyle(StudioColor.muted)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    private func stepRow(number: String, text: String) -> some View {
        HStack(alignment: .top, spacing: 10) {
            Text(number)
                .font(.caption.monospaced().weight(.bold))
                .foregroundStyle(StudioColor.ink)
                .frame(width: 22, height: 22)
                .background(StudioColor.well, in: Circle())
            Text(text)
                .font(.footnote)
                .foregroundStyle(StudioColor.ink)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}
