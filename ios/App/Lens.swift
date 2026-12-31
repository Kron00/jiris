import SwiftUI

enum Iris {
    static let accent = Color.white
    static let inset: CGFloat = 16
    static let canvas = Color.black
    static let black = Color.black
    static let orange = Color(red: 244 / 255, green: 81 / 255, blue: 25 / 255)
    static let live = Color.green
    static let videoWarning = orange
    static let timelineIcon = "clock.arrow.trianglehead.counterclockwise.rotate.90"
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
                    Text(title).font(.title.bold()).tracking(-0.8)
                        .lineLimit(1).minimumScaleFactor(0.68)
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
    let title: String?
    @ViewBuilder var content: Content

    var body: some View {
        GeometryReader { proxy in
            let compact = proxy.size.height < 480 || type.isAccessibilitySize
            ScrollView {
                VStack(spacing: 16) {
                    if let title {
                        Text(title).font(.title2.weight(.semibold))
                            .accessibilityAddTraits(.isHeader)
                    } else {
                        Image("Wordmark").resizable().scaledToFit()
                            .frame(width: compact ? 104 : 132)
                            .accessibilityLabel(L.brand)
                            .padding(.bottom, compact ? 8 : 22)
                    }
                    content
                }
                .frame(maxWidth: 380)
                .padding(.horizontal, type.isAccessibilitySize ? 16 : 28)
                .padding(.vertical, 20)
                .frame(maxWidth: .infinity, minHeight: proxy.size.height)
            }
            .scrollBounceBehavior(.basedOnSize)
            .scrollDismissesKeyboard(.interactively)
        }
        .background(Color.black, ignoresSafeAreaEdges: .all)
    }
}

struct EntryField<Content: View>: View {
    @ViewBuilder var content: Content
    var body: some View {
        content.textFieldStyle(.plain)
            .padding(.vertical, 12).padding(.horizontal, 16)
            .frame(minHeight: 54)
    }
}

struct PrimaryAction: ButtonStyle {
    var forward = true
    var signIn = false
    @Environment(\.isEnabled) private var enabled

    func makeBody(configuration: Configuration) -> some View {
        configuration.label.font(.headline)
            .padding(.horizontal, 40).padding(.vertical, 15)
            .frame(maxWidth: .infinity, minHeight: 56)
            .overlay(alignment: .trailing) {
                if forward && !signIn {
                    Image(systemName: "arrow.right").font(.headline).padding(.trailing, 18).accessibilityHidden(
                        true)
                }
            }
            .foregroundStyle(enabled ? Color.black : Color.white.opacity(0.6))
            .background(enabled ? (signIn ? Iris.orange : Color.white) : Color(white: 0.16),
                in: .rect(cornerRadius: Iris.radius))
            .opacity(configuration.isPressed ? 0.72 : 1)
            .contentShape(.rect(cornerRadius: Iris.radius))
    }
}

struct RecorderOffline: View {
    var body: some View {
        LensPage(title: L.offline) {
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
                Circle().fill(Iris.live).frame(width: 7, height: 7)
                    .accessibilityLabel(L.live)
            }
            Text(name).font(expanded ? .title2.bold() : .subheadline.weight(.semibold)).lineLimit(2)
        }
        .foregroundStyle(.white)
        .shadow(color: .black.opacity(0.9), radius: 2, y: 1)
        .padding(expanded ? 20 : 10)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct EmptyScene: View {
    let title: String
    let symbol: String
    var body: some View {
        VStack(spacing: 20) {
            Image(systemName: symbol).font(.largeTitle).foregroundStyle(Iris.accent)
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
                .frame(width: 24, height: 24)
                .accessibilityHidden(true)
            configuration.title.font(.body.weight(.medium))
        }
    }
}

extension View {
    func recorderList() -> some View {
        listStyle(.plain)
            .environment(\.defaultMinListRowHeight, 54)
            .toggleStyle(RecorderToggle())
            .irisList()
    }
}

private struct RecorderToggle: ToggleStyle {
    func makeBody(configuration: Configuration) -> some View {
        Toggle(isOn: configuration.$isOn) { configuration.label }
            .toggleStyle(.switch).tint(Color(white: 0.58))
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
