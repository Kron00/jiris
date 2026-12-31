import AVKit
import Photos
import SwiftUI

struct Wall: View {
    @Environment(Store.self) var store
    @Environment(\.horizontalSizeClass) var width
    @Environment(\.dynamicTypeSize) var type
    @AppStorage("wall.size") private var size = 0
    @AppStorage("wall.order") private var order = Data()
    @State private var focus: Selection?
    @State private var editing = false
    @State private var scrolling = false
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
                VStack(spacing: 10) {
                    if hero, let first = list.first { tile(first) }
                    LazyVGrid(
                        columns: Array(repeating: GridItem(.flexible(), spacing: 10), count: columns), spacing: 10
                    ) {
                        ForEach(list.dropFirst(hero ? 1 : 0)) { camera in tile(camera) }
                    }
                }.padding(.horizontal, 14).padding(.vertical, 6)
            }
            .onScrollPhaseChange { _, phase in
                scrolling = phase.isScrolling
                #if DEBUG && targetEnvironment(simulator)
                    if scrolling { Diagnostics.scroll.begin() } else { Diagnostics.scroll.end() }
                #endif
            }
            .onDisappear {
                scrolling = false
                #if DEBUG && targetEnvironment(simulator)
                    Diagnostics.scroll.end()
                #endif
            }
            #if DEBUG && targetEnvironment(simulator)
                .onAppear { Diagnostics.sample() }
            #endif
            .overlay {
                if store.cameras.isEmpty { ContentUnavailableView(L.noCameras, systemImage: "video.slash") }
            }
            .task(id: ordered.first?.id) {
                if let first = ordered.first { await Frames.rememberFirst(store.api, id: first.id) }
            }
            .navigationTitle(L.live)
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    NavigationLink {
                        AccountView()
                    } label: {
                        Label(L.account, systemImage: "person.crop.circle")
                    }
                }
                if store.admin && !store.profiles.isEmpty {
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
        WallTile(camera: camera, focus: $focus, scrolling: $scrolling)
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
    @Binding var scrolling: Bool
    @State private var playback = Playback()
    @State private var visible = false
    @State private var pixels = 0
    private struct Request: Equatable {
        let visible: Bool
        let state: String
        let server: URL
        let id: String
    }
    var body: some View {
        let active = visible && store.tab == 0 && phase == .active && focus == nil
        Button {
            playback.held = true
            focus = Selection(id: camera.id, sub: playback)
        } label: {
            PictureView(camera: camera, playback: playback, preview: playback.preview, showVideo: active)
                .aspectRatio(16 / 9, contentMode: .fit)
                .clipShape(.rect(cornerRadius: 16))
        }
        .buttonStyle(.plain).accessibilityIdentifier("camera." + camera.id)
        .onGeometryChange(for: Int.self) { [scale] proxy in
            Int(proxy.size.width * scale)
        } action: {
            pixels = $0
        }
        .onScrollVisibilityChange(threshold: 0.01) { visible = $0 }
        .task(id: Request(visible: active, state: camera.status.state, server: store.api.server, id: camera.id)) {
            playback.stopTile()
            guard active else { return }
            let api = store.api
            let width = max(320, pixels)
            if playback.preview == nil {
                playback.preview = await Frames.cached(api, id: camera.id, width: width)
                #if DEBUG && targetEnvironment(simulator)
                    if playback.preview != nil && !Task.isCancelled { Diagnostics.cachedPicture() }
                #endif
            }
            guard !Task.isCancelled, camera.status.state == "online" else { return }
            // Keep visible streams running during a swipe. For newly exposed rows,
            // show the cached still and defer decoder setup until scrolling settles.
            while scrolling {
                do { try await Task.sleep(for: .milliseconds(60)) } catch { return }
            }
            guard !Task.isCancelled else { return }
            playback.startTile(api: api, camera: camera)
            if playback.preview == nil {
                playback.preview = try? await Frames.snapshot(api, id: camera.id, width: width)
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
            .navigationTitle(L.layout)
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
                    Label(L.notLive, systemImage: "video.slash.fill").font(.callout.bold()).foregroundStyle(
                        .orange
                    )
                    .padding(5).background(.black.opacity(0.75), in: .capsule)
                }
            }
            .overlay(alignment: .bottomLeading) {
                HStack(spacing: 6) {
                    if live { Circle().fill(.mint).frame(width: 7, height: 7).accessibilityLabel(L.live) }
                    Text(camera.title).font(.subheadline.weight(.semibold)).lineLimit(2)
                }.padding(.horizontal, 10).padding(.vertical, 6).background(.black.opacity(0.62), in: .capsule)
                    .padding(8)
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
        let active, hls, talk: Bool
        let state: String
        let server: URL
    }
    @State private var playback = Playback()
    @State private var zoom: CGFloat = 1
    @GestureState private var magnification: CGFloat = 1
    @State private var controls = false
    @State private var hls = false
    @State private var talk = false
    @State private var pipRequested = false
    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()
            let active = phase == .active || playback.pip?.isPictureInPictureActive == true
            let handoff = active && playback.state != .live && sub.state == .live
            ZStack {
                if handoff {
                    PictureView(camera: camera, playback: sub, preview: sub.preview, scale: zoom * magnification)
                }
                PictureView(camera: camera, playback: playback, preview: sub.preview, scale: zoom * magnification)
                    .opacity(handoff ? 0 : 1)
                    .accessibilityIdentifier(playback.state == .live ? "camera.main.ready" : "camera.main.waiting")
            }
            .task(
                id: Request(
                    active: active, hls: hls, talk: talk, state: camera.status.state, server: store.api.server)
            ) {
                if !active || camera.status.state != "online" {
                    releaseSub()
                    playback.stop()
                    return
                }
                await playback.live(api: store.api, camera: camera, main: true, preferHLS: hls, talk: talk)
            }
            .onChange(of: playback.state) { _, state in
                if state == .live { releaseSub() }
            }
            .onDisappear {
                releaseSub()
                playback.stop()
                #if DEBUG && targetEnvironment(simulator)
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
                }
                Spacer()
                ScrollView(.horizontal) {
                    HStack(spacing: 16) {
                        if camera.can?.audio != false {
                            Button(
                                playback.muted ? L.listen : L.mute,
                                systemImage: playback.muted ? "speaker.slash.fill" : "speaker.wave.2.fill"
                            ) { playback.muted.toggle() }
                        }
                        if store.controls && camera.can?.ptz == true {
                            Button(L.move, systemImage: "move.3d") { controls = true }
                        }
                        if store.controls && camera.can?.talk == true && playback.peer != nil {
                            Button(
                                playback.talking ? L.stopTalk : L.talk,
                                systemImage: playback.talking ? "mic.fill" : "mic"
                            ) {
                                Task {
                                    if talk {
                                        talk = false
                                    } else if await AVAudioApplication.requestRecordPermission() {
                                        talk = true
                                    } else {
                                        store.notice = L.microphone
                                    }
                                }
                            }.tint(playback.talking ? .red : .white)
                        }
                        Button(L.snapshot, systemImage: "camera.fill") { Task { await saveImage() } }
                        if AVPictureInPictureController.isPictureInPictureSupported() {
                            Button(L.pip, systemImage: "pip.enter") {
                                hls = true
                                pipRequested = true
                            }
                        }
                    }.padding(4)
                }.scrollBounceBehavior(.basedOnSize).fixedSize(horizontal: height != .compact, vertical: true)
            }
            .padding().buttonStyle(.glass).controlSize(.large).labelStyle(.iconOnly)
        }
        .preferredColorScheme(.dark).tint(.white)
        .sheet(isPresented: $controls) {
            Movement(camera: camera).presentationDetents([.medium, .large]).modifier(Feedback())
        }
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
struct Movement: View {
    @Environment(Store.self) var store
    let camera: Camera
    var body: some View {
        ScrollView {
            VStack(spacing: 10) {
                move(L.up, "chevron.up", PTZ(tilt: 0.6))
                HStack {
                    move(L.left, "chevron.left", PTZ(pan: -0.6))
                    move(L.home, "house", PTZ(action: "home"))
                    move(L.right, "chevron.right", PTZ(pan: 0.6))
                }
                move(L.down, "chevron.down", PTZ(tilt: -0.6))
                HStack {
                    move(L.zoomOut, "minus.magnifyingglass", PTZ(zoom: -0.5))
                    move(L.zoomIn, "plus.magnifyingglass", PTZ(zoom: 0.5))
                }
                ForEach(camera.can?.presets ?? []) { preset in
                    move(preset.name, "scope", PTZ(action: "preset", presetId: preset.id)).labelStyle(
                        .titleAndIcon)
                }
            }.padding().labelStyle(.iconOnly).buttonStyle(.bordered).controlSize(.large)
        }
    }
    func move(_ title: String, _ icon: String, _ command: PTZ) -> some View {
        Button(title, systemImage: icon) {
            Task {
                await store.perform {
                    _ = try await store.api.send(Route<Empty>("cameras/\(camera.id)/ptz", "POST", command))
                }
            }
        }
    }
}
