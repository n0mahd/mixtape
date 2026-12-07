import AVFoundation
import SwiftUI
import UIKit

/// Camera sheet that scans a Mixtape pairing QR code (`mixtape://pair?hub=...&code=...` or
/// `mixtaped pair ...`) and returns the decoded string once.
struct QRScannerSheet: View {
    let onScanned: (String) -> Void
    @Environment(\.dismiss) private var dismiss
    @State private var permissionStatus: AVAuthorizationStatus = AVCaptureDevice.authorizationStatus(for: .video)
    @State private var cameraError: String?

    var body: some View {
        NavigationStack {
            ZStack {
                Color.black.ignoresSafeArea()

                switch permissionStatus {
                case .authorized:
                    if let cameraError {
                        statusMessage(
                            icon: "camera.fill",
                            title: "Camera unavailable",
                            detail: cameraError
                        )
                    } else {
                        QRScannerRepresentable(
                            onScanned: { payload in
                                let feedback = UINotificationFeedbackGenerator()
                                feedback.notificationOccurred(.success)
                                dismiss()
                                onScanned(payload)
                            },
                            onError: { message in
                                cameraError = message
                            }
                        )
                        .ignoresSafeArea()

                        viewfinderOverlay
                    }

                case .notDetermined:
                    ProgressView("Requesting camera access...")
                        .tint(.white)
                        .foregroundStyle(.white)

                case .denied, .restricted:
                    VStack(spacing: 16) {
                        statusMessage(
                            icon: "camera.metering.unknown",
                            title: "Camera access is off",
                            detail: "Allow Mixtape to use the camera in iOS Settings, or scan the QR code with the built-in Camera app instead."
                        )
                        Button("Open iOS Settings") {
                            if let url = URL(string: UIApplication.openSettingsURLString) {
                                UIApplication.shared.open(url)
                            }
                        }
                        .buttonStyle(.borderedProminent)
                        .tint(StudioColor.accent)
                    }
                    .padding(24)

                @unknown default:
                    statusMessage(
                        icon: "camera.fill",
                        title: "Camera unavailable",
                        detail: "You can also scan the QR code with your iPhone's Camera app."
                    )
                }
            }
            .navigationTitle("Scan Pairing QR")
            .navigationBarTitleDisplayMode(.inline)
            .toolbarColorScheme(.dark, for: .navigationBar)
            .toolbarBackground(.visible, for: .navigationBar)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") { dismiss() }
                        .foregroundStyle(.white)
                }
            }
            .task {
                if permissionStatus == .notDetermined {
                    let granted = await AVCaptureDevice.requestAccess(for: .video)
                    permissionStatus = granted ? .authorized : .denied
                }
            }
        }
    }

    private var viewfinderOverlay: some View {
        VStack(spacing: 20) {
            Spacer()
            RoundedRectangle(cornerRadius: 18)
                .stroke(Color.white.opacity(0.9), lineWidth: 3)
                .frame(width: 240, height: 240)
                .shadow(color: .black.opacity(0.6), radius: 8)
            Text("Point at the QR code on your hub's Machines page")
                .font(.footnote.weight(.medium))
                .foregroundStyle(.white)
                .multilineTextAlignment(.center)
                .padding(.horizontal, 20)
                .padding(.vertical, 8)
                .background(.black.opacity(0.65), in: Capsule())
            Spacer()
        }
        .padding()
        .allowsHitTesting(false)
    }

    private func statusMessage(icon: String, title: String, detail: String) -> some View {
        VStack(spacing: 12) {
            Image(systemName: icon)
                .font(.system(size: 36))
                .foregroundStyle(.white.opacity(0.85))
            Text(title)
                .font(.headline)
                .foregroundStyle(.white)
            Text(detail)
                .font(.subheadline)
                .foregroundStyle(.white.opacity(0.75))
                .multilineTextAlignment(.center)
        }
        .padding(24)
    }
}

private struct QRScannerRepresentable: UIViewControllerRepresentable {
    let onScanned: (String) -> Void
    let onError: (String) -> Void

    func makeUIViewController(context: Context) -> QRScannerController {
        let controller = QRScannerController()
        controller.onScanned = onScanned
        controller.onError = onError
        return controller
    }

    func updateUIViewController(_ uiViewController: QRScannerController, context: Context) {}
}

private final class QRScannerController: UIViewController, AVCaptureMetadataOutputObjectsDelegate {
    var onScanned: ((String) -> Void)?
    var onError: ((String) -> Void)?

    private let session = AVCaptureSession()
    private let sessionQueue = DispatchQueue(label: "dev.mixtapeai.app.qr-scanner")
    private var previewLayer: AVCaptureVideoPreviewLayer?
    private var didScan = false
    private var configured = false

    override func viewDidLoad() {
        super.viewDidLoad()
        view.backgroundColor = .black

        let layer = AVCaptureVideoPreviewLayer(session: session)
        layer.videoGravity = .resizeAspectFill
        layer.frame = view.bounds
        view.layer.addSublayer(layer)
        previewLayer = layer

        configureSession()
    }

    override func viewDidLayoutSubviews() {
        super.viewDidLayoutSubviews()
        previewLayer?.frame = view.bounds
    }

    override func viewWillAppear(_ animated: Bool) {
        super.viewWillAppear(animated)
        sessionQueue.async { [weak self] in
            guard let self, self.configured, !self.session.isRunning else { return }
            self.session.startRunning()
        }
    }

    override func viewWillDisappear(_ animated: Bool) {
        super.viewWillDisappear(animated)
        sessionQueue.async { [weak self] in
            guard let self, self.session.isRunning else { return }
            self.session.stopRunning()
        }
    }

    private func configureSession() {
        sessionQueue.async { [weak self] in
            guard let self else { return }
            guard let device = AVCaptureDevice.default(for: .video) else {
                DispatchQueue.main.async {
                    self.onError?("No camera is available on this device.")
                }
                return
            }

            do {
                let input = try AVCaptureDeviceInput(device: device)
                guard self.session.canAddInput(input) else {
                    DispatchQueue.main.async {
                        self.onError?("Could not start the camera input.")
                    }
                    return
                }
                self.session.addInput(input)

                let output = AVCaptureMetadataOutput()
                guard self.session.canAddOutput(output) else {
                    DispatchQueue.main.async {
                        self.onError?("Could not configure QR code scanning.")
                    }
                    return
                }
                self.session.addOutput(output)
                output.setMetadataObjectsDelegate(self, queue: .main)
                output.metadataObjectTypes = [.qr]

                self.configured = true
                self.session.startRunning()
            } catch {
                DispatchQueue.main.async {
                    self.onError?(error.localizedDescription)
                }
            }
        }
    }

    func metadataOutput(
        _ output: AVCaptureMetadataOutput,
        didOutput metadataObjects: [AVMetadataObject],
        from connection: AVCaptureConnection
    ) {
        guard !didScan,
              let object = metadataObjects.first as? AVMetadataMachineReadableCodeObject,
              object.type == .qr,
              let value = object.stringValue,
              !value.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        else {
            return
        }
        didScan = true
        sessionQueue.async { [weak self] in
            self?.session.stopRunning()
        }
        onScanned?(value)
    }
}
