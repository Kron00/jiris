import AVKit
import SwiftUI

struct CameraView: View {
    @Environment(Store.self) var store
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

    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.accessibilityVoiceOverEnabled) private var voiceOver
    @Environment(\.dynamicTypeSize) private var type
    @State private var rotation = ViewerRotation()
    @State private var expanded = false
    @State private var fullscreen = false
    @State private var hidden = false
    @State private var zoomed = false
    @State private var lastTouch = ContinuousClock.now
    @State private var event: Event?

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

        GeometryReader { proxy in
            let wide = proxy.size.width > proxy.size.height
            let tablet = UIDevice.current.userInterfaceIdiom == .pad
            let full = wide && (!tablet || expanded)
            let split = wide && tablet && !full
            let rail = split ? min(420, proxy.size.width * 0.35) : 0
            let width = proxy.size.width - rail
            HStack(spacing: 0) {
                VStack(spacing: 0) {
                    if !full { header(false) }
                    ViewerPicture(
                        camera: current, preview: preview, main: mainStream,
                        bridge: handoff ? subStream : nil, ready: mainReady,
                        tap: { if full { reveal() } }, step: stepCamera, close: { dismiss() },
                        rotation: rotation, reduceMotion: reduceMotion, zoomed: $zoomed
                    )
                    .ignoresSafeArea(edges: full ? .all : [])
                    .frame(
                        width: width, height: full ? proxy.size.height : min(width * 9 / 16, proxy.size.height * 0.65))
                    if !full {
                        actions(false)
                        if split { Spacer() } else { details }
                    }
                }
                .frame(width: width)
                if split { details.frame(width: rail) }
            }
            .overlay {
                if full {
                    VStack {
                        header(true)
                        Spacer()
                        actions(true).frame(maxWidth: 410)
                    }
                    .padding(.vertical, 6)
                    .opacity(hidden && !voiceOver ? 0 : 1)
                    .allowsHitTesting(!hidden || voiceOver)
                    .accessibilityHidden(hidden && !voiceOver)
                    .animation(reduceMotion ? nil : .easeOut(duration: 0.2), value: hidden)
                }
            }
            .onChange(of: wide) { if !wide { expanded = false } }
            .onChange(of: full, initial: true) {
                fullscreen = full
                reveal()
            }
        }
        .background(Color.black.ignoresSafeArea())
        .statusBarHidden(fullscreen)
        .persistentSystemOverlays(fullscreen ? .hidden : .automatic)
        .onChange(of: voiceOver) { reveal() }
        .task(id: lastTouch) {
            guard fullscreen, !voiceOver else { return }
            do { try await Task.sleep(for: .seconds(3)) } catch { return }
            hidden = true
        }
        .onDisappear { rotation.restore() }
        .interactiveDismissDisabled(zoomed)
        .sheet(item: $event) { EventView(event: $0).modifier(Feedback()) }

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

    private func reveal() {
        hidden = false
        lastTouch = .now
    }

    private func header(_ full: Bool) -> some View {
        let stream = mainStream?.hasPicture == true ? mainStream : subStream ?? mainStream
        let live = stream?.state == .playing && stream?.stalled == false
        let state =
            mainStream?.capacityLimited == true
            ? L.tooManyViewers
            : live
                ? L.live
                : camera.status.state != "online" ? L.offline : mainStream?.stalled == true ? L.notLive : L.connecting
        return HStack(spacing: 8) {
            Button {
                dismiss()
            } label: {
                Image(systemName: "xmark").font(.body.weight(.medium)).frame(width: 44, height: 44)
            }.accessibilityLabel(L.close).accessibilityIdentifier("camera.close")
            Text(camera.title).font(.headline).lineLimit(1).accessibilityAddTraits(.isHeader)
            if !full { Spacer(minLength: 0) }
            Circle().fill(live ? Color.green : Iris.orange).frame(width: 7, height: 7)
            Text(state).font(.subheadline.weight(.medium)).lineLimit(2).fixedSize(horizontal: false, vertical: true)
        }
        .padding(.leading, full ? 0 : 6).padding(.trailing, 18)
        .background(full ? Color.black.opacity(0.68) : .clear, in: Capsule())
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.vertical, 4)
    }

    private func actions(_ full: Bool) -> some View {
        HStack(spacing: 0) {
            control(muted ? L.listen : L.mute, muted ? "speaker.slash" : "speaker.wave.2.fill", "sound") {
                muted.toggle()
                if !muted {
                    try? AVAudioSession.sharedInstance().setCategory(.playback, mode: .moviePlayback)
                    try? AVAudioSession.sharedInstance().setActive(true)
                }
                mainStream?.muted = muted
            }.disabled(camera.can?.audio == false).foregroundStyle(muted ? Color.white : Iris.accent)
            control(L.snapshot, "camera", "snapshot") { Task { await saveImage() } }
            control(L.pip, "pip.enter", "pip") { pipRequested = true }
                .disabled(!AVPictureInPictureController.isPictureInPictureSupported())
            control(L.review, "clock.arrow.trianglehead.counterclockwise.rotate.90", "recordings") {
                store.recordingsCamera = currentID
                dismiss()
                store.tab = 2
            }
            control(
                full ? L.exitFullScreen : L.fullScreen,
                full ? "arrow.down.right.and.arrow.up.left" : "arrow.up.left.and.arrow.down.right", "fullscreen"
            ) {
                expanded = !full
                if UIDevice.current.userInterfaceIdiom != .pad || !full {
                    rotation.request(full ? .portrait : .landscape)
                }
            }
        }
        .padding(.horizontal, 6).padding(.vertical, 5)
        .background(full ? Color.black.opacity(0.68) : .clear, in: Capsule())
    }

    private func control(_ title: String, _ icon: String, _ id: String, action: @escaping () -> Void) -> some View {
        Button {
            reveal()
            action()
        } label: {
            Image(systemName: icon).font(.title3).dynamicTypeSize(...DynamicTypeSize.xxxLarge)
                .frame(maxWidth: .infinity, minHeight: 44).contentShape(.rect)
        }.accessibilityLabel(title).accessibilityIdentifier("camera." + id)
    }

    private var details: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                if cameras.count > 1 {
                    Text(L.otherCameras).font(.headline).accessibilityAddTraits(.isHeader)
                        .padding(.horizontal, 18).padding(.top, 14).padding(.bottom, 12)
                    ScrollView(.horizontal) {
                        LazyHStack(alignment: .top, spacing: 12) {
                            ForEach(cameras.filter { $0.id != currentID }) { other in
                                Button {
                                    select(other.id)
                                } label: {
                                    VStack(alignment: .leading, spacing: 7) {
                                        Thumbnail(path: "cameras/\(other.id)/snapshot")
                                            .clipShape(.rect(cornerRadius: 10))
                                        Text(other.title).font(.subheadline).lineLimit(2)
                                    }.frame(width: type.isAccessibilitySize ? 196 : 136)
                                }.accessibilityIdentifier("camera.switch." + other.id)
                            }
                        }.padding(.horizontal, 18)
                    }.scrollIndicators(.hidden).padding(.bottom, 14)
                }
                RecentEvents(camera: currentID, event: $event) {
                    store.eventsCamera = currentID
                    dismiss()
                    store.tab = 1
                }.id(currentID).padding(.horizontal, 18)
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
        subStream = store.streams.existing(camera: nextID, main: false)
        preview = Frames.preloaded(store.session?.token, id: nextID)
        zoomed = false
        currentID = nextID
        reveal()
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
    @Binding var event: Event?
    let all: () -> Void
    @State private var rows: [Event]?
    @State private var failed = false

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack {
                Text(L.cameraEvents).font(.headline).accessibilityAddTraits(.isHeader)
                Spacer()
                Button(L.allEvents, action: all).font(.subheadline).foregroundStyle(Iris.accent)
                    .frame(minHeight: 44)
            }
            if let rows {
                if rows.isEmpty { Text(L.noEvents).foregroundStyle(.secondary).padding(.vertical) }
                ForEach(rows) { item in
                    Button {
                        event = item
                    } label: {
                        let layout =
                            type.isAccessibilitySize
                            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 8))
                            : AnyLayout(HStackLayout(spacing: 14))
                        layout {
                            EventPhoto(event: item).frame(width: 100).clipShape(.rect(cornerRadius: 9))
                            Text(L.label(item.label)).font(.body.weight(.medium))
                            if !type.isAccessibilitySize { Spacer(minLength: 0) }
                            Text(
                                item.startedAt,
                                format: Calendar.current.isDateInToday(item.startedAt)
                                    ? .dateTime.hour().minute() : .dateTime.month().day().hour().minute()
                            )
                            .font(.subheadline.monospacedDigit()).foregroundStyle(.secondary)
                            if !type.isAccessibilitySize {
                                Image(systemName: "chevron.right").font(.caption.bold()).foregroundStyle(.tertiary)
                            }
                        }.padding(.vertical, 8).contentShape(.rect)
                    }.accessibilityIdentifier("event." + item.id)
                }
            } else if failed {
                Text(L.offline).foregroundStyle(.secondary)
            } else {
                ProgressView()
            }
        }
        .task(id: store.revision) {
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

private struct ViewerPicture: UIViewRepresentable {
    let camera: Camera
    let preview: UIImage?
    let main: VideoStream?
    let bridge: VideoStream?
    let ready: Bool
    let tap: () -> Void
    let step: (Int) -> Void
    let close: () -> Void
    let rotation: ViewerRotation
    let reduceMotion: Bool
    @Binding var zoomed: Bool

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
    static func limit(pixels: CGSize, fit: CGSize, scale: CGFloat) -> CGFloat {
        guard fit.width > 0, fit.height > 0, scale > 0 else { return 1 }
        return max(1, min(pixels.width / fit.width, pixels.height / fit.height) / scale)
    }
}

private final class PictureScroll: UIScrollView, UIScrollViewDelegate {
    let main = VideoSurface.Surface()
    let bridge = VideoSurface.Surface()
    private let canvas = UIImageView()
    private var picture: ViewerPicture?
    private var fit = CGSize.zero
    private var pixels = CGSize.zero
    private var viewport = CGSize.zero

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
        let reset = picture?.camera.id != value.camera.id
        picture = value
        if let scene = window?.windowScene { value.rotation.attach(scene) }
        let status = value.camera.status
        let size = CGSize(width: status.width ?? 3840, height: status.height ?? 2160)
        if reset || pixels != size {
            pixels = size.width > 0 && size.height > 0 ? size : CGSize(width: 3840, height: 2160)
            viewport = .zero
            if reset { zoomScale = 1 }
            setNeedsLayout()
        }
        canvas.image = value.preview
        if let stream = value.bridge { bridge.attach(stream.layer) } else { bridge.detach() }
        if let stream = value.main { main.attach(stream.layer) } else { main.detach() }
        main.isHidden = !value.ready
        accessibilityLabel = value.camera.title
        accessibilityIdentifier = value.ready ? "camera.main.ready" : "camera.main.waiting"
    }

    override func layoutSubviews() {
        super.layoutSubviews()
        guard bounds.size != viewport, bounds.width > 0, bounds.height > 0, pixels.width > 0 else { return }
        viewport = bounds.size
        let previous = zoomScale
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
        zoomScale = min(previous, maximumZoomScale)
        centerPicture()
        let x = contentSize.width * anchor.x - bounds.width / 2
        let y = contentSize.height * anchor.y - bounds.height / 2
        contentOffset = CGPoint(
            x: max(0, min(contentSize.width - bounds.width, x)),
            y: max(0, min(contentSize.height - bounds.height, y)))
    }

    func viewForZooming(in scrollView: UIScrollView) -> UIView? { canvas }
    func scrollViewDidZoom(_ scrollView: UIScrollView) { centerPicture() }

    func scrollViewDidEndZooming(_ scrollView: UIScrollView, with view: UIView?, atScale scale: CGFloat) {
        picture?.zoomed = scale > 1
    }

    private func centerPicture() {
        canvas.center = CGPoint(
            x: max(contentSize.width, bounds.width) / 2,
            y: max(contentSize.height, bounds.height) / 2)
        accessibilityValue = Double(zoomScale).formatted(.percent.precision(.fractionLength(0)))
    }

    override func gestureRecognizerShouldBegin(_ gestureRecognizer: UIGestureRecognizer) -> Bool {
        if gestureRecognizer is UISwipeGestureRecognizer { return zoomScale <= 1 && !isZooming }
        if gestureRecognizer === panGestureRecognizer && zoomScale <= 1 { return false }
        return super.gestureRecognizerShouldBegin(gestureRecognizer)
    }

    @objc private func tapped() { picture?.tap() }

    @objc private func swiped(_ swipe: UISwipeGestureRecognizer) {
        if swipe.direction == .down { picture?.close() } else { picture?.step(swipe.direction == .left ? 1 : -1) }
    }

    @objc private func doubleTapped(_ tap: UITapGestureRecognizer) {
        let animate = picture?.reduceMotion == false
        if zoomScale > 1 {
            setZoomScale(1, animated: animate)
        } else {
            let point = tap.location(in: canvas)
            let scale = min(maximumZoomScale, 2.5)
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
