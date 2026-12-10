import SwiftUI
import UIKit

enum StudioColor {
    static let groundUIColor = UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0x0D0C10) : UIColor(hex: 0xF5F2EB) }
    static let accentUIColor = UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0x3EC6E0) : UIColor(hex: 0x1A6F82) }

    static let ground = Color(groundUIColor)
    static let surface = Color(UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0x18171D) : UIColor(hex: 0xFFFFFF) })
    static let surfaceHead = Color(UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0x1F1E25) : UIColor(hex: 0xFAF7F0) })
    static let well = Color(UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0x09080C) : UIColor(hex: 0xEAE5DA) })
    static let hair = Color(UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0x2B2930) : UIColor(hex: 0xE4E0D7) })
    static let ink = Color(UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0xEDEAE4) : UIColor(hex: 0x17171A) })
    static let muted = Color(UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0xA29DAA) : UIColor(hex: 0x5C5866) })
    static let accent = Color(accentUIColor)
    static let problem = Color(UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0xFF6B60) : UIColor(hex: 0xBA2A20) })
    static let primaryFill = Color(UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0xFFF4DC) : UIColor(hex: 0x17171A) })
    static let primaryInk = Color(UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0x0A0A0C) : UIColor(hex: 0xFFF4DC) })
    static let keyTop = Color(UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0x2A2A32) : UIColor(hex: 0xF8F7F4) })
    static let keyBottom = Color(UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0x1F1F26) : UIColor(hex: 0xE5E3DC) })
    static let keyBorder = Color(UIColor { $0.userInterfaceStyle == .dark ? UIColor(hex: 0x383742) : UIColor(hex: 0xB5B2AA) })

    static let live = Color(UIColor(hex: 0x3DBE7A))
    static let waiting = Color(UIColor(hex: 0xFFB800))
    static let cream = Color(UIColor(hex: 0xFFF4DC))
    static let tape = Color(UIColor(hex: 0x0A0A0C))

    static let stripes: [Color] = [
        Color(UIColor(hex: 0xFF4436)), // Skills
        Color(UIColor(hex: 0xFF8A1F)), // Instructions
        Color(UIColor(hex: 0xFFB800)), // Memory
        Color(UIColor(hex: 0x3DBE7A)), // Hooks
        Color(UIColor(hex: 0x3EC6E0)), // MCP servers
    ]
}

private extension UIColor {
    convenience init(hex: UInt32) {
        let r = CGFloat((hex >> 16) & 0xFF) / 255.0
        let g = CGFloat((hex >> 8) & 0xFF) / 255.0
        let b = CGFloat(hex & 0xFF) / 255.0
        self.init(red: r, green: g, blue: b, alpha: 1.0)
    }
}

/// The five-stripe 3pt top trim from Mixtape's Tactile Studio design system.
struct StripeTrimBar: View {
    var body: some View {
        HStack(spacing: 0) {
            ForEach(0 ..< StudioColor.stripes.count, id: \.self) { idx in
                StudioColor.stripes[idx]
            }
        }
        .frame(height: 3)
        .accessibilityHidden(true)
    }
}

/// Vector cassette emblem matching `assets/logo/mixtape-mark.svg`.
struct CassetteMark: View {
    var size: CGFloat = 32

    var body: some View {
        let width = size
        let height = size * (38.0 / 54.0)
        ZStack {
            RoundedRectangle(cornerRadius: size * 0.09, style: .continuous)
                .fill(StudioColor.cream)
                .overlay(
                    RoundedRectangle(cornerRadius: size * 0.09, style: .continuous)
                        .stroke(StudioColor.hair, lineWidth: 0.75)
                )

            VStack(spacing: size * 0.012) {
                ForEach(0 ..< StudioColor.stripes.count, id: \.self) { idx in
                    Rectangle()
                        .fill(StudioColor.stripes[idx])
                        .frame(height: size * 0.044)
                }
                Spacer(minLength: size * 0.05)
                Capsule()
                    .fill(StudioColor.tape)
                    .frame(width: size * 0.56, height: size * 0.185)
                    .overlay(
                        HStack(spacing: size * 0.15) {
                            Circle()
                                .fill(StudioColor.cream)
                                .frame(width: size * 0.11, height: size * 0.11)
                            Circle()
                                .fill(StudioColor.cream)
                                .frame(width: size * 0.11, height: size * 0.11)
                        }
                    )
                Spacer(minLength: size * 0.06)
            }
            .padding(.top, size * 0.055)
            .clipShape(RoundedRectangle(cornerRadius: size * 0.09, style: .continuous))
        }
        .frame(width: width, height: height)
        .accessibilityHidden(true)
    }
}

/// Raised Tactile Studio sheet with a subtle header bar and optional mono count pill.
struct StudioSheet<Content: View>: View {
    let title: String
    let pill: String?
    @ViewBuilder let content: Content

    init(title: String, pill: String? = nil, @ViewBuilder content: () -> Content) {
        self.title = title
        self.pill = pill
        self.content = content()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 8) {
                Text(title)
                    .font(.subheadline.weight(.semibold))
                    .foregroundStyle(StudioColor.ink)
                Spacer()
                if let pill, !pill.isEmpty {
                    Text(pill)
                        .font(.caption.monospaced().weight(.medium))
                        .foregroundStyle(StudioColor.muted)
                        .padding(.horizontal, 8)
                        .padding(.vertical, 3)
                        .background(StudioColor.well, in: Capsule())
                }
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 10)
            .background(StudioColor.surfaceHead)

            Rectangle()
                .fill(StudioColor.hair)
                .frame(height: 1)

            VStack(alignment: .leading, spacing: 12) {
                content
            }
            .padding(14)
        }
        .background(StudioColor.surface)
        .clipShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .stroke(StudioColor.hair, lineWidth: 1)
        )
        .shadow(color: Color.black.opacity(0.06), radius: 6, x: 0, y: 2)
    }
}

struct PrimaryHardwareButtonStyle: ButtonStyle {
    @Environment(\.isEnabled) private var isEnabled

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(.subheadline.weight(.semibold))
            .foregroundStyle(StudioColor.primaryInk)
            .frame(maxWidth: .infinity)
            .padding(.vertical, 12)
            .padding(.horizontal, 16)
            .background(
                RoundedRectangle(cornerRadius: 8, style: .continuous)
                    .fill(StudioColor.primaryFill.opacity(isEnabled ? 1.0 : 0.45))
            )
            .offset(y: configuration.isPressed ? 1 : 0)
            .scaleEffect(configuration.isPressed ? 0.99 : 1.0)
            .animation(.easeOut(duration: 0.1), value: configuration.isPressed)
    }
}

struct SecondaryHardwareButtonStyle: ButtonStyle {
    var destructive: Bool = false

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(.subheadline.weight(.medium))
            .foregroundStyle(destructive ? StudioColor.problem : StudioColor.ink)
            .frame(maxWidth: .infinity)
            .padding(.vertical, 10)
            .padding(.horizontal, 14)
            .background(
                RoundedRectangle(cornerRadius: 8, style: .continuous)
                    .fill(
                        LinearGradient(
                            colors: configuration.isPressed
                                ? [StudioColor.keyBottom, StudioColor.keyTop]
                                : [StudioColor.keyTop, StudioColor.keyBottom],
                            startPoint: .top,
                            endPoint: .bottom
                        )
                    )
            )
            .overlay(
                RoundedRectangle(cornerRadius: 8, style: .continuous)
                    .stroke(destructive ? StudioColor.problem.opacity(0.45) : StudioColor.keyBorder, lineWidth: 1)
            )
            .offset(y: configuration.isPressed ? 1 : 0)
            .animation(.easeOut(duration: 0.1), value: configuration.isPressed)
    }
}

struct StatusBadge: View {
    enum Tone {
        case live
        case waiting
        case problem
        case neutral

        var dotColor: Color {
            switch self {
            case .live: return StudioColor.live
            case .waiting: return StudioColor.waiting
            case .problem: return StudioColor.problem
            case .neutral: return StudioColor.muted
            }
        }
    }

    let label: String
    let tone: Tone

    var body: some View {
        HStack(spacing: 6) {
            Circle()
                .fill(tone.dotColor)
                .frame(width: 8, height: 8)
            Text(label)
                .font(.caption.weight(.semibold))
                .foregroundStyle(StudioColor.ink)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 5)
        .background(StudioColor.well, in: Capsule())
    }
}
