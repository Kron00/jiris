import SwiftUI
import UIKit

/// One civil day per request. A revision from the live subscription only invalidates today's tail.
@MainActor @Observable final class ReviewDays {
    private(set) var rows: [Date: Timeline] = [:]
    private var pending: [Date: Task<Void, Never>] = [:]
    private var last = Date.distantPast
    private var generation = 0
    private var failed: [Date: Date] = [:]
    private(set) var marks: [Timeline.Mark] = []
    private(set) var recorded: [Span] = []
    private(set) var motion: [Span] = []
    private(set) var version = 0
    private var middle = Date.distantPast
    private let calendar = Calendar.current

    func reset() {
        generation += 1
        pending.values.forEach { $0.cancel() }
        pending.removeAll()
        rows.removeAll()
        failed.removeAll()
        last = .distantPast
        middle = .distantPast
        rebuild()
    }

    func center(_ date: Date, api: API, camera: String, refresh: Bool = false) {
        let day = calendar.startOfDay(for: date)
        if day != middle {
            middle = day
            rebuild()
        }
        for offset in [0, -1, 1] {
            guard let start = calendar.date(byAdding: .day, value: offset, to: day), start <= .now else { continue }
            request(start, api: api, camera: camera, refresh: refresh)
        }
    }

    /// Missing data (a day in flight or the seconds since the last tail update) is not a gap.
    func recording(at time: Date) -> Bool? {
        guard let spans = rows[calendar.startOfDay(for: time)]?.recorded else { return nil }
        if spans.contains(where: { $0.from <= time && time <= $0.to }) { return true }
        if time >= last && calendar.isDateInToday(time) { return nil }
        return false
    }

    private func rebuild() {
        let days = rows.keys.filter { abs($0.timeIntervalSince(middle)) < 26 * 3600 }.sorted()
        let active = days.compactMap { rows[$0] }
        marks = active.flatMap { $0.events ?? [] }.sorted { $0.from < $1.from }
        recorded = active.flatMap { $0.recorded ?? [] }
        motion = active.flatMap { $0.motion ?? [] }
        version += 1
    }

    func request(_ day: Date, api: API, camera: String, refresh: Bool = false) {
        let now = Date.now
        guard pending[day] == nil, day < now, failed[day, default: .distantPast] < now,
            let next = calendar.date(byAdding: .day, value: 1, to: day)
        else { return }
        let old = rows[day]
        if old != nil && (next <= now || (!refresh && now.timeIntervalSince(last) < 45)) { return }
        let start = old == nil ? day : max(day, last.addingTimeInterval(-90))
        let span = Span(from: start, to: min(now, next))
        guard span.duration >= 1 else { return }
        let id = generation
        pending[day] = Task {
            defer { if generation == id { pending[day] = nil } }
            do {
                let query = span.query + [URLQueryItem(name: "camera", value: camera)]
                let page = try await api.send(Route<[Timeline]>("timeline", query: query))
                guard generation == id, let fresh = page.first(where: { $0.cameraId == camera }) else { return }
                rows[day] = Self.merge(old, fresh, from: start)
                if next > now { last = now }
                // Keep adjacent days warm without retaining an entire archive of event metadata.
                if rows.count > 9,
                    let far = rows.keys.max(by: {
                        abs($0.timeIntervalSince(middle)) < abs($1.timeIntervalSince(middle))
                    })
                {
                    rows[far] = nil
                }
                rebuild()
            } catch {
                if !Task.isCancelled { failed[day] = now.addingTimeInterval(8) }
            }
        }
    }

    nonisolated static func merge(_ old: Timeline?, _ new: Timeline, from: Date) -> Timeline {
        guard let old else { return new }
        func join(_ original: [Span]?, _ tail: [Span]?) -> [Span] {
            var ranges = (original ?? []).filter { $0.from < from }
            if let end = ranges.last, end.to > from { ranges[ranges.count - 1] = Span(from: end.from, to: from) }
            for item in tail ?? [] {
                if let end = ranges.last, end.to >= item.from {
                    ranges[ranges.count - 1] = Span(from: end.from, to: max(item.to, end.to))
                } else {
                    ranges.append(item)
                }
            }
            return ranges
        }
        let ids = Set((new.events ?? []).map(\.id))
        let retained = (old.events ?? []).filter { $0.from < from && !ids.contains($0.id) }
        return Timeline(
            cameraId: new.cameraId, recorded: join(old.recorded, new.recorded),
            motion: join(old.motion, new.motion), events: retained + (new.events ?? []))
    }
}

@MainActor @Observable final class ReviewDeck {
    let video = VideoStream()
    let days = ReviewDays()
    let previews = ScrubPreviews()
    var speed = 1.0

    func jumpDay(_ distance: Int) {
        guard let target = Calendar.current.date(byAdding: .day, value: distance, to: position) else { return }
        selection = nil
        seek(min(target, .now))
    }

    private var selectedEvent: Timeline.Mark?

    func jumpEvent(_ mark: Timeline.Mark) {
        seek(mark.from.addingTimeInterval(-3), play: selection == nil)
        selectedEvent = mark
    }

    // A new wish replaces all outstanding blocks for that camera. Keep the wide pass
    // independent so a two-second detail request cannot cancel the rest of the film.
    private let overview: Strips
    private let detail: Strips

    init(
        overview: Strips = Strips(memoryLimitBytes: 8 * 1024 * 1024),
        detail: Strips = Strips(memoryLimitBytes: 7 * 1024 * 1024)
    ) {
        self.overview = overview
        self.detail = detail
    }

    typealias Preview = (image: CGImage, time: Date)
    // A strip block can evict the thumbnail currently on screen. Keep the last
    // visible sample through rotation and while a replacement block is decoded.
    @ObservationIgnored private var displayed: [String: Preview] = [:]

    func nearest(_ id: String, _ at: Date, retain: Bool = false) -> Preview? {
        var choice = displayed[id]
        func consider(_ sample: Preview?) {
            guard let sample else { return }
            if let current = choice,
                abs(current.time.timeIntervalSince(at)) <= abs(sample.time.timeIntervalSince(at)) { return }
            choice = sample
        }
        consider(previews.nearest(id, at))
        consider(overview.nearest(id, at))
        consider(detail.nearest(id, at))
        if retain, displayed[id]?.time != choice?.time {
            if displayed.count >= 12, displayed[id] == nil, let first = displayed.keys.first {
                displayed[first] = nil
            }
            displayed[id] = choice
        }
        return choice
    }

    var camera = ""
    var live = true
    var playing = true
    var moving = false
    var selection: Span?
    var date = Date.now
    var active = false
    // The rail draws transient pinch scales itself. Publish once at rest for VoiceOver.
    @ObservationIgnored var window: Double = 3600
    private(set) var accessibilityWindow: Double = 3600
    var lastAction = Date.now
    var reduceMotion = false
    @ObservationIgnored var position = Date.now
    @ObservationIgnored var api: API?
    @ObservationIgnored weak var rail: ScrubRail?
    @ObservationIgnored weak var cover: ReviewImage?
    @ObservationIgnored weak var clock: UILabel?
    @ObservationIgnored var miniatures = NSHashTable<ReviewImage>.weakObjects()
    @ObservationIgnored var ids: [String] = []
    #if JIRIS_METRICS && targetEnvironment(simulator)
        @ObservationIgnored private var changes = 0
        @ObservationIgnored private var ready = 0
        @ObservationIgnored private var worst = 0.0
    #endif
    @ObservationIgnored private var awaiting = false
    @ObservationIgnored private var lastFrame: Date?
    @ObservationIgnored private var second = Int.min
    @ObservationIgnored private var lastRevision = -1
    @ObservationIgnored private var lastLoad = 0.0
    @ObservationIgnored private var lastWide = Date.distantPast
    @ObservationIgnored private var lastSpan = 0.0
    @ObservationIgnored private var lastFine = Date.distantPast
    @ObservationIgnored var trimTarget: Date?
    @ObservationIgnored private var lastTick = 0.0
    var accessibilityTime = Date.now
    var stale = false
    var gap = false
    @ObservationIgnored private var direction = 1.0
    @ObservationIgnored private var previousCamera = ""
    @ObservationIgnored private var calendar = Calendar.current
    @ObservationIgnored private var formatter: DateFormatter = {
        let format = DateFormatter()
        format.timeStyle = .medium
        return format
    }()

    func activate(_ api: API, ids: [String]) {
        if self.api != api {
            days.reset()
            displayed.removeAll()
            previews.clear()
            overview.clear()
            detail.clear()
            previousCamera = ""
        }
        self.api = api
        self.ids = ids
        active = true
        guard let first = ids.first else {
            stop()
            return
        }
        if !ids.contains(camera) {
            camera = first
            days.reset()
            selection = nil
        }
        seek(live ? .now : position, play: playing)
    }

    func stop() {
        active = false
        moving = false
        video.stop()
        rail?.suspend()
    }

    // Logout may arrive while a preview block is still being decoded. Cancel
    // both independent caches before removing this session's frame directory.
    func forget(token: String?) {
        stop()
        api = nil
        days.reset()
        displayed.removeAll()
        cover?.clear()
        for miniature in miniatures.allObjects { miniature.clear() }
        previews.clear()
        overview.clear(token: token)
        detail.clear(token: token)
    }

    func choose(_ id: String) {
        guard camera != id else { return }
        camera = id
        days.reset()
        seek(position, play: playing)
    }

    func seek(_ target: Date, play: Bool = true) {
        guard active, let api else { return }
        let now = Date.now
        selectedEvent = nil
        moving = false
        playing = play
        trimTarget = nil
        stale = false
        gap = false
        lastTick = CACurrentMediaTime()
        accessibilityWindow = window
        accessibilityTime = target
        live = play && now.timeIntervalSince(target) < 0.65
        position = live ? now : min(now, target)
        lastAction = now
        rail?.resetScroll()
        days.center(position, api: api, camera: camera)
        updatePreview()
        awaiting = true
        #if JIRIS_METRICS && targetEnvironment(simulator)
            Diagnostics.mark("review seek")
        #endif
        if live {
            video.live(api, camera: camera, main: true)
        } else if play {
            video.play(api, camera: camera, from: position, speed: speed)
        } else {
            video.still(api, camera: camera, at: position)
        }
        refresh()
        load(force: true)
    }

    func toggle() {
        if playing {
            playing = false
            live = false
            moving = false
            awaiting = false
            video.pause()
            rail?.resetScroll()
            lastAction = .now
        } else {
            seek(position)
        }
    }

    func begin() {
        guard !moving else { return }
        moving = true
        live = false
        awaiting = false
        lastAction = .now
        video.pause()
        moved(position)
    }

    func moved(_ target: Date) {
        guard moving else { return }
        let next = min(target, .now)
        if next != position { direction = next > position ? 1 : -1 }
        position = next
        #if JIRIS_METRICS && targetEnvironment(simulator)
            let lastMove = CACurrentMediaTime()
        #endif
        awaiting = false
        let hit = updatePreview()
        refresh()
        #if JIRIS_METRICS && targetEnvironment(simulator)
            changes += 1
            if hit { ready += 1 }
            worst = max(worst, CACurrentMediaTime() - lastMove)
        #endif
    }

    func settle() {
        guard moving else { return }
        #if JIRIS_METRICS && targetEnvironment(simulator)
            Diagnostics.mark("strip updates \(changes) cached \(ready) longest us \(Int(worst * 1e6))")
            changes = 0
            ready = 0
            worst = 0
        #endif
        seek(position, play: selection == nil)
    }

    func refresh() {
        let seconds = Int(position.timeIntervalSince1970)
        if !live && (moving || !playing || awaiting || gap) {
            let missing = days.recording(at: position) == false
            if gap != missing { gap = missing }
        }
        if seconds != second {
            second = seconds
            clock?.text = formatter.string(from: position)
            if !moving || UIAccessibility.isVoiceOverRunning { accessibilityTime = position }
            if !calendar.isDate(date, inSameDayAs: position) { date = position }
        }
        rail?.paint()
    }

    @discardableResult func updatePreview() -> Bool {
        if let nearest = nearest(camera, trimTarget ?? position, retain: true) {
            cover?.show(nearest.image)
            previousCamera = camera
            return true
        } else if previousCamera != camera {
            if live, let cached = Frames.preloaded(api?.token, id: camera)?.cgImage {
                cover?.show(cached)
            } else {
                cover?.clear()
            }
        }
        previousCamera = camera
        return false
    }

    func frame() {
        guard active, let api else { return }
        let revision = overview.revision &+ detail.revision &+ previews.revision
        let changed = lastRevision != revision
        lastRevision = revision
        let now = CACurrentMediaTime()
        let time = video.time
        if awaiting, time != nil, video.hasPicture,
            video.state == (playing ? .playing : .idle)
        {
            awaiting = false
            cover?.reveal(animated: !reduceMotion)
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("review frame")
            #endif
        } else if changed && (awaiting || moving) {
            updatePreview()
        }
        if !moving && playing && !awaiting, let time, time != lastFrame {
            lastFrame = time
            lastTick = now
            if stale { stale = false }
            if !live && Date.now.timeIntervalSince(time) < 0.45 {
                seek(.now)
                return
            }
            position = live ? .now : min(time, .now)
            refresh()
        }
        if !moving && playing && now - lastTick > 2 && !stale { stale = true }
        if !moving && !live && playing && video.state == .ended {
            if Date.now.timeIntervalSince(position) < 4 {
                seek(.now)
                return
            }
            playing = false
        }
        if changed || rail?.version != days.version { refresh() }
        if !moving && now - lastLoad > 0.13 {
            days.center(position, api: api, camera: camera)
            previews.loadEvents(api, marks: days.marks, at: position, window: window)
            load()
        }
    }

    private func load(force: Bool = false) {
        guard let api else { return }
        lastLoad = CACurrentMediaTime()
        if force || abs(position.timeIntervalSince(lastWide)) > window * 0.13 || abs(lastSpan - window) > window * 0.18 {
            lastWide = previews.first ? .distantPast : position
            lastSpan = window
            previews.retain(Set(ids.prefix(6)).union([camera]))
            previews.prepare(api, camera: camera, primary: true, time: position, window: window, direction: direction)
            for id in ids.prefix(6) where id != camera {
                previews.prepare(api, camera: id, primary: false, time: position, window: window, direction: direction)
            }
        }
        // All drag reads are synchronous lookups. Only issue the larger, disk-backed
        // engine requests once the gesture has settled and the coarse pass arrived.
        guard !moving, previews.revision > 0,
            force || abs(position.timeIntervalSince(lastFine)) >= 24 else { return }
        lastFine = position
        let from = position.addingTimeInterval(-48)
        let to = min(Date.now, position.addingTimeInterval(48))
        detail.want(api, camera: camera, from: from, to: to, every: 2)
        for id in ids.prefix(6) where id != camera {
            overview.want(api, camera: id, from: from, to: to, every: 6)
        }
    }

    func event(_ forward: Bool) -> Timeline.Mark? {
        let marks = days.marks
        return marks.adjacent(to: position, selected: selectedEvent, forward: forward)
    }

    func select() {
        let length = min(60, window * 0.3)
        let end = min(.now, position.addingTimeInterval(length / 2))
        selection = Span(from: end.addingTimeInterval(-length), to: end)
        window = 300
        seek(end.addingTimeInterval(-length / 2), play: false)
    }
}

final class ReviewImage: UIView {
    var id = ""
    var image: CGImage?
    override init(frame: CGRect) {
        super.init(frame: frame)
        isUserInteractionEnabled = false
        layer.contentsGravity = .resizeAspect
        clipsToBounds = true
    }
    required init?(coder: NSCoder) { nil }
    func show(_ next: CGImage) {
        if image !== next {
            image = next
            layer.contents = next
        }
        if alpha != 1 {
            layer.removeAllAnimations()
            alpha = 1
        }
    }
    func clear() {
        image = nil
        layer.contents = nil
    }
    func reveal(animated: Bool) {
        if animated { UIView.animate(withDuration: 0.13) { self.alpha = 0 } } else { alpha = 0 }
    }
}

private struct Still: UIViewRepresentable {
    let deck: ReviewDeck
    var id: String?
    func makeUIView(context: Context) -> ReviewImage {
        let view = ReviewImage()
        if let id {
            view.id = id
            deck.miniatures.add(view)
            if let result = deck.nearest(id, deck.position) {
                view.show(result.image)
            } else if deck.live, let cached = Frames.preloaded(deck.api?.token, id: id)?.cgImage {
                view.show(cached)
            }
        } else {
            deck.cover = view
            if !deck.playing || deck.moving { deck.updatePreview() }
        }
        return view
    }
    func updateUIView(_ view: ReviewImage, context: Context) {}
}

private struct Readout: UIViewRepresentable {
    let deck: ReviewDeck
    func makeUIView(context: Context) -> UILabel {
        let label = UILabel()
        deck.clock = label
        label.adjustsFontForContentSizeCategory = true
        label.font = UIFontMetrics(forTextStyle: .largeTitle).scaledFont(
            for: .monospacedDigitSystemFont(ofSize: 28, weight: .semibold), maximumPointSize: 38)
        label.textAlignment = .center
        label.textColor = .white
        label.adjustsFontSizeToFitWidth = true
        label.minimumScaleFactor = 0.55
        label.text = deck.position.formatted(date: .omitted, time: .standard)
        label.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        return label
    }
    func updateUIView(_ view: UILabel, context: Context) {}
}

struct Review: View {
    @Environment(Store.self) private var store
    @Environment(\.scenePhase) private var phase
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.verticalSizeClass) private var vertical
    @State private var deck = ReviewDeck()
    @State private var calendar = false
    @State private var exporting = false
    @State private var hidden = false
    @State private var wide = false
    @State private var panY: CGFloat = 0
    @GestureState private var dragY: CGFloat = 0
    private var landscape: Bool { vertical == .compact || wide }
    private var ids: [String] { store.cameras.map(\.id) }
    private var active: Bool { phase == .active && store.tab == 2 && !exporting && !calendar }
    private struct Session: Equatable {
        let api: API
        let active: Bool
        let ids: [String]
    }

    var body: some View {
        NavigationStack {
            GeometryReader { geometry in
                let height = geometry.size.height
                let compact = height < 630
                let pictureHeight = min(geometry.size.width * 9 / 16, max(144, height - 307))
                ZStack(alignment: .top) {
                    // Keep the display layer attached across orientation changes.
                    // A paused stream has no next frame to repaint a new surface.
                    if !ids.isEmpty {
                        picture
                            .frame(height: landscape ? nil : pictureHeight)
                            .ignoresSafeArea(edges: landscape ? .all : [])
                            .onTapGesture {
                                guard landscape else { return }
                                hidden.toggle()
                                deck.lastAction = .now
                            }
                    }
                    if ids.isEmpty {
                        EmptyScene(title: L.noCameras, symbol: "video.slash")
                    } else if landscape {
                        VStack(spacing: 0) {
                            HStack {
                                cameras
                                Spacer()
                                Readout(deck: deck).frame(maxWidth: 240, maxHeight: 46)
                                Spacer()
                                sound
                                actions
                            }
                            .buttonStyle(.plain)
                            .foregroundStyle(.white)
                            .padding(.horizontal, Iris.inset)
                            .background(alignment: .top) {
                                LinearGradient(colors: [.black.opacity(0.5), .clear],
                                    startPoint: .top, endPoint: .bottom)
                                    .ignoresSafeArea().allowsHitTesting(false)
                            }
                            Spacer(minLength: 0)
                            VStack(spacing: 0) {
                                rail.frame(height: 96)
                                transport
                            }
                            .padding(.top, 6)
                            .background(.black, ignoresSafeAreaEdges: [.horizontal, .bottom])
                        }
                        .opacity(hidden && deck.selection == nil ? 0 : 1)
                        .allowsHitTesting(!hidden || deck.selection != nil)
                        .accessibilityHidden(hidden)
                    } else {
                        VStack(spacing: 0) {
                            Color.clear.frame(height: pictureHeight).allowsHitTesting(false)
                            HStack(spacing: 4) {
                                sound.frame(width: 44, height: 44)
                                cameraRow.frame(height: compact ? 42 : 62)
                                actions.frame(width: 44, height: 44)
                            }
                            .buttonStyle(.plain).font(.title3)
                            .padding(.horizontal, 8).padding(.top, compact ? 6 : 12)
                            Spacer(minLength: 4)
                            day.frame(height: 44)
                            Spacer(minLength: 4)
                            rail.frame(height: compact ? 144 : 182)
                            Spacer(minLength: 2)
                            transport.padding(.bottom, compact ? 4 : 14)
                        }
                    }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .animation(reduceMotion ? nil : .easeOut(duration: 0.2), value: hidden)
            }
            .onGeometryChange(for: Bool.self) { proxy in
                proxy.size.width > proxy.size.height * 1.2
            } action: {
                wide = $0
            }
            .background(landscape ? Color.black : Iris.canvas)
            .toolbar(.hidden, for: .navigationBar)
            .toolbar(landscape && (vertical == .compact || hidden) ? .hidden : .visible, for: .tabBar)
            .statusBarHidden(landscape && hidden)
            .onChange(of: Session(api: store.api, active: active, ids: ids), initial: true) { _, value in
                if value.active {
                    if let id = store.recordingsCamera {
                        deck.choose(id)
                        if let time = store.recordingsTime {
                            deck.live = false
                            deck.position = time
                            deck.playing = true
                            store.recordingsTime = nil
                        }
                        store.recordingsCamera = nil
                    }
                    deck.activate(value.api, ids: value.ids)
                } else { deck.stop() }
            }
            .onChange(of: reduceMotion, initial: true) { deck.reduceMotion = reduceMotion }
            .onChange(of: store.revision) {
                if active { deck.days.center(deck.position, api: store.api, camera: deck.camera, refresh: true) }
            }
            .onAppear {
                store.review = deck
                if active && !deck.active { deck.activate(store.api, ids: ids) }
            }
            .onDisappear { deck.stop() }
            .task(id: deck.lastAction) {
                if deck.moving { hidden = false }
                try? await Task.sleep(for: .seconds(3))
                if !Task.isCancelled && landscape && deck.playing && !deck.moving && !UIAccessibility.isVoiceOverRunning
                {
                    hidden = true
                }
            }
            .onChange(of: deck.camera) { panY = 0 }
            .onChange(of: landscape) {
                panY = 0
                if active && !deck.playing { deck.seek(deck.position, play: false) }
                hidden = false
                deck.lastAction = .now
            }
            .sheet(isPresented: $calendar) {
                RecordingCalendar(deck: deck, api: store.api) { date in
                    deck.selection = nil
                    deck.position = date
                    deck.live = false
                    deck.playing = true
                    calendar = false
                }.presentationDetents([.height(440), .large]).presentationDragIndicator(.visible)
            }
            .sheet(isPresented: $exporting) {
                if let range = deck.selection {
                    ExportView(camera: deck.camera, span: range).modifier(Feedback())
                }
            }
        }
    }

    private var sensorAspect: CGFloat {
        if let status = store.camera(deck.camera)?.status, let width = status.width,
            let height = status.height, width > 0, height > 0 {
            return CGFloat(width) / CGFloat(height)
        }
        return 16.0 / 9
    }

    private var picture: some View {
        Color.black.overlay {
            GeometryReader { proxy in
                let size = proxy.size
                let aspect = sensorAspect
                let width = landscape ? max(size.width, size.height * aspect) : size.width
                let height = landscape ? max(size.height, size.width / aspect) : size.height
                let limit = max(0, (height - size.height) / 2)
                ZStack {
                    VideoSurface(stream: deck.video)
                    Still(deck: deck)
                }
                .frame(width: width, height: height)
                .position(x: size.width / 2, y: size.height / 2 + min(limit, max(-limit, panY + dragY)))
                .contentShape(.rect)
                .gesture(
                    DragGesture().updating($dragY) { value, state, _ in state = value.translation.height }
                        .onEnded { value in
                            panY = min(limit, max(-limit, panY + value.translation.height))
                        }, isEnabled: landscape)
            }
        }.overlay {
            if deck.gap
                || !deck.moving
                    && (deck.stale || deck.video.stalled || deck.video.state == .offline || deck.video.state == .ended)
            {
                Label(deck.live ? L.notLive : L.noRecording, systemImage: "video.slash")
                    .font(.callout.weight(.semibold)).foregroundStyle(deck.live ? Iris.videoWarning : .white)
                    .shadow(color: .black, radius: 2).padding(12)
                    .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            }
        }.clipped().contentShape(.rect)
    }

    private var cameraRow: some View {
        GeometryReader { proxy in
            ScrollView(.horizontal) {
                HStack(spacing: 8) {
                    ForEach(store.cameras) { camera in
                        Button {
                            deck.choose(camera.id)
                        } label: {
                            let selected = camera.id == deck.camera
                            VStack(spacing: 4) {
                                Color.black.overlay { Still(deck: deck, id: camera.id) }
                                    .frame(height: 40)
                                    .clipShape(.rect(cornerRadius: Iris.radius))
                                    .overlay {
                                        RoundedRectangle(cornerRadius: Iris.radius)
                                            .strokeBorder(.white.opacity(selected ? 1 : 0.14), lineWidth: selected ? 2 : 1)
                                    }
                                if proxy.size.height >= 60 {
                                    Text(camera.title).font(.caption.weight(selected ? .bold : .regular))
                                        .lineLimit(1).foregroundStyle(.white)
                                }
                            }
                            .frame(width: min(78, max(66, (proxy.size.width - 16) / 3)))
                        }.buttonStyle(.plain)
                            .accessibilityLabel(camera.title)
                            .accessibilityIdentifier("review.camera." + camera.id)
                            .accessibilityAddTraits(camera.id == deck.camera ? .isSelected : [])
                    }
                }.frame(minWidth: proxy.size.width)
            }.scrollIndicators(.hidden)
        }
    }

    private var cameras: some View {
        Menu(L.cameras, systemImage: "video") {
            ForEach(store.cameras) { camera in Button(camera.title) { deck.choose(camera.id) } }
            Button(L.days) { calendar = true }
        }.labelStyle(.iconOnly).buttonStyle(.plain)
    }

    private var sound: some View {
        Button(deck.video.muted ? L.listen : L.mute,
            systemImage: deck.video.muted ? "speaker.slash.fill" : "speaker.wave.2.fill") {
            deck.video.muted.toggle()
        }.labelStyle(.iconOnly).disabled(ids.isEmpty)
    }

    private static let shortDate: DateFormatter = {
        let f = DateFormatter()
        f.dateStyle = .medium
        f.doesRelativeDateFormatting = true
        return f
    }()

    private var day: some View {
        HStack(spacing: 3) {
            dayButton(-1)
            Spacer(minLength: 0)
            Button { calendar = true } label: {
                HStack(spacing: 6) {
                    Image(systemName: "calendar")
                    Text(Self.shortDate.string(from: deck.date))
                        .font(.headline).lineLimit(1).minimumScaleFactor(0.7)
                }.frame(height: 44)
            }.accessibilityIdentifier("review.calendar")
            Readout(deck: deck).frame(maxWidth: 174, maxHeight: 42)
            Spacer(minLength: 0)
            dayButton(1).disabled(Calendar.current.isDateInToday(deck.date))
        }.buttonStyle(.plain).foregroundStyle(.white)
    }

    private func dayButton(_ distance: Int) -> some View {
        let date = Calendar.current.date(byAdding: .day, value: distance, to: deck.date) ?? deck.date
        return Button { deck.jumpDay(distance) } label: {
            Image(systemName: distance < 0 ? "chevron.left" : "chevron.right")
                .font(.subheadline.bold()).frame(width: 44, height: 44).contentShape(.rect)
        }
        .accessibilityLabel(date.formatted(date: .complete, time: .omitted))
        .accessibilityIdentifier(distance < 0 ? "review.yesterday" : "review.tomorrow")
    }

    private func rate(_ number: Double) -> String { number.formatted() + "×" }

    private var speed: some View {
        Menu {
            ForEach([1.0, 2, 4, 8, 16], id: \.self) { value in
                Button {
                    deck.speed = value
                    if deck.playing && !deck.live { deck.seek(deck.position) }
                } label: {
                    if deck.speed == value {
                        Label(rate(value), systemImage: "checkmark")
                    } else { Text(rate(value)) }
                }
            }
        } label: {
            Text(rate(deck.speed)).font(.headline.monospacedDigit()).lineLimit(1)
                .minimumScaleFactor(0.65).frame(width: 52, height: 48).contentShape(.rect)
        }.accessibilityIdentifier("review.speed")
    }

    private var actions: some View {
        Group {
            if deck.selection == nil {
                Button(L.export, systemImage: "square.and.arrow.up") { deck.select() }
                    .accessibilityIdentifier("review.select")
            } else {
                Button(L.close, systemImage: "xmark") {
                    deck.selection = nil
                    deck.rail?.paint()
                }
            }
        }.labelStyle(.iconOnly).foregroundStyle(.primary).disabled(ids.isEmpty)
    }

    private var recordingStatus: String? {
        if deck.live {
            return deck.video.state == .playing && !deck.stale && !deck.video.stalled ? L.live : L.notLive
        }
        return deck.days.recording(at: deck.accessibilityTime).map { $0 ? L.recorded : L.noRecording }
    }

    private var rail: some View {
        Scrub(deck: deck)
            .accessibilityElement(children: .ignore)
            .accessibilityIdentifier("review.strip")
            .accessibilityLabel(L.scrub)
            .accessibilityValue(
                [
                    deck.accessibilityTime.formatted(date: .abbreviated, time: .standard),
                    L.window,
                    Duration.seconds(deck.accessibilityWindow).formatted(.units(allowed: [.hours, .minutes])),
                    recordingStatus,
                ].compactMap { $0 }.joined(separator: ", ")
            )
            .accessibilityAdjustableAction { direction in
                deck.seek(deck.position.addingTimeInterval(direction == .increment ? 10 : -10), play: false)
            }
            .accessibilityAction(named: L.previousWindow) {
                deck.seek(deck.position.addingTimeInterval(-deck.window), play: false)
            }
            .accessibilityAction(named: L.tenMinutes) { zoom(600) }
            .accessibilityAction(named: L.hour) { zoom(3600) }
            .accessibilityAction(named: L.day) { zoom(86400) }
    }

    private func zoom(_ span: Double) {
        deck.window = span
        deck.seek(deck.position, play: deck.playing)
    }

    private var liveIndicator: Color {
        guard deck.live else { return .secondary }
        return deck.stale || deck.video.stalled || deck.video.state != .playing ? Iris.videoWarning : Iris.live
    }

    @ViewBuilder private var transport: some View {
        if let range = deck.selection {
            HStack(spacing: 12) {
                ForEach([true, false], id: \.self) { start in
                    let date = start ? range.from : range.to
                    VStack(alignment: .leading) {
                        Text(start ? L.start : L.end).font(.caption).foregroundStyle(.secondary)
                        Text(date, format: .dateTime.hour().minute().second())
                            .font(.subheadline.monospacedDigit().bold()).lineLimit(1).minimumScaleFactor(0.6)
                    }.accessibilityElement(children: .combine)
                        .accessibilityIdentifier(start ? "review.from" : "review.to")
                        .accessibilityAdjustableAction { direction in
                            deck.selection = ScrubScale(window: deck.window, width: 1).trim(
                                range, start: start,
                                to: date.addingTimeInterval(direction == .increment ? 1 : -1), now: .now)
                        }
                }
                Spacer(minLength: 0)
                Button(L.export) { exporting = true }.buttonStyle(.plain).font(.headline).foregroundStyle(.white)
                    .accessibilityIdentifier("review.export")
            }.padding(.horizontal, 16).frame(minHeight: 56)
        } else {
            HStack {
                speed
                Spacer(minLength: 0)
                Button(L.previousEvent, systemImage: "backward.end.fill") {
                    if let event = deck.event(false) { deck.jumpEvent(event) }
                }.disabled(deck.event(false) == nil).accessibilityIdentifier("review.previous")
                Button(deck.playing ? L.pause : L.play, systemImage: deck.playing ? "pause.fill" : "play.fill") {
                    deck.toggle()
                }.accessibilityIdentifier(deck.playing ? "review.playing" : "review.paused")
                    .buttonStyle(TransportButton(primary: true))
                Button(L.nextEvent, systemImage: "forward.end.fill") {
                    if let event = deck.event(true) { deck.jumpEvent(event) }
                }.disabled(deck.event(true) == nil).accessibilityIdentifier("review.next")
                Spacer(minLength: 0)
                Button { deck.seek(.now) } label: {
                    HStack(spacing: 4) {
                        Circle().fill(liveIndicator).frame(width: 7, height: 7)
                        Text(L.live).font(.subheadline.bold()).lineLimit(1).minimumScaleFactor(0.7)
                    }
                }.accessibilityLabel(L.goNow).accessibilityIdentifier("review.now")
            }
            .font(.title3.bold()).labelStyle(.iconOnly).buttonStyle(TransportButton())
            .padding(.horizontal, Iris.inset).frame(maxWidth: 520)
        }
    }
}

private struct RecordingCalendar: UIViewRepresentable {
    let deck: ReviewDeck
    let api: API
    let choose: (Date) -> Void
    func makeCoordinator() -> Coordinator { Coordinator(self) }
    func makeUIView(context: Context) -> UICalendarView {
        let view = UICalendarView()
        view.availableDateRange = DateInterval(start: .distantPast, end: .now)
        view.delegate = context.coordinator
        view.selectionBehavior = UICalendarSelectionSingleDate(delegate: context.coordinator)
        let current = Calendar.current.dateComponents([.year, .month, .day], from: deck.position)
        view.setVisibleDateComponents(current, animated: false)
        context.coordinator.load(view)
        return view
    }
    func updateUIView(_ view: UICalendarView, context: Context) {}
    @MainActor final class Coordinator: NSObject, UICalendarViewDelegate, UICalendarSelectionSingleDateDelegate {
        let parent: RecordingCalendar
        var recorded: [Date: Date] = [:]
        var events: Set<Date> = []
        var task: Task<Void, Never>?
        let calendar = Calendar.current
        init(_ parent: RecordingCalendar) { self.parent = parent }
        func calendarView(_ calendarView: UICalendarView, didChangeVisibleDateComponentsFrom previous: DateComponents) {
            load(calendarView)
        }
        func load(_ view: UICalendarView) {
            task?.cancel()
            guard let date = calendar.date(from: view.visibleDateComponents),
                let month = calendar.dateInterval(of: .month, for: date)
            else { return }
            task = Task { [weak view] in
                let camera = parent.deck.camera
                let range = Span(from: month.start, to: min(month.end, .now))
                let query = range.query + [URLQueryItem(name: "camera", value: camera)]
                guard let row = try? await parent.api.send(Route<[Timeline]>("timeline", query: query)).first,
                    !Task.isCancelled
                else { return }
                for mark in row.events ?? [] { events.insert(calendar.startOfDay(for: mark.from)) }
                var day = month.start
                var dates = [DateComponents]()
                while day < range.to, let end = calendar.date(byAdding: .day, value: 1, to: day) {
                    if let first = row.recorded?.first(where: { $0.to > day && $0.from < end }) {
                        recorded[day] = max(first.from, day)
                    }
                    dates.append(calendar.dateComponents([.year, .month, .day], from: day))
                    day = end
                }
                view?.reloadDecorations(forDateComponents: dates, animated: false)
            }
        }
        func calendarView(_ calendarView: UICalendarView, decorationFor components: DateComponents) -> UICalendarView
            .Decoration?
        {
            guard let date = calendar.date(from: components), recorded[calendar.startOfDay(for: date)] != nil else {
                return nil
            }
            if events.contains(calendar.startOfDay(for: date)) {
                return .image(UIImage(systemName: "bell.fill"), color: UIColor(Iris.accent), size: .small)
            }
            return .default(color: .secondaryLabel, size: .small)
        }
        func dateSelection(_ selection: UICalendarSelectionSingleDate, didSelectDate components: DateComponents?) {
            guard let components, let date = calendar.date(from: components) else { return }
            parent.choose(recorded[calendar.startOfDay(for: date)] ?? date)
        }
    }
}
private struct TransportButton: ButtonStyle {
    var primary = false
    @Environment(\.isEnabled) private var enabled

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .dynamicTypeSize(...DynamicTypeSize.xxLarge)
            .frame(width: 56, height: 56)
            .foregroundStyle(Color.white)
            .background(primary ? Color(white: 0.19) : .clear, in: .circle)
            .contentShape(.circle)
            .opacity(!enabled ? 0.33 : configuration.isPressed ? 0.65 : 1)
    }
}

struct ExportView: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    let camera: String
    private let start: Date
    private let end: Date
    @State private var file: URL?
    @State private var busy = false
    @State private var progress = 0.0
    @State private var showPicker = false
    @State private var job: Task<Void, Never>?
    init(camera: String, span: Span) {
        self.camera = camera
        start = span.from
        end = span.to
    }
    var body: some View {
        NavigationStack {
            List {
                if let file {
                    Button(L.photos, systemImage: "photo") {
                        Task {
                            await store.perform {
                                try await Photos.save(file: file)
                                store.notice = L.saved
                            }
                        }
                    }
                    Button(L.files, systemImage: "folder") { showPicker = true }
                        .accessibilityIdentifier("review.files")
                        .sheet(isPresented: $showPicker) { FilesPicker(file: file) }
                } else {
                    LabeledContent(L.start, value: start.formatted(date: .abbreviated, time: .standard))
                    LabeledContent(L.end, value: end.formatted(date: .abbreviated, time: .standard))
                    if busy { ProgressView(value: progress) }
                    Button(L.export) { job = Task { await makeFile() } }.disabled(start >= end || busy)
                        .accessibilityIdentifier("review.makeFile")
                }
            }.recorderList().navigationTitle(L.export).toolbar { Button(L.done) { dismiss() } }
        }.onDisappear {
            job?.cancel()
            if let file { try? FileManager.default.removeItem(at: file) }
        }
    }
    func makeFile() async {
        busy = true
        defer { busy = false }
        await store.perform {
            let request = ExportInput(cameraId: camera, from: start, to: end)
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("export request")
            #endif

            var export = try await store.api.send(Route<Export>("exports", "POST", request))
            while export.state == "working" {
                progress = export.progress ?? 0
                try await Task.sleep(for: .seconds(1))
                export = try await store.api.send(Route<Export>("exports/\(export.id)"))
            }
            guard export.state == "ready" else { throw APIError(export.problem ?? "failed") }
            file = try await store.api.export(export.id)
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("export ready")
            #endif

        }
    }
}
struct FilesPicker: UIViewControllerRepresentable {
    let file: URL
    func makeUIViewController(context: Context) -> UIDocumentPickerViewController {
        UIDocumentPickerViewController(forExporting: [file], asCopy: true)
    }
    func updateUIViewController(_ controller: UIDocumentPickerViewController, context: Context) {}
}
