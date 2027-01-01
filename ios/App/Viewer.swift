import AVKit
import SwiftUI

// The system may synchronously negotiate with the current audio route.
// Serialize category and activation changes away from the UI thread.
actor PlaybackAudio {
    static let shared = PlaybackAudio()

    func configure(active: Bool) {
        guard !Task.isCancelled else { return }
        let session = AVAudioSession.sharedInstance()
        if session.category != .playback || session.mode != .moviePlayback {
            try? session.setCategory(.playback, mode: .moviePlayback)
        }
        if active { try? session.setActive(true) }
    }
}

struct CameraView: View {
    @Environment(Store.self) var store
    @Environment(\.verticalSizeClass) private var vertical
    @Environment(\.dismiss) var dismiss
    @Environment(\.scenePhase) var phase
    let cameras: [Camera]
    @State private var currentID: String
    @State private var mainLease = UUID()
    @State private var subLease = UUID()
    @State private var mainStream: VideoStream?
    @State private var subStream: VideoStream?
    @State private var preview: UIImage?
    @State private var muted = true
    @State private var pipRequested = false

    @Environment(\.dynamicTypeSize) private var type
    @State private var event: EventSelection?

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
        let mainReady = mainStream?.hasPicture == true
        let handoff = active && !mainReady && (subStream?.hasPicture == true || subStream?.state == .playing)

        PlayerFrame(
            id: currentID, title: current.title, camera: current, preview: preview,
            main: mainStream, bridge: handoff ? subStream : nil, step: stepCamera, prefix: "camera", offline: offline
        ) {
            liveStatus
        } transport: { full, expand in
            actions(full, expand)
        } details: {
            details
        }
        .fullScreenCover(
            item: $event,
            onDismiss: {
                if store.recordingsCamera != nil {
                    dismiss()
                    store.tab = 2
                }
            }
        ) { selection in
            EventView(selection: selection).modifier(Feedback())
        }
        .task(id: SelectionKey(id: currentID, active: active)) {
            guard active else { return }
            let id = currentID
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
                var loaded = await Frames.cached(store.api, id: id, width: 1120)
                if loaded == nil && current.status.state != "online" {
                    loaded = try? await Frames.snapshot(store.api, id: id, width: 1120)
                }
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
        .task(id: muted) {
            await PlaybackAudio.shared.configure(active: !muted)
            if !Task.isCancelled { mainStream?.muted = muted }
        }
    }

    private var live: Bool {
        let stream = mainStream?.hasPicture == true ? mainStream : subStream ?? mainStream
        return stream?.state == .playing && stream?.stalled == false
    }

    private var offline: Bool {
        !live && (camera.status.state != "online" || mainStream?.state == .offline)
    }

    @ViewBuilder private var liveStatus: some View {
        let state =
            if mainStream?.capacityLimited == true { L.tooManyViewers } else if live { L.live } else if offline {
                L.offline
            } else if mainStream?.stalled == true { L.notLive } else { L.connecting }
        Circle().fill(live ? Iris.live : Iris.orange).frame(width: 7, height: 7)
            .accessibilityLabel(state).accessibilityHidden(vertical != .compact || !live)
        if vertical != .compact || !live {
            Text(state).font(.subheadline).lineLimit(2).fixedSize(horizontal: false, vertical: true)
        }
    }

    private func actions(_ full: Bool, _ expand: PlayerButton) -> some View {
        HStack(spacing: 0) {
            PlayerButton(muted ? L.listen : L.mute, muted ? "speaker.slash" : "speaker.wave.2.fill", "camera.sound") {
                muted.toggle()
                if muted { mainStream?.muted = true }
            }.disabled(offline || camera.can?.audio == false)
            PlayerButton(L.snapshot, "camera", "camera.snapshot") { Task { await saveImage() } }.disabled(offline)
            if !full {
                PlayerButton(L.pip, "pip.enter", "camera.pip") { pipRequested = true }
                    .disabled(offline || !AVPictureInPictureController.isPictureInPictureSupported())
                PlayerButton(L.review, Iris.timelineIcon, "camera.recordings") {
                    store.recordingsCamera = currentID
                    dismiss()
                    store.tab = 2
                }
            }
            expand
        }
        .padding(.horizontal, 6).padding(.vertical, 5)
    }

    private var details: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                if cameras.count > 1 {
                    Text(L.otherCameras).font(.headline).accessibilityAddTraits(.isHeader)
                        .padding(.horizontal, Iris.inset).padding(.top, 14).padding(.bottom, 12)
                    ScrollView(.horizontal) {
                        LazyHStack(alignment: .top, spacing: 12) {
                            ForEach(cameras.filter { $0.id != currentID }) { other in
                                Button {
                                    select(other.id)
                                } label: {
                                    VStack(alignment: .leading, spacing: 7) {
                                        Thumbnail(path: "cameras/\(other.id)/snapshot")
                                            .clipShape(.rect(cornerRadius: Iris.radius))
                                        Text(other.title).font(.subheadline).lineLimit(2)
                                    }.frame(width: type.isAccessibilitySize ? 196 : 136)
                                }.accessibilityIdentifier("camera.switch." + other.id)
                            }
                        }.padding(.horizontal, Iris.inset)
                    }.scrollIndicators(.hidden).padding(.bottom, 14)
                }
                RecentEvents(camera: currentID, event: $event) {
                    store.eventsCamera = currentID
                    dismiss()
                    store.tab = 1
                }.id(currentID).padding(.horizontal, Iris.inset)
            }
        }.buttonStyle(.plain)
    }

    private func stepCamera(by delta: Int) {
        guard let idx = cameras.firstIndex(where: { $0.id == currentID }) else { return }
        let nextIndex = (idx + delta + cameras.count) % cameras.count
        let nextID = cameras[nextIndex].id
        select(nextID)
    }

    private func select(_ nextID: String) {
        guard nextID != currentID else { return }
        let oldID = currentID
        store.streams.release(camera: oldID, main: true, lease: mainLease, grace: .zero)
        store.streams.release(camera: oldID, main: false, lease: subLease, grace: .seconds(4))
        mainLease = UUID()
        subLease = UUID()
        mainStream = nil
        pipRequested = false
        if store.camera(nextID)?.can?.audio == false { muted = true }
        subStream = store.streams.existing(camera: nextID, main: false)
        preview = Frames.preloaded(store.session?.token, id: nextID)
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

private struct RecentEvents: View {
    @Environment(Store.self) var store
    @Environment(\.dynamicTypeSize) var type
    let camera: String
    @Binding var event: EventSelection?
    let all: () -> Void
    @State private var rows: [Event]?
    @State private var failed = false

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack {
                Text(L.cameraEvents).font(.headline).accessibilityAddTraits(.isHeader)
                Spacer()
                Button(L.allEvents, action: all).font(.subheadline).foregroundStyle(.secondary)
                    .frame(minHeight: 44)
            }
            if let rows {
                if rows.isEmpty { Text(L.noEvents).foregroundStyle(.secondary).padding(.vertical) }
                ForEach(rows) { item in
                    EventLink(item: item, widthHint: 132) { picture in
                        event = EventSelection(
                            event: item, rows: rows,
                            preview: picture.map { UIImage(cgImage: $0.image) },
                            boxBounds: picture?.boxBounds)
                    } content: { photo in
                        let layout =
                            type.isAccessibilitySize
                            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 8))
                            : AnyLayout(HStackLayout(spacing: 10))
                        layout {
                            photo.frame(width: 132).clipShape(.rect(cornerRadius: Iris.radius))
                            Text(L.label(item.label)).font(.body)
                            if !type.isAccessibilitySize { Spacer(minLength: 0) }
                            Text(
                                item.startedAt,
                                format: Calendar.current.isDateInToday(item.startedAt)
                                    ? .dateTime.hour().minute() : .dateTime.month().day().hour().minute()
                            )
                            .font(.subheadline.monospacedDigit()).foregroundStyle(.secondary)
                        }.padding(.vertical, 8).contentShape(.rect)
                    }
                }
            } else if failed {
                Text(L.offline).foregroundStyle(.secondary)
            } else {
                Iris.eventPlaceholder.aspectRatio(16 / 9, contentMode: .fit).frame(width: 132)
                    .clipShape(.rect(cornerRadius: Iris.radius))
                    .padding(.vertical, 8).accessibilityHidden(true)
            }
        }
        .task(id: store.eventsRevision) {
            do {
                let page = try await store.api.send(
                    Route<EventPage>("events", query: EventFilter(camera: camera).query))
                try Task.checkCancellation()
                rows = Array(page.events.filter { $0.cameraId == camera }.prefix(5))
            } catch { if !Task.isCancelled { failed = true } }
        }
    }
}

@MainActor private final class ViewerRotation {
    weak var scene: UIWindowScene?
    private var original: UIInterfaceOrientationMask?

    func attach(_ scene: UIWindowScene) {
        self.scene = scene
        if original == nil {
            let orientation = scene.effectiveGeometry.interfaceOrientation
            if orientation != .unknown { original = .init(rawValue: 1 << orientation.rawValue) }
        }
    }

    func request(_ mask: UIInterfaceOrientationMask) {
        scene?.requestGeometryUpdate(.iOS(interfaceOrientations: mask))
    }

    func restore() {
        if let original { request(original) }
    }
}

// Keep the UIKit view at one structural position across rotation. Only the
// surrounding controls change between inline and full-screen presentation.
struct PlayerFrame<Status: View, Transport: View, Details: View>: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.accessibilityVoiceOverEnabled) private var voiceOver
    @State private var rotation = ViewerRotation()
    @State private var fullscreen = false
    @State private var hidden = false
    @State private var lastTouch = ContinuousClock.now
    let id: String
    let title: String
    let camera: Camera?
    let preview: UIImage?
    let main: VideoStream?
    var bridge: VideoStream?
    let step: (Int) -> Void
    let prefix: String
    var offline = false
    var focus: CGRect?
    var scrubCover = false
    @ViewBuilder let status: () -> Status
    @ViewBuilder let transport: (Bool, PlayerButton) -> Transport
    @ViewBuilder let details: () -> Details

    private func reveal() {
        withAnimation(reduceMotion ? nil : .easeOut(duration: 0.2)) { hidden = false }
        lastTouch = .now
    }

    var body: some View {
        GeometryReader { proxy in
            let full = proxy.size.width > proxy.size.height
            VStack(spacing: 0) {
                if !full { header(false) }
                ViewerPicture(
                    id: id, title: title, camera: camera, full: full, focus: focus, preview: preview, main: main,
                    bridge: bridge, ready: main?.hasPicture == true && !scrubCover,
                    tap: { if full { reveal() } }, step: step, close: { dismiss() },
                    rotation: rotation, reduceMotion: reduceMotion
                )
                .overlay {
                    if offline {
                        Color.black.opacity(0.55).overlay {
                            Label(L.cameraOffline, systemImage: "video.slash")
                                .font(.headline).foregroundStyle(.white)
                        }.allowsHitTesting(false)
                    } else if preview == nil && main?.hasPicture != true && bridge?.hasPicture != true {
                        Group {
                            if main?.state == .offline || (prefix == "camera" && camera?.status.state != "online") {
                                Image(systemName: "video.slash").font(.largeTitle).foregroundStyle(.secondary)
                            } else if prefix == "event" {
                                Iris.eventPlaceholder
                            } else if main != nil {
                                ProgressView()
                            } else {
                                Image(systemName: "photo").font(.largeTitle).foregroundStyle(.secondary)
                            }
                        }.allowsHitTesting(false).accessibilityHidden(true)
                    }
                }
                // Lay out the scroll view against all display pixels. Keep the
                // controls in the safe area even on asymmetric cutout devices.
                .frame(
                    width: full
                        ? proxy.size.width + proxy.safeAreaInsets.leading + proxy.safeAreaInsets.trailing
                        : proxy.size.width,
                    height: full
                        ? proxy.size.height + proxy.safeAreaInsets.top + proxy.safeAreaInsets.bottom
                        : proxy.size.width * 9 / 16
                )
                .offset(
                    x: full ? (proxy.safeAreaInsets.trailing - proxy.safeAreaInsets.leading) / 2 : 0,
                    y: full ? (proxy.safeAreaInsets.bottom - proxy.safeAreaInsets.top) / 2 : 0
                )
                .frame(width: proxy.size.width, height: full ? proxy.size.height : proxy.size.width * 9 / 16)
                if !full {
                    transport(false, expand(false))
                    details()
                }
            }
            .frame(maxHeight: .infinity, alignment: .top)
            .overlay {
                if full && (!hidden || voiceOver) {
                    HStack(spacing: 8) {
                        header(true)
                        transport(true, expand(true))
                            .frame(width: prefix == "camera" ? 168 : min(390, proxy.size.width * 0.55))
                    }
                    .padding(.horizontal, Iris.inset)
                    .padding(.top, 6)
                    .shadow(color: .black.opacity(0.7), radius: 5, y: 1)
                    .shadow(color: .black.opacity(0.38), radius: 1.5, y: 1)
                    .frame(maxHeight: .infinity, alignment: .top)
                    .background(alignment: .top) {
                        LinearGradient(stops: Self.shading, startPoint: .top, endPoint: .bottom)
                            .frame(height: 90)
                            .ignoresSafeArea(edges: [.horizontal, .top]).allowsHitTesting(false)
                    }
                    .transition(.opacity)
                    .simultaneousGesture(TapGesture().onEnded { reveal() })
                }
            }
            .onChange(of: full, initial: true) {
                fullscreen = full
                reveal()
            }
        }
        .background(Color.black.ignoresSafeArea())
        .tint(.white)
        .statusBarHidden(fullscreen)
        .persistentSystemOverlays(fullscreen ? .hidden : .automatic)
        .onChange(of: voiceOver) { reveal() }
        .onChange(of: id) {
            reveal()
        }
        .task(id: lastTouch) {
            guard fullscreen, !voiceOver else { return }
            do { try await Task.sleep(for: .seconds(3)) } catch { return }
            withAnimation(reduceMotion ? nil : .easeOut(duration: 0.2)) { hidden = true }
        }
        .onDisappear { rotation.restore() }
        // The system zoom transition also accepts rightward drags for dismissal.
        // Let the picture own both axes and dismiss explicitly on a downward swipe.
        .interactiveDismissDisabled(true)
        .accessibilityAction(.escape) { dismiss() }
    }

    private static var shading: [Gradient.Stop] {
        (0...48).map { i in
            let t = Double(i) / 48
            let edge = 1 - t
            let eased = edge * edge * (3 - 2 * edge)
            return Gradient.Stop(color: .black.opacity(eased * 0.15), location: t)
        }
    }

    private func header(_ full: Bool) -> some View {
        HStack(spacing: 8) {
            PlayerButton(L.close, "xmark", prefix == "camera" ? "camera.close" : "event.done") { dismiss() }
                .frame(width: 44)
            Text(title).font(.headline).lineLimit(1).accessibilityAddTraits(.isHeader)
            if !full { Spacer(minLength: 0) }
            status()
        }
        .padding(.leading, 6).padding(.trailing, Iris.inset)
        .padding(.vertical, 5)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func expand(_ full: Bool) -> PlayerButton {
        PlayerButton(
            full ? L.exitFullScreen : L.fullScreen,
            full ? "arrow.down.right.and.arrow.up.left" : "arrow.up.left.and.arrow.down.right",
            prefix + ".fullscreen"
        ) {
            rotation.request(full ? .portrait : .landscape)
        }
    }
}

struct PlayerButton: View {
    let title: String
    let icon: String
    let id: String
    let action: () -> Void

    init(_ title: String, _ icon: String, _ id: String, action: @escaping () -> Void) {
        self.title = title
        self.icon = icon
        self.id = id
        self.action = action
    }

    var body: some View {
        Button(action: action) { PlayerIcon(icon: icon) }
            .accessibilityLabel(title).accessibilityIdentifier(id)
    }
}

struct PlayerIcon: View {
    let icon: String
    var body: some View {
        Image(systemName: icon).font(.title3.weight(.medium)).dynamicTypeSize(...DynamicTypeSize.xxxLarge)
            .frame(width: 44, height: 44)
            .frame(maxWidth: .infinity, minHeight: 44).contentShape(.rect)
    }
}

private struct ViewerPicture: UIViewRepresentable {
    let id: String
    let title: String
    let camera: Camera?
    let full: Bool
    let focus: CGRect?
    let preview: UIImage?
    let main: VideoStream?
    let bridge: VideoStream?
    let ready: Bool
    let tap: () -> Void
    let step: (Int) -> Void
    let close: () -> Void
    let rotation: ViewerRotation
    let reduceMotion: Bool

    func makeUIView(context: Context) -> PictureScroll { PictureScroll() }

    func updateUIView(_ view: PictureScroll, context: Context) {
        view.configure(self)
    }

    static func dismantleUIView(_ view: PictureScroll, coordinator: ()) {
        view.main.detach()
        view.bridge.detach()
    }
}

enum ViewerZoom {
    static func fill(viewport: CGSize, fit: CGSize) -> CGFloat {
        guard fit.width > 0, fit.height > 0 else { return 1 }
        let ratio = max(viewport.width / fit.width, viewport.height / fit.height)
        return ratio > 1.5 ? 1 : max(1, ratio)
    }

    static func limit(pixels: CGSize, fit: CGSize, scale: CGFloat) -> CGFloat {
        guard fit.width > 0, fit.height > 0, scale > 0 else { return 1 }
        return max(1, min(pixels.width / fit.width, pixels.height / fit.height) / scale)
    }
}

private final class PictureScroll: UIScrollView, UIScrollViewDelegate, UIGestureRecognizerDelegate {
    let main = VideoSurface.Surface()
    let bridge = VideoSurface.Surface()
    private let canvas = UIImageView()
    private var picture: ViewerPicture?
    private var fit = CGSize.zero
    private var pixels = CGSize.zero
    private var viewport = CGSize.zero
    private var full = false
    private var fillScale: CGFloat { full ? ViewerZoom.fill(viewport: viewport, fit: fit) : 1 }
    private var resetFraming = true
    private var showingWhole = false
    private var atBase: Bool { zoomScale <= fillScale + 0.01 }

    init() {
        super.init(frame: .zero)
        delegate = self
        contentInsetAdjustmentBehavior = .never
        showsVerticalScrollIndicator = false
        showsHorizontalScrollIndicator = false
        bouncesZoom = true
        canvas.contentMode = .scaleAspectFit
        addSubview(canvas)
        canvas.addSubview(bridge)
        canvas.addSubview(main)
        let single = UITapGestureRecognizer(target: self, action: #selector(tapped))
        let double = UITapGestureRecognizer(target: self, action: #selector(doubleTapped))
        double.numberOfTapsRequired = 2
        single.require(toFail: double)
        addGestureRecognizer(single)
        addGestureRecognizer(double)
        for direction: UISwipeGestureRecognizer.Direction in [.left, .right, .down] {
            let swipe = UISwipeGestureRecognizer(target: self, action: #selector(swiped))
            swipe.delegate = self
            swipe.direction = direction
            addGestureRecognizer(swipe)
        }
        isAccessibilityElement = true
        accessibilityTraits = [.image, .adjustable]
    }

    required init?(coder: NSCoder) { fatalError() }

    override func didMoveToWindow() {
        super.didMoveToWindow()
        if let scene = window?.windowScene { picture?.rotation.attach(scene) }
    }

    func configure(_ value: ViewerPicture) {
        let reset =
            picture?.id != value.id || picture?.full != value.full
            || (value.full && picture?.focus == nil && value.focus != nil && !isDragging && atBase)
        picture = value
        if let scene = window?.windowScene { value.rotation.attach(scene) }
        let status = value.camera?.status
        let size = CGSize(width: status?.width ?? 3840, height: status?.height ?? 2160)
        if reset || pixels != size {
            pixels = size.width > 0 && size.height > 0 ? size : CGSize(width: 3840, height: 2160)
            viewport = .zero
            if reset {
                resetFraming = true
                showingWhole = false
            }
            setNeedsLayout()
        }
        canvas.image = value.preview
        if let stream = value.bridge { bridge.attach(stream.layer) } else { bridge.detach() }
        if let stream = value.main { main.attach(stream.layer) } else { main.detach() }
        main.isHidden = !value.ready
        accessibilityLabel = value.title
        accessibilityIdentifier = value.ready ? "camera.main.ready" : "camera.main.waiting"
    }

    override func layoutSubviews() {
        super.layoutSubviews()
        guard bounds.size != viewport, bounds.width > 0, bounds.height > 0, pixels.width > 0 else { return }
        let wasFilled = atBase && !showingWhole
        viewport = bounds.size
        let previous = zoomScale
        let reset = resetFraming
        resetFraming = false
        full = picture?.full == true
        let center = convert(CGPoint(x: bounds.midX, y: bounds.midY), to: canvas)
        let anchor = CGPoint(
            x: fit.width > 0 ? center.x / fit.width : 0.5,
            y: fit.height > 0 ? center.y / fit.height : 0.5)
        zoomScale = 1
        fit = AVMakeRect(aspectRatio: pixels, insideRect: CGRect(origin: .zero, size: viewport)).size
        canvas.frame = CGRect(origin: .zero, size: fit)
        main.frame = canvas.bounds
        bridge.frame = canvas.bounds
        contentSize = fit
        maximumZoomScale = ViewerZoom.limit(pixels: pixels, fit: fit, scale: traitCollection.displayScale)
        if full { maximumZoomScale = max(maximumZoomScale, fillScale * 2.5) }
        zoomScale = reset || wasFilled ? fillScale : min(previous, maximumZoomScale)
        centerPicture()
        let focus = picture?.focus
        let x = contentSize.width * (reset ? focus?.midX ?? 0.5 : anchor.x) - bounds.width / 2
        let y = contentSize.height * (reset ? focus?.midY ?? 0.5 : anchor.y) - bounds.height / 2
        contentOffset = CGPoint(
            x: max(0, min(contentSize.width - bounds.width, x)),
            y: max(0, min(contentSize.height - bounds.height, y)))
    }

    func viewForZooming(in scrollView: UIScrollView) -> UIView? { canvas }
    func scrollViewDidZoom(_ scrollView: UIScrollView) { centerPicture() }

    func scrollViewDidEndZooming(_ scrollView: UIScrollView, with view: UIView?, atScale scale: CGFloat) {
        guard full, fillScale > 1 else { return }
        showingWhole = scale < (1 + fillScale) / 2
        let target: CGFloat = showingWhole ? 1 : fillScale
        if scale < fillScale && abs(scale - target) > 0.001 {
            setZoomScale(target, animated: picture?.reduceMotion == false)
        }
    }

    private func centerPicture() {
        canvas.center = CGPoint(
            x: max(contentSize.width, bounds.width) / 2,
            y: max(contentSize.height, bounds.height) / 2)
        accessibilityValue = Double(zoomScale).formatted(.percent.precision(.fractionLength(0)))
    }

    override func gestureRecognizerShouldBegin(_ gestureRecognizer: UIGestureRecognizer) -> Bool {
        if let swipe = gestureRecognizer as? UISwipeGestureRecognizer {
            return atBase && !isZooming && (swipe.direction != .down || contentOffset.y <= 0.5)
        }
        if gestureRecognizer === panGestureRecognizer && atBase {
            let velocity = panGestureRecognizer.velocity(in: self)
            if zoomScale <= 1 || abs(velocity.x) > abs(velocity.y) { return false }
            if velocity.y > 0 && contentOffset.y <= 0.5 { return false }
        }
        return super.gestureRecognizerShouldBegin(gestureRecognizer)
    }

    func gestureRecognizer(
        _ gestureRecognizer: UIGestureRecognizer,
        shouldBeRequiredToFailBy otherGestureRecognizer: UIGestureRecognizer
    ) -> Bool {
        gestureRecognizer is UISwipeGestureRecognizer && otherGestureRecognizer is UIPanGestureRecognizer
            && otherGestureRecognizer.view !== self && atBase
    }

    @objc private func tapped() { picture?.tap() }

    @objc private func swiped(_ swipe: UISwipeGestureRecognizer) {
        if swipe.direction == .down { picture?.close() } else { picture?.step(swipe.direction == .left ? 1 : -1) }
    }

    @objc private func doubleTapped(_ tap: UITapGestureRecognizer) {
        let animate = picture?.reduceMotion == false
        showingWhole = false
        if !atBase || zoomScale < fillScale - 0.01 {
            setZoomScale(fillScale, animated: animate)
        } else {
            let point = tap.location(in: canvas)
            let scale = min(maximumZoomScale, fillScale * 2.5)
            let size = CGSize(width: bounds.width / scale, height: bounds.height / scale)
            zoom(
                to: CGRect(
                    x: point.x - size.width / 2, y: point.y - size.height / 2,
                    width: size.width, height: size.height), animated: animate)
        }
    }

    override func accessibilityIncrement() { zoomScale = min(maximumZoomScale, zoomScale + 1) }
    override func accessibilityDecrement() { zoomScale = max(1, zoomScale - 1) }
}
