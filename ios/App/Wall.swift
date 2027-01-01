import Photos
import SwiftUI

// Observe motion only in tasks for newly visible cameras. A scroll phase
// transition does not invalidate the entire grid or wake a polling timer.
@MainActor @Observable final class WallMotion {
    var scrolling = false
    func waitForIdle() async {
        guard scrolling else { return }
        for await moving in Observations({ self.scrolling }) {
            if !moving || Task.isCancelled { return }
        }
    }
}

// These raw values are persisted. Only a picker change writes wall.size.
// Older versions used Featured as an unsaved fallback.
enum WallSize: Int {
    case featured = 0
    case large = 1
    case grid = 2
}

/// Featherweight Frame 1 wall: draws every visible camera's pre-decoded still at
/// full strength in exact `Wall` positions with no NavigationStack,
/// ScrollView, or decoder setup on the main thread before Frame 1 commits.
struct LaunchWall: View {
    @Environment(Store.self) var store
    @Environment(\.dynamicTypeSize) var type
    @AppStorage("wall.size") private var size = WallSize.large

    private var visible: [Camera] {
        let all = store.launchOrdered.isEmpty ? store.cameras : store.launchOrdered
        let limit = (type.isAccessibilitySize || size == .large) ? 4 : size == .featured ? 5 : 6
        return Array(all.prefix(limit))
    }

    var body: some View {
        let list = visible
        let token = store.session?.token
        let singleColumn = type.isAccessibilitySize || size == .large
        VStack(spacing: 0) {
            WallHeader { WallMenuIcon() }
            Color.clear
                .overlay(alignment: list.count == 1 ? .center : .top) {
                    VStack(spacing: 10) {
                        if singleColumn {
                            ForEach(list) { camera in tile(camera, token: token) }
                        } else if size == .featured {
                            if let first = list.first { tile(first, token: token) }
                            pairRows(Array(list.dropFirst()), token: token)
                        } else {
                            pairRows(list, token: token)
                        }
                    }
                    .padding(.horizontal, Iris.inset)
                    .padding(.top, 8)
                    .fixedSize(horizontal: false, vertical: true)
                }
                .clipped()
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        .safeAreaInset(edge: .bottom, spacing: 0) {
            HomeBar(tabs: HomeTab.available(admin: store.admin), selection: 0) { _ in }
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
        .background(Iris.canvas.ignoresSafeArea())
        .onAppear {
            #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
                Diagnostics.mark("layout")
                if list.contains(where: { Frames.preloaded(token, id: $0.id) != nil }) {
                    Diagnostics.cachedPicture()
                }
            #endif
        }
    }

    @ViewBuilder
    private func pairRows(_ items: [Camera], token: String?) -> some View {
        ForEach(Array(stride(from: 0, to: items.count, by: 2)), id: \.self) { index in
            HStack(spacing: 10) {
                tile(items[index], token: token)
                if index + 1 < items.count {
                    tile(items[index + 1], token: token)
                } else {
                    Color.clear.aspectRatio(16 / 9, contentMode: .fit)
                }
            }
        }
    }

    private func tile(_ camera: Camera, token: String?) -> some View {
        PictureView(camera: camera, stream: nil, preview: Frames.preloaded(token, id: camera.id), showVideo: false)
            .aspectRatio(16 / 9, contentMode: .fit)
            .clipShape(.rect(cornerRadius: Iris.radius))
    }
}

private struct WallMenuIcon: View {
    var body: some View {
        Image(systemName: "ellipsis").font(.title3.weight(.medium))
            .frame(width: 44, height: 44).contentShape(.rect)
    }
}

private struct WallHeader<Trailing: View>: View {
    @ViewBuilder let trailing: () -> Trailing
    var body: some View {
        HStack {
            Text(L.live).font(.title.bold()).tracking(-0.8)
                .lineLimit(1).minimumScaleFactor(0.68)
                .dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .accessibilityAddTraits(.isHeader)
            Spacer()
            trailing()
        }
        .foregroundStyle(.white)
        .frame(height: 54, alignment: .top)
        .padding(.horizontal, Iris.inset)
        .background(.black)
    }
}

struct Wall: View {
    let reselection: Int
    @State private var scroll = ScrollPosition()
    @Environment(Store.self) var store
    @Environment(\.dynamicTypeSize) var type
    @AppStorage("wall.size") private var size = WallSize.large
    @AppStorage("wall.order") private var order = Data()
    @Namespace private var transition
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var focus: Selection?
    @State private var editing = false
    @State private var account = false
    @State private var motion = WallMotion()
    var ordered: [Camera] {
        guard !order.isEmpty,
            let ids = try? JSONDecoder().decode([String].self, from: order), !ids.isEmpty
        else { return store.cameras }
        let byID = Dictionary(uniqueKeysWithValues: store.cameras.map { ($0.id, $0) })
        let idSet = Set(ids)
        return ids.compactMap { byID[$0] } + store.cameras.filter { !idSet.contains($0.id) }
    }
    var body: some View {
        NavigationStack {
            ScrollView {
                let list = ordered
                let hero = size == .featured
                let columns = type.isAccessibilitySize || size == .large ? 1 : 2
                let initialCount = size == .large ? 4 : size == .featured ? 5 : 6
                VStack(spacing: 10) {
                    if hero, let first = list.first { tile(first, initiallyVisible: true) }
                    LazyVGrid(
                        columns: Array(repeating: GridItem(.flexible(), spacing: 10), count: columns), spacing: 10
                    ) {
                        ForEach(Array(list.dropFirst(hero ? 1 : 0).enumerated()), id: \.element.id) { offset, camera in
                            tile(camera, initiallyVisible: (hero ? offset + 1 : offset) < initialCount)
                        }
                    }
                }.padding(.horizontal, Iris.inset).padding(.top, 8)
            }
            .scrollPosition($scroll)
            .defaultScrollAnchor(store.cameras.count == 1 ? .center : .top, for: .alignment)
            .onScrollPhaseChange { _, phase in
                motion.scrolling = phase.isScrolling
                #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
                    if phase.isScrolling { Diagnostics.scroll.begin() } else { Diagnostics.scroll.end() }
                #endif
            }
            .onDisappear {
                motion.scrolling = false
                #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
                    Diagnostics.scroll.end()
                #endif
            }
            #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
                .onAppear {
                    Diagnostics.mark("wall ready")
                    Diagnostics.sample()
                }
            #endif
            .overlay {
                if store.cameras.isEmpty { EmptyScene(title: L.noCameras, symbol: "video.slash") }
            }
            .task(id: ordered.first?.id) {
                if let first = ordered.first { await Frames.rememberFirst(store.api, id: first.id) }
            }
            .background(Iris.canvas)
            .toolbar(.hidden, for: .navigationBar)
            .navigationDestination(isPresented: $account) { AccountView() }
            .safeAreaInset(edge: .top, spacing: 0) {
                WallHeader {
                    Menu {
                        if store.controls && !store.profiles.isEmpty {
                            Section(L.profiles) {
                                ForEach(store.profiles) { profile in
                                    Button {
                                        Task { await store.activate(profile) }
                                    } label: {
                                        if profile.active == true {
                                            Label(profile.name, systemImage: "checkmark")
                                        } else {
                                            Text(profile.name)
                                        }
                                    }
                                }
                            }
                        }
                        Button(L.layout, systemImage: "square.grid.2x2") { editing = true }
                        Button(L.account, systemImage: "person.crop.circle") { account = true }
                            .accessibilityIdentifier("wall.account")
                    } label: { WallMenuIcon() }
                    .buttonStyle(.plain)
                    .accessibilityLabel(L.more)
                    .accessibilityIdentifier("wall.menu")
                }
            }
            .refreshable { await store.perform { try await store.reload() } }
            .sheet(isPresented: $editing) {
                LayoutEditor(cameras: ordered, size: $size, order: $order).modifier(Feedback())
            }
            .fullScreenCover(item: $focus) { selected in
                let list = ordered
                if list.contains(where: { $0.id == selected.id }) {
                    let viewer = CameraView(cameras: list, initialID: selected.id).modifier(Feedback())
                    if reduceMotion {
                        viewer
                    } else {
                        viewer.navigationTransition(.zoom(sourceID: selected.id, in: transition))
                    }
                } else {
                    Color.clear.onAppear { focus = nil }
                }
            }
        }
        .onChange(of: reselection) {
            account = false
            scroll.scrollTo(edge: .top)
        }
    }
    func tile(_ camera: Camera, initiallyVisible: Bool = false) -> some View {
        WallTile(camera: camera, focus: $focus, motion: motion, initiallyVisible: initiallyVisible)
            .matchedTransitionSource(id: camera.id, in: transition)
    }
}

struct Selection: Identifiable {
    let id: String
}

@MainActor private final class TileMetrics {
    var pixels = 0
}

struct WallTile: View {
    @Environment(Store.self) var store
    @Environment(\.scenePhase) var phase
    @Environment(\.displayScale) var scale
    let camera: Camera
    @Binding var focus: Selection?
    let motion: WallMotion
    @State private var lease = UUID()
    @State private var stream: VideoStream?
    @State private var preview: UIImage?
    @State private var visible: Bool
    @State private var metrics = TileMetrics()

    init(camera: Camera, focus: Binding<Selection?>, motion: WallMotion, initiallyVisible: Bool = false) {
        self.camera = camera
        _focus = focus
        self.motion = motion
        _visible = State(initialValue: initiallyVisible)
        _preview = State(initialValue: Frames.preloaded(Store.shared.session?.token, id: camera.id))
        _stream = State(initialValue: Store.shared.streams.existing(camera: camera.id, main: false))
    }

    private struct Activity: Equatable {
        let active: Bool
        let onWall: Bool
        let id: String
    }

    var body: some View {
        let active = store.wallPresented && visible && store.tab == 0 && phase != .background && focus == nil
        let showVideo =
            store.wallPresented && (visible || stream?.hasPicture == true) && store.tab == 0
            && phase != .background && focus == nil
        Button {
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("open camera")
            #endif
            store.markWallPresented()
            if camera.status.state != "disabled" {
                store.streams.prewarmMain(api: store.api, camera: camera.id)
            }
            focus = Selection(id: camera.id)
        } label: {
            PictureView(camera: camera, stream: stream, preview: preview, showVideo: showVideo)
                .aspectRatio(16 / 9, contentMode: .fit)
                .clipShape(.rect(cornerRadius: Iris.radius))
        }
        .buttonStyle(.plain).accessibilityIdentifier("camera." + camera.id)
        .onGeometryChange(for: Int.self) { [scale] proxy in
            Int(proxy.size.width * scale)
        } action: {
            metrics.pixels = $0
        }
        .onScrollVisibilityChange(threshold: 0.01) { visible = $0 }
        .onAppear {
            #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
                if preview != nil { Diagnostics.cachedPicture() }
            #endif
        }
        .onChange(of: camera.status.state) { _, state in
            // Never restart a stream that is already delivering pictures.
            if state == "disabled" {
                store.streams.release(camera: camera.id, main: false, lease: lease, grace: .zero)
                stream = nil
            } else if state == "online", active, stream == nil {
                stream = store.streams.acquire(api: store.api, camera: camera.id, main: false, lease: lease)
            }
        }
        .task(id: Activity(active: active, onWall: store.tab == 0, id: camera.id)) {
            guard active else {
                // Keep visible wall streams alive for a few seconds when opening a single camera,
                // stop off-screen wall tiles after 2 seconds, and release immediately when leaving the tab.
                if phase != .background {
                    let grace: Duration = store.tab != 0 ? .zero : (focus != nil ? .seconds(5) : .seconds(2))
                    store.streams.release(camera: camera.id, main: false, lease: lease, grace: grace)
                    if store.tab != 0 { stream = nil }
                }
                return
            }
            let api = store.api
            let width = max(320, metrics.pixels)
            if preview == nil {
                preview = await Frames.cached(api, id: camera.id, width: width)
                #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
                    if preview != nil && !Task.isCancelled { Diagnostics.cachedPicture() }
                #endif
            }
            guard !Task.isCancelled else { return }
            let canStart = camera.status.state == "online" || stream?.state == .playing
            if canStart {
                if stream == nil || stream?.state == .idle {
                    // A newly exposed tile without a cached picture needs a frame
                    // immediately. During a fling defer decoder work only if an
                    // image is already available for the tile.
                    if preview != nil { await motion.waitForIdle() }
                    guard !Task.isCancelled else { return }
                }
                stream = store.streams.acquire(api: store.api, camera: camera.id, main: false, lease: lease)
            }
            if preview == nil {
                preview = try? await Frames.snapshot(api, id: camera.id, width: width)
                #if JIRIS_METRICS && targetEnvironment(simulator)
                    if preview != nil { Diagnostics.mark("still fetched") }
                #endif
            }
            while !Task.isCancelled {
                do {
                    try await Task.sleep(for: .seconds(60))
                    if let image = try await Frames.snapshot(store.api, id: camera.id, width: width) {
                        preview = image
                    }
                } catch { if Task.isCancelled { return } }
            }
        }
        .onDisappear {
            let grace: Duration =
                phase == .background ? .zero : (focus != nil ? .seconds(5) : (store.tab != 0 ? .zero : .seconds(2)))
            store.streams.release(camera: camera.id, main: false, lease: lease, grace: grace)
        }
    }
}

struct LayoutEditor: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    @State var cameras: [Camera]
    @Binding var size: WallSize
    @Binding var order: Data
    var body: some View {
        NavigationStack {
            List {
                Picker(L.size, selection: $size) {
                    Text(L.large).tag(WallSize.large)
                    Text(L.featured).tag(WallSize.featured)
                    Text(L.grid).tag(WallSize.grid)
                }.pickerStyle(.segmented)
                ForEach(cameras) { Text($0.title) }.onMove { cameras.move(fromOffsets: $0, toOffset: $1) }
            }
            .environment(\.editMode, .constant(.active))
            .irisList().navigationTitle(L.layout)
            .toolbar {
                Button(L.done) {
                    Task {
                        await store.perform {
                            let ids = cameras.map(\.id)
                            if store.admin {
                                _ = try await store.api.send(Route<Empty>("cameras/order", "PUT", ids))
                            }
                            order = try JSONEncoder().encode(ids)
                            dismiss()
                        }
                    }
                }
            }
        }
    }
}

struct WallPlaying: PreferenceKey {
    static let defaultValue = false
    static func reduce(value: inout Bool, nextValue: () -> Bool) {
        let playing = nextValue()
        value = value || playing
    }
}

struct PictureView: View {
    let camera: Camera
    let stream: VideoStream?
    let preview: UIImage?
    var showVideo = true
    var body: some View {
        let live = showVideo && stream?.state == .playing && stream?.stalled == false
        let hasVideo = showVideo && stream?.hasPicture == true
        let offline = camera.status.state != "online" && !live
        let capacityLimited = stream?.capacityLimited == true
        let stalled = showVideo && stream?.stalled == true && !live
        Color(white: 0.085)
            .overlay {
                if let preview {
                    Image(uiImage: preview).resizable().scaledToFit().clipped()
                        .accessibilityHidden(true)
                }
                if showVideo, let stream {
                    VideoSurface(stream: stream).clipped().opacity(hasVideo ? 1 : 0)
                        .accessibilityHidden(true)
                }
            }
            .overlay {
                if capacityLimited || offline || stalled {
                    let warning = capacityLimited ? L.tooManyViewers : offline ? L.offline : L.notLive
                    Label(warning, systemImage: offline ? "wifi.slash" : "video.slash.fill")
                        .font(.caption.bold()).multilineTextAlignment(.center)
                        .foregroundStyle(Iris.videoWarning)
                        .shadow(color: .black, radius: 2)
                        .padding(10)
                        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                }
            }
            .overlay(alignment: .bottomLeading) {
                MediaCaption(name: camera.title, live: live)
            }
            .foregroundStyle(.white)
            .accessibilityElement(children: .combine)
            .preference(key: WallPlaying.self, value: live)
    }
}

enum Photos {
    static func save(data: Data? = nil, file: URL? = nil) async throws {
        guard await PHPhotoLibrary.requestAuthorization(for: .addOnly) == .authorized else {
            throw APIError("photo_permission")
        }
        try await PHPhotoLibrary.shared().performChanges {
            if let data { PHAssetCreationRequest.forAsset().addResource(with: .photo, data: data, options: nil) }
            if let file { PHAssetChangeRequest.creationRequestForAssetFromVideo(atFileURL: file) }
        }
    }
}
