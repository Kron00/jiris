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

struct Wall: View {
    @Environment(Store.self) var store
    @Environment(\.horizontalSizeClass) var width
    @Environment(\.dynamicTypeSize) var type
    @AppStorage("wall.size") private var size = 0
    @AppStorage("wall.order") private var order = Data()
    @State private var focus: Selection?
    @State private var editing = false
    @State private var motion = WallMotion()
    var ordered: [Camera] {
        let ids = (try? JSONDecoder().decode([String].self, from: order)) ?? []
        return ids.compactMap(store.camera) + store.cameras.filter { !ids.contains($0.id) }
    }
    var body: some View {
        NavigationStack {
            ScrollView {
                let list = ordered
                let hero = size == 0 && width != .regular
                let columns = type.isAccessibilitySize ? 1 : size == 1 ? 1 : width == .regular ? 3 : 2
                VStack(spacing: 4) {
                    if hero, let first = list.first { tile(first) }
                    LazyVGrid(
                        columns: Array(repeating: GridItem(.flexible(), spacing: 4), count: columns), spacing: 4
                    ) {
                        ForEach(list.dropFirst(hero ? 1 : 0)) { camera in tile(camera) }
                    }
                }.padding(.top, 10)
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
                .onAppear { Diagnostics.sample() }
            #endif
            .overlay {
                if store.cameras.isEmpty { EmptyScene(title: L.noCameras, symbol: "video.slash") }
            }
            .task(id: ordered.first?.id) {
                if let first = ordered.first { await Frames.rememberFirst(store.api, id: first.id) }
            }
            .background(Iris.canvas)
            .irisTitle(L.live)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    NavigationLink {
                        AccountView()
                    } label: {
                        Label(L.account, systemImage: "person.crop.circle")
                    }
                }
                if store.controls && !store.profiles.isEmpty {
                    ToolbarItem {
                        Menu(
                            store.profiles.first(where: { $0.active == true })?.name ?? L.profiles,
                            systemImage: "house"
                        ) {
                            ForEach(store.profiles) { profile in
                                Button(profile.name) { Task { await store.activate(profile) } }
                            }
                        }.labelStyle(.titleAndIcon)
                    }
                }
                ToolbarItem { Button(L.layout, systemImage: "square.grid.2x2") { editing = true } }
            }
            .refreshable { await store.perform { try await store.reload() } }
            .sheet(isPresented: $editing) {
                LayoutEditor(cameras: ordered, size: $size, order: $order).modifier(Feedback())
            }
            .fullScreenCover(item: $focus) { camera in
                if let current = store.camera(camera.id) {
                    CameraView(camera: current, sub: camera.sub).modifier(Feedback())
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
    let sub: Playback
}
struct WallTile: View {
    @Environment(Store.self) var store
    @Environment(\.scenePhase) var phase
    @Environment(\.displayScale) var scale
    let camera: Camera
    @Binding var focus: Selection?
    let motion: WallMotion
    @State private var playback = Playback()
    @State private var visible = false
    @State private var pixels = 0
    private struct Request: Equatable {
        let visible: Bool
        let state: String
        let api: API
        let id: String
    }
    var body: some View {
        let active = visible && store.tab == 0 && phase == .active && focus == nil
        Button {
            playback.held = true
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("open camera")
            #endif

            focus = Selection(id: camera.id, sub: playback)
        } label: {
            PictureView(camera: camera, playback: playback, preview: playback.preview, showVideo: active)
                .aspectRatio(16 / 9, contentMode: .fit)
                .clipped()
        }
        .buttonStyle(.plain).accessibilityIdentifier("camera." + camera.id)
        .onGeometryChange(for: Int.self) { [scale] proxy in
            Int(proxy.size.width * scale)
        } action: {
            pixels = $0
        }
        .onScrollVisibilityChange(threshold: 0.01) { visible = $0 }
        .task(id: Request(visible: active, state: camera.status.state, api: store.api, id: camera.id)) {
            playback.stopTile()
            guard active else { return }
            let api = store.api
            let width = max(320, pixels)
            if playback.preview == nil {
                playback.preview = await Frames.cached(api, id: camera.id, width: width)
                #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
                    if playback.preview != nil && !Task.isCancelled { Diagnostics.cachedPicture() }
                #endif
            }
            guard !Task.isCancelled, camera.status.state == "online" else { return }
            // Keep visible streams running during a swipe. For newly exposed rows,
            // show the cached still and defer decoder setup until scrolling settles.
            await motion.waitForIdle()
            guard !Task.isCancelled else { return }
            playback.startTile(api: api, camera: camera)
            if playback.preview == nil {
                playback.preview = try? await Frames.snapshot(api, id: camera.id, width: width)
                #if JIRIS_METRICS && targetEnvironment(simulator)
                    if playback.preview != nil { Diagnostics.mark("still fetched") }
                #endif

            }
            while !Task.isCancelled {
                do {
                    try await Task.sleep(for: .seconds(60))
                    if let image = try await Frames.snapshot(api, id: camera.id, width: width) {
                        playback.preview = image
                    }
                } catch { if Task.isCancelled { return } }
            }
        }
        .onDisappear { playback.stopTile() }
    }
}
struct LayoutEditor: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    @State var cameras: [Camera]
    @Binding var size: Int
    @Binding var order: Data
    var body: some View {
        NavigationStack {
            List {
                Picker(L.size, selection: $size) {
                    Text(L.featured).tag(0)
                    Text(L.large).tag(1)
                    Text(L.grid).tag(2)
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
    let playback: Playback
    let preview: UIImage?
    var showVideo = true
    var scale: CGFloat = 1
    var expanded = false
    var body: some View {
        let live = showVideo && playback.state == .live && camera.status.state == "online"
        Color(white: 0.085)
            .overlay {
                if let preview {
                    Image(uiImage: preview).resizable().scaledToFit().opacity(0.55).accessibilityHidden(true)
                }
                if showVideo && (live || playback.hasItem) {
                    PlayerSurface(playback: playback).scaleEffect(scale).clipped().opacity(live ? 1 : 0)
                        .accessibilityHidden(true)
                }
            }
            .overlay {
                if !live {
                    let offline = camera.status.state != "online"
                    let warning = playback.capacityLimited ? L.tooManyViewers : offline ? L.offline : L.notLive
                    Label(warning, systemImage: offline ? "wifi.slash" : "video.slash.fill")
                        .font(.caption.bold()).multilineTextAlignment(.center)
                        .foregroundStyle(Iris.videoWarning)
                        .padding(.horizontal, 10).padding(.vertical, 6)
                        .background(.black.opacity(0.8), in: .capsule)
                        .padding(.bottom, 16)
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
    let camera: Camera
    let sub: Playback
    @Environment(\.scenePhase) var phase
    private struct Request: Equatable {
        let active, hls: Bool
        let state: String
        let api: API
    }
    @State private var playback = Playback()
    @State private var zoom: CGFloat = 1
    @GestureState private var magnification: CGFloat = 1
    @State private var hls = false
    @State private var pipRequested = false
    var body: some View {
        ZStack {
            Iris.black.ignoresSafeArea()
            if height != .compact {
                RadialGradient(
                    colors: [Iris.orange.opacity(0.14), .clear],
                    center: .center, startRadius: 80, endRadius: 390
                )
                .ignoresSafeArea().accessibilityHidden(true)
            }
            let active = phase == .active || playback.pip?.isPictureInPictureActive == true
            let handoff = active && playback.state != .live && sub.state == .live
            ZStack {
                if handoff {
                    PictureView(
                        camera: camera, playback: sub, preview: sub.preview, scale: zoom * magnification,
                        expanded: height != .compact)
                }
                PictureView(
                    camera: camera, playback: playback, preview: sub.preview, scale: zoom * magnification,
                    expanded: height != .compact
                )
                .opacity(handoff ? 0 : 1)
                .accessibilityIdentifier(playback.state == .live ? "camera.main.ready" : "camera.main.waiting")
            }
            .task(
                id: Request(
                    active: active, hls: hls, state: camera.status.state, api: store.api)
            ) {
                if !active || camera.status.state != "online" {
                    releaseSub()
                    playback.stop()
                    return
                }
                await playback.live(api: store.api, camera: camera, main: true, preferHLS: hls)
            }
            .onChange(of: playback.state) { _, state in
                if state == .live { releaseSub() }
            }
            .onDisappear {
                releaseSub()
                playback.stop()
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
                        if camera.can?.audio != false {
                            Button(
                                playback.muted ? L.listen : L.mute,
                                systemImage: playback.muted ? "speaker.slash.fill" : "speaker.wave.2.fill"
                            ) { playback.muted.toggle() }
                            .accessibilityLabel(playback.muted ? L.listen : L.mute)
                        }
                        Button(L.snapshot, systemImage: "camera.fill") { Task { await saveImage() } }
                            .accessibilityLabel(L.snapshot)
                        if AVPictureInPictureController.isPictureInPictureSupported() {
                            Button(L.pip, systemImage: "pip.enter") {
                                hls = true
                                pipRequested = true
                            }.accessibilityLabel(L.pip)
                        }
                    }.labelStyle(CameraActionLabel()).padding(4)
                }.scrollBounceBehavior(.basedOnSize).defaultScrollAnchor(.center, for: .alignment)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .padding().buttonStyle(.glass).controlSize(.large).labelStyle(.iconOnly)
        }
        .preferredColorScheme(.dark).tint(.white)
        .task(id: pipRequested) {
            guard pipRequested else { return }
            defer { pipRequested = false }
            for _ in 0..<50 {
                if playback.pip?.isPictureInPicturePossible == true, playback.state == .live {
                    playback.pip?.startPictureInPicture()
                    return
                }
                try? await Task.sleep(for: .milliseconds(200))
                if Task.isCancelled { return }
            }
            store.notice = L.notLive
        }
        .onAppear { try? AVAudioSession.sharedInstance().setCategory(.playback, mode: .moviePlayback) }
    }
    func releaseSub() {
        guard sub.held else { return }
        sub.held = false
        sub.stopTile()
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
