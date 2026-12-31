import AVFoundation
import AVKit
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

struct Wall: View {
    @Environment(Store.self) var store
    @Environment(\.dynamicTypeSize) var type
    @AppStorage("wall.size") private var size = WallSize.large
    @AppStorage("wall.order") private var order = Data()
    @State private var focus: Selection?
    @State private var editing = false
    @State private var account = false
    @State private var motion = WallMotion()
    var ordered: [Camera] {
        let ids = (try? JSONDecoder().decode([String].self, from: order)) ?? []
        return ids.compactMap(store.camera) + store.cameras.filter { !ids.contains($0.id) }
    }
    var body: some View {
        NavigationStack {
            ScrollView {
                let list = ordered
                let hero = size == .featured
                let columns = type.isAccessibilitySize || size == .large ? 1 : 2
                VStack(spacing: 10) {
                    if hero, let first = list.first { tile(first) }
                    LazyVGrid(
                        columns: Array(repeating: GridItem(.flexible(), spacing: 10), count: columns), spacing: 10
                    ) {
                        ForEach(list.dropFirst(hero ? 1 : 0)) { camera in tile(camera) }
                    }
                }.padding(.horizontal, Iris.inset).padding(.top, 8)
            }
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
                    Diagnostics.mark("layout")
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
            .irisTitle(L.live)
            .navigationDestination(isPresented: $account) { AccountView() }
            .toolbar {
                Menu(L.more, systemImage: "ellipsis") {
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
                }
                .accessibilityIdentifier("wall.menu")
            }
            .refreshable { await store.perform { try await store.reload() } }
            .sheet(isPresented: $editing) {
                LayoutEditor(cameras: ordered, size: $size, order: $order).modifier(Feedback())
            }
            .fullScreenCover(item: $focus) { selected in
                let list = ordered
                if list.contains(where: { $0.id == selected.id }) {
                    CameraView(cameras: list, initialID: selected.id).modifier(Feedback())
                } else {
                    Color.clear.onAppear { focus = nil }
                }
            }
        }
    }
    func tile(_ camera: Camera) -> some View {
        WallTile(camera: camera, focus: $focus, motion: motion)
    }
}

struct Selection: Identifiable {
    let id: String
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
    @State private var visible = false
    @State private var pixels = 0

    init(camera: Camera, focus: Binding<Selection?>, motion: WallMotion) {
        self.camera = camera
        _focus = focus
        self.motion = motion
        _preview = State(initialValue: Frames.preloaded(Store.shared.session?.token, id: camera.id))
        _stream = State(initialValue: Store.shared.streams.existing(camera: camera.id, main: false))
    }

    private struct Activity: Equatable {
        let active: Bool
        let id: String
    }

    var body: some View {
        let active = visible && store.tab == 0 && phase != .background && focus == nil
        let showVideo = (visible || stream?.hasPicture == true) && store.tab == 0 && phase != .background && focus == nil
        Button {
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("open camera")
            #endif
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
            pixels = $0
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
        .task(id: Activity(active: active, id: camera.id)) {
            guard active else {
                // Keep visible wall streams alive for a few seconds when opening a single camera,
                // and stop off-screen tiles after 2 seconds.
                if phase != .background {
                    let grace: Duration = focus != nil ? .seconds(5) : .seconds(2)
                    store.streams.release(camera: camera.id, main: false, lease: lease, grace: grace)
                }
                return
            }
            let api = store.api
            let width = max(320, pixels)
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
            let grace: Duration = phase == .background ? .zero : (focus != nil ? .seconds(5) : .seconds(2))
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

struct PictureView: View {
    let camera: Camera
    let stream: VideoStream?
    let preview: UIImage?
    var showVideo = true
    var scale: CGFloat = 1
    var expanded = false
    var body: some View {
        let live = showVideo && stream?.state == .playing && stream?.stalled == false
        let hasVideo = showVideo && stream?.hasPicture == true
        let offline = camera.status.state != "online" && !live
        let capacityLimited = stream?.capacityLimited == true
        let stalled = showVideo && stream?.stalled == true && !live
        Color(white: 0.085)
            .overlay {
                if let preview {
                    Image(uiImage: preview).resizable().scaledToFit().scaleEffect(scale).clipped()
                        .accessibilityHidden(true)
                }
                if showVideo, let stream {
                    VideoSurface(stream: stream).scaleEffect(scale).clipped().opacity(hasVideo ? 1 : 0)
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
                MediaCaption(name: camera.title, live: live, expanded: expanded)
            }
            .foregroundStyle(.white)
            .accessibilityElement(children: .combine)
    }
}

struct CameraView: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    @Environment(\.verticalSizeClass) var height
    @Environment(\.scenePhase) var phase
    let cameras: [Camera]
    @State private var currentID: String
    @State private var mainLease = UUID()
    @State private var subLease = UUID()
    @State private var mainStream: VideoStream?
    @State private var subStream: VideoStream?
    @State private var preview: UIImage?
    @State private var muted = true
    @State private var zoom: CGFloat = 1
    @GestureState private var magnification: CGFloat = 1
    @State private var pipRequested = false

    init(cameras: [Camera], initialID: String) {
        self.cameras = cameras
        _currentID = State(initialValue: initialID)
        _preview = State(initialValue: Frames.preloaded(Store.shared.session?.token, id: initialID))
        _subStream = State(initialValue: Store.shared.streams.existing(camera: initialID, main: false))
        _mainStream = State(initialValue: Store.shared.streams.existing(camera: initialID, main: true))
    }

    private var camera: Camera {
        store.camera(currentID) ?? cameras.first(where: { $0.id == currentID }) ?? cameras[0]
    }

    private struct SelectionKey: Equatable {
        let id: String
        let active: Bool
    }

    var body: some View {
        let current = camera
        let pipActive = mainStream?.isPictureInPictureActive == true
        let active = phase != .background || pipActive
        let mainReady = mainStream?.hasPicture == true && mainStream?.state == .playing
        let handoff = active && !mainReady && (subStream?.hasPicture == true || subStream?.state == .playing)

        ZStack {
            Iris.black.ignoresSafeArea()
            if height != .compact {
                RadialGradient(
                    colors: [Iris.orange.opacity(0.14), .clear],
                    center: .center, startRadius: 80, endRadius: 390
                )
                .ignoresSafeArea().accessibilityHidden(true)
            }
            ZStack {
                if handoff, let subStream {
                    PictureView(
                        camera: current, stream: subStream, preview: preview,
                        scale: zoom * magnification, expanded: height != .compact)
                }
                PictureView(
                    camera: current, stream: mainStream, preview: preview,
                    scale: zoom * magnification, expanded: height != .compact
                )
                .opacity(handoff ? 0 : 1)
                .accessibilityIdentifier(mainReady ? "camera.main.ready" : "camera.main.waiting")
            }
            .task(id: SelectionKey(id: currentID, active: active)) {
                guard active else { return }
                let id = currentID
                zoom = 1
                if current.status.state != "disabled" {
                    let sub = store.streams.acquire(api: store.api, camera: id, main: false, lease: subLease)
                    subStream = sub
                    let main = store.streams.acquire(
                        api: store.api, camera: id, main: true, lease: mainLease, muted: muted)
                    main.preparePictureInPicture()
                    mainStream = main
                    if main.hasPicture {
                        store.streams.release(camera: id, main: false, lease: subLease, grace: .seconds(4))
                    }
                }
                preview = Frames.preloaded(store.session?.token, id: id)
                if preview == nil {
                    let loaded = await Frames.cached(store.api, id: id, width: 1120)
                    if !Task.isCancelled && currentID == id { preview = loaded }
                }
            }
            .onChange(of: mainStream?.hasPicture == true) { _, ready in
                if ready {
                    store.streams.release(camera: currentID, main: false, lease: subLease, grace: .seconds(4))
                }
            }
            .onChange(of: mainStream?.isPictureInPictureActive == true) { _, activePiP in
                store.pipStreamKey = activePiP ? StreamKey(camera: currentID, main: true) : nil
                if !activePiP && phase == .background {
                    store.streams.suspendAll(except: nil)
                }
            }
            .onDisappear {
                let keepPiP = mainStream?.isPictureInPictureActive == true
                if !keepPiP {
                    store.pipStreamKey = nil
                    store.streams.release(camera: currentID, main: true, lease: mainLease, grace: .zero)
                }
                store.streams.release(camera: currentID, main: false, lease: subLease, grace: .seconds(4))
                #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
                    if Diagnostics.enabled {
                        Diagnostics.closes += 1
                        Diagnostics.sample()
                    }
                #endif
            }
            .aspectRatio(16 / 9, contentMode: .fit)
            .gesture(
                MagnifyGesture().updating($magnification) { value, state, _ in state = value.magnification }
                    .onEnded { zoom = min(6, max(1, zoom * $0.magnification)) }
            )
            .simultaneousGesture(
                DragGesture(minimumDistance: 36)
                    .onEnded { value in
                        guard zoom <= 1.01, cameras.count > 1,
                            abs(value.translation.width) > abs(value.translation.height) * 1.4
                        else { return }
                        stepCamera(by: value.translation.width < 0 ? 1 : -1)
                    }
            )
            .onTapGesture(count: 2) { zoom = 1 }
            .accessibilityAdjustableAction { direction in
                zoom = min(6, max(1, zoom + (direction == .increment ? 1 : -1)))
            }
            VStack {
                HStack {
                    Button(L.close, systemImage: "xmark") { dismiss() }.accessibilityIdentifier("camera.close")
                    Spacer()
                    if height != .compact {
                        Image("Wordmark").resizable().scaledToFit().frame(width: 82)
                            .accessibilityLabel(L.brand)
                    }
                }
                Spacer()
                ScrollView(.horizontal) {
                    HStack(spacing: 12) {
                        if current.can?.audio != false {
                            Button(
                                muted ? L.listen : L.mute,
                                systemImage: muted ? "speaker.slash.fill" : "speaker.wave.2.fill"
                            ) {
                                muted.toggle()
                                if !muted {
                                    try? AVAudioSession.sharedInstance().setCategory(.playback, mode: .moviePlayback)
                                    try? AVAudioSession.sharedInstance().setActive(true)
                                }
                                mainStream?.muted = muted
                            }
                            .accessibilityLabel(muted ? L.listen : L.mute)
                        }
                        Button(L.snapshot, systemImage: "camera.fill") { Task { await saveImage() } }
                            .accessibilityLabel(L.snapshot)
                        if AVPictureInPictureController.isPictureInPictureSupported() {
                            Button(L.pip, systemImage: "pip.enter") {
                                pipRequested = true
                            }.accessibilityLabel(L.pip)
                        }
                    }.labelStyle(CameraActionLabel()).padding(4)
                }.scrollBounceBehavior(.basedOnSize).defaultScrollAnchor(.center, for: .alignment)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .padding().buttonStyle(.glass).controlSize(.large).labelStyle(.iconOnly)
        }
        .tint(.white)
        .task(id: pipRequested) {
            guard pipRequested else { return }
            defer { pipRequested = false }
            mainStream?.preparePictureInPicture()
            for _ in 0..<25 {
                if let stream = mainStream, stream.isPictureInPicturePossible, stream.hasPicture {
                    if stream.startPictureInPicture() { return }
                }
                try? await Task.sleep(for: .milliseconds(100))
                if Task.isCancelled { return }
            }
            store.notice = L.notLive
        }
        .onAppear { try? AVAudioSession.sharedInstance().setCategory(.playback, mode: .moviePlayback) }
    }

    private func stepCamera(by delta: Int) {
        guard let idx = cameras.firstIndex(where: { $0.id == currentID }) else { return }
        let nextIndex = (idx + delta + cameras.count) % cameras.count
        let nextID = cameras[nextIndex].id
        guard nextID != currentID else { return }
        let oldID = currentID
        store.streams.release(camera: oldID, main: true, lease: mainLease, grace: .zero)
        store.streams.release(camera: oldID, main: false, lease: subLease, grace: .seconds(4))
        mainLease = UUID()
        subLease = UUID()
        mainStream = nil
        subStream = store.streams.existing(camera: nextID, main: false)
        currentID = nextID
    }

    func saveImage() async {
        await store.perform {
            let data = try await store.api.image("cameras/\(camera.id)/snapshot")
            try await Photos.save(data: data)
            store.notice = L.saved
        }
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
