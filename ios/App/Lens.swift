import SwiftUI

enum Iris {
    static let accent = Color("Iris")
    static let canvas = Color("Canvas")
    static let black = Color("LensBlack")
    static let orange = Color(red: 244 / 255, green: 81 / 255, blue: 25 / 255)
    static let videoWarning = Color(red: 1, green: 0.56, blue: 0.32)
    static let radius: CGFloat = 14

    static func prompt(_ label: String) -> Text {
        Text(label).foregroundColor(.primary.opacity(0.64))
    }
}

extension View {
    func irisTitle(_ title: String) -> some View {
        navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    HStack(spacing: 9) {
                        Image(decorative: "Mark").resizable().frame(width: 32, height: 32).accessibilityHidden(true)
                        Text(title).font(.title.bold()).tracking(-0.8)
                            .lineLimit(1).minimumScaleFactor(0.68)
                    }
                    .fixedSize()
                    .dynamicTypeSize(...DynamicTypeSize.xxLarge)
                    .accessibilityElement(children: .ignore)
                    .accessibilityLabel(title).accessibilityAddTraits(.isHeader)
                }.sharedBackgroundVisibility(.hidden)
            }
    }

    func irisList() -> some View {
        scrollContentBackground(.hidden).background(Iris.canvas)
    }
}

struct LensPage<Content: View>: View {
    @Environment(\.dynamicTypeSize) private var type
    @Environment(\.verticalSizeClass) private var height
    let title: String
    var symbol: String?
    @ViewBuilder var content: Content

    var body: some View {
        GeometryReader { proxy in
            let compact = height == .compact || type.isAccessibilitySize
            let header = compact ? CGFloat(148) : min(400, max(260, proxy.size.height * 0.41))
            ScrollView {
                VStack(spacing: 0) {
                    LensHeader(compact: compact)
                        .frame(height: header)
                    VStack(spacing: compact ? 16 : 22) {
                        HStack(spacing: 10) {
                            if let symbol {
                                Image(systemName: symbol).font(.title2.weight(.semibold))
                                    .foregroundStyle(Iris.accent).accessibilityHidden(true)
                            }
                            Text(title).font(.title.bold()).tracking(-0.6)
                                .multilineTextAlignment(.center).accessibilityAddTraits(.isHeader)
                        }
                        content
                    }
                    .frame(maxWidth: 430)
                    .padding(.horizontal, type.isAccessibilitySize ? 16 : 24)
                    .padding(.top, compact ? 22 : 32)
                    .padding(.bottom, 32)
                    .frame(maxWidth: .infinity, minHeight: max(0, proxy.size.height - header), alignment: .top)
                    .background(Iris.canvas, in: .rect(topLeadingRadius: 32, topTrailingRadius: 32))
                }
            }
            .scrollBounceBehavior(.basedOnSize)
            .scrollDismissesKeyboard(.interactively)
            .background(alignment: .top) {
                Iris.black.frame(height: header + 32)
            }
            .background(Iris.canvas)
        }
        .ignoresSafeArea(.container, edges: .top)
    }
}

// The scale follows the engraved rings from the project artwork. This is
// static and confined to the account flow, never drawn behind a live frame.
private struct LensHeader: View {
    let compact: Bool
    var body: some View {
        GeometryReader { proxy in
            let size = min(proxy.size.width, proxy.size.height * 1.12)
            ZStack {
                if !compact {
                    Canvas { context, bounds in
                        context.translateBy(x: bounds.width / 2, y: bounds.height / 2 + 16)
                        let scale = size / 414
                        context.scaleBy(x: scale, y: scale)
                        let colors = [Color(white: 0.155), Color(white: 0.08), Iris.black]
                        context.fill(
                            Path(ellipseIn: CGRect(x: -240, y: -240, width: 480, height: 480)),
                            with: .radialGradient(
                                Gradient(colors: colors), center: .zero,
                                startRadius: 0, endRadius: 240))
                        let rings: [CGFloat] = [
                            120, 123, 126, 148, 150, 176, 179, 194, 197, 200, 212, 222, 232, 245, 260, 278,
                        ]
                        for (index, r) in rings.enumerated() {
                            let rect = CGRect(x: -r, y: -r, width: r * 2, height: r * 2)
                            context.stroke(
                                Path(ellipseIn: rect),
                                with: .color(
                                    index.isMultiple(of: 3) ? Iris.orange.opacity(0.48) : .white.opacity(0.17)),
                                lineWidth: 0.65)
                        }
                        for i in 0..<180 {
                            let major = i.isMultiple(of: 15)
                            var tick = Path()
                            tick.move(to: CGPoint(x: 0, y: 149))
                            tick.addLine(to: CGPoint(x: 0, y: major ? 135 : i.isMultiple(of: 5) ? 141 : 144))
                            context.stroke(
                                tick, with: .color(major ? Iris.orange : .white.opacity(0.38)),
                                lineWidth: major ? 2 : 0.9)
                            context.rotate(by: .degrees(2))
                        }
                    }
                    .accessibilityHidden(true)
                }
                Image("Wordmark").resizable().scaledToFit()
                    .frame(width: compact ? 146 : size * 0.46)
                    .accessibilityLabel(L.brand).padding(.top, 32)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .clipped()
        }
    }
}

struct EntryField<Content: View>: View {
    let symbol: String
    @ViewBuilder var content: Content
    var body: some View {
        HStack(spacing: 14) {
            Image(systemName: symbol).foregroundStyle(Iris.accent).frame(width: 24).accessibilityHidden(true)
            content.textFieldStyle(.plain)
        }
        .padding(.vertical, 14).padding(.horizontal, 18)
        .frame(minHeight: 60)
    }
}

struct PrimaryAction: ButtonStyle {
    var forward = true
    @Environment(\.isEnabled) private var enabled
    @Environment(\.colorScheme) private var scheme

    func makeBody(configuration: Configuration) -> some View {
        configuration.label.font(.headline)
            .padding(.horizontal, 40).padding(.vertical, 15)
            .frame(maxWidth: .infinity, minHeight: 56)
            .overlay(alignment: .trailing) {
                if forward {
                    Image(systemName: "arrow.right").font(.headline).padding(.trailing, 18).accessibilityHidden(
                        true)
                }
            }
            .foregroundStyle(enabled ? (scheme == .dark ? Color.black : .white) : Iris.accent)
            .background(enabled ? Iris.accent : Iris.orange.opacity(0.16), in: .capsule)
            .opacity(configuration.isPressed ? 0.72 : 1)
            .contentShape(.capsule)
    }
}

struct RecorderOffline: View {
    var body: some View {
        LensPage(title: L.offline, symbol: "wifi.slash") {
            Text(L.network).multilineTextAlignment(.center).foregroundStyle(.primary.opacity(0.7))
                .frame(maxWidth: 300)
            SignOut().font(.headline).buttonStyle(.glass).controlSize(.large).padding(.top, 8)
        }
    }
}

struct MediaCaption: View {
    let name: String
    var live = false
    var expanded = false
    var body: some View {
        HStack(spacing: 7) {
            if live {
                Circle().fill(Iris.orange).frame(width: 7, height: 7)
                    .accessibilityLabel(L.live)
            }
            Text(name).font(expanded ? .title2.bold() : .subheadline.weight(.semibold)).lineLimit(2)
        }
        .foregroundStyle(.white).padding(expanded ? 20 : 12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(LinearGradient(colors: [.clear, .black.opacity(0.82)], startPoint: .top, endPoint: .bottom))
    }
}

struct EmptyScene: View {
    let title: String
    let symbol: String
    var body: some View {
        VStack(spacing: 20) {
            Image(systemName: symbol).font(.largeTitle).foregroundStyle(Iris.accent)
                .frame(width: 96, height: 96)
                .background(Iris.accent.opacity(0.08), in: .circle)
                .overlay(Circle().stroke(Iris.accent.opacity(0.22)).padding(7))
                .accessibilityHidden(true)
            Text(title).font(.title2.bold()).multilineTextAlignment(.center)
        }.padding()
    }
}

struct RecorderLabel: LabelStyle {
    func makeBody(configuration: Configuration) -> some View {
        HStack(spacing: 13) {
            configuration.icon
                .font(.body.weight(.medium))
                .dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .foregroundStyle(Iris.accent)
                .frame(width: 32, height: 32)
                .background(Iris.accent.opacity(0.1), in: .rect(cornerRadius: 11))
                .accessibilityHidden(true)
            configuration.title.font(.body.weight(.medium))
        }
    }
}

struct SectionLabel: View {
    let title: String
    let symbol: String
    init(_ title: String, _ symbol: String) {
        self.title = title
        self.symbol = symbol
    }
    var body: some View {
        HStack(spacing: 7) {
            Image(systemName: symbol).foregroundStyle(Iris.accent).accessibilityHidden(true)
            Text(title).foregroundStyle(.primary)
        }
        .font(.subheadline.weight(.semibold))
    }
}

struct CameraActionLabel: LabelStyle {
    @Environment(\.verticalSizeClass) private var height
    @Environment(\.dynamicTypeSize) private var type

    func makeBody(configuration: Configuration) -> some View {
        VStack(spacing: 8) {
            configuration.icon.font(.title2.weight(.medium))
            if height != .compact && !type.isAccessibilitySize {
                configuration.title.font(.caption.weight(.semibold))
            }
        }.frame(minWidth: 48)
    }
}

// Show the existing localized failure after the alert is dismissed, instead
// of leaving the initial progress indicator running behind it.
struct LoadingScene: View {
    var failure: String?
    var body: some View {
        if let failure {
            EmptyScene(title: failure, symbol: "exclamationmark.triangle")
        } else {
            ProgressView().controlSize(.large).tint(Iris.accent)
        }
    }
}

extension TextField where Label == Text {
    init(iris title: String, text: Binding<String>) {
        self.init(title, text: text, prompt: Iris.prompt(title))
    }
}

extension SecureField where Label == Text {
    init(iris title: String, text: Binding<String>) {
        self.init(title, text: text, prompt: Iris.prompt(title))
    }
}
