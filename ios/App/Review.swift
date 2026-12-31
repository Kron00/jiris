import AVKit
import SwiftUI

@MainActor @Observable final class ReviewPlayers {
    var players: [String: AVPlayer] = [:]
    var unavailable = Set<String>()
    var playing = false
    var position = 0.0
    var scrubbing = false
    var rows: [Timeline] = []
    var seeking = false
    private var revision = UUID()
    func stop() {
        revision = UUID()
        playing = false
        seeking = false
        for player in players.values {
            player.pause()
            player.replaceCurrentItem(with: nil)
        }
        players.removeAll()
    }
    func load(_ api: API, ids: [String], span: Span) async throws {
        stop()
        rows = []
        unavailable = []
        guard !ids.isEmpty else { return }
        let id = revision
        let query = span.query + ids.map { URLQueryItem(name: "camera", value: $0) }
        let result = try await api.send(Route<[Timeline]>("timeline", query: query))
        guard id == revision, !Task.isCancelled else { return }
        rows = result
        for camera in ids {
            let media = try await MediaTokens.shared.url(
                api: api, path: "cameras/\(camera)/recording/index.m3u8", query: span.query)
            guard id == revision, !Task.isCancelled else { return }
            let player = AVPlayer(url: media.url)
            player.isMuted = true
            player.automaticallyWaitsToMinimizeStalling = false
            players[camera] = player
        }
        await seek(span, play: true)
    }
    func pause() {
        playing = false
        players.values.forEach { $0.pause() }
    }
    func seek(_ span: Span, play: Bool) async {
        let id = UUID()
        revision = id
        pause()
        seeking = true
        let at = CMTime(seconds: span.duration * position, preferredTimescale: 600)
        for _ in 0..<150 {
            guard revision == id, !Task.isCancelled else { return }
            if !players.values.contains(where: { $0.status == .unknown || $0.currentItem?.status == .unknown }) {
                break
            }
            try? await Task.sleep(for: .milliseconds(80))
        }
        for (camera, player) in players {
            guard player.status == .readyToPlay, player.currentItem?.status == .readyToPlay else {
                unavailable.insert(camera)
                continue
            }
            unavailable.remove(camera)
            _ = await player.seek(to: at, toleranceBefore: .zero, toleranceAfter: .zero)
            guard id == revision, !Task.isCancelled else { return }
        }
        seeking = false
        if play {
            let start = CMClockGetTime(CMClockGetHostTimeClock()) + CMTime(seconds: 0.2, preferredTimescale: 600)
            for player in players.values
            where player.status == .readyToPlay && player.currentItem?.status == .readyToPlay {
                player.setRate(1, time: at, atHostTime: start)
                playing = true
            }
        }
    }
    func tick(_ span: Span) {
        guard playing, !scrubbing, !seeking,
            let time = players.values.first(where: { $0.status == .readyToPlay })?.currentTime().seconds,
            time.isFinite
        else { return }
        position = span.fraction(span.from.addingTimeInterval(time))
        if position >= 0.9999 { pause() }
    }
}
struct Review: View {
    @Environment(Store.self) var store
    @Environment(\.scenePhase) var phase
    @State private var model = ReviewPlayers()
    @State private var ids: [String] = []
    @State private var end = Date.now
    @State private var preview: UIImage?
    @State private var exporting = false
    @State private var exportCamera = ""
    @State private var spanSeconds = 600
    private var span: Span { Span(from: end.addingTimeInterval(-Double(spanSeconds)), to: end) }
    struct Load: Equatable {
        let ids: [String]
        let span: Span
        let active: Bool
    }
    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(spacing: 16) {
                    LazyVGrid(
                        columns: Array(repeating: GridItem(.flexible(), spacing: 4), count: ids.count > 1 ? 2 : 1),
                        spacing: 4
                    ) {
                        ForEach(ids, id: \.self) { id in
                            Color.black.aspectRatio(16 / 9, contentMode: .fit)
                                .overlay {
                                    if model.scrubbing, id == ids.first, let preview {
                                        Image(uiImage: preview).resizable().scaledToFit()
                                    } else if model.unavailable.contains(id) {
                                        Label(L.badStream, systemImage: "video.slash").foregroundStyle(.white)
                                    } else if let player = model.players[id] {
                                        ReviewSurface(player: player)
                                    } else {
                                        ProgressView().tint(.white)
                                    }
                                }
                                .overlay(alignment: .bottomLeading) {
                                    MediaCaption(name: store.camera(id)?.title ?? id)
                                }.clipped()
                        }
                    }
                    VStack(spacing: 16) {
                        ViewThatFits(in: .horizontal) {
                            HStack {
                                DatePicker(L.end, selection: $end, in: ...Date.now).labelsHidden()
                                Spacer(minLength: 4)
                                cameraMenu
                            }
                            VStack {
                                DatePicker(L.end, selection: $end, in: ...Date.now).labelsHidden()
                                cameraMenu
                            }
                        }
                        transport
                        Picker(L.window, selection: $spanSeconds) {
                            Text(L.tenMinutes).tag(600)
                            Text(L.hour).tag(3600)
                            Text(L.day).tag(86400)
                        }.pickerStyle(.segmented)
                        HStack(spacing: 16) {
                            Label(L.recorded, systemImage: "rectangle.fill")
                            Label(L.events, systemImage: "circle.fill")
                                .foregroundStyle(Iris.accent)
                        }.font(.caption).foregroundStyle(.secondary)
                    }
                    .padding(18)
                    .background(Color(.secondarySystemGroupedBackground), in: .rect(cornerRadius: 28))
                    .padding(.horizontal, 12)
                }.padding(.vertical, 10)
            }
            .overlay {
                if store.cameras.isEmpty {
                    Iris.canvas.overlay { EmptyScene(title: L.noCameras, symbol: "video.slash") }
                }
            }
            .background(Iris.canvas)
            .irisTitle(L.review)
            .toolbar {
                Button(L.goNow, systemImage: "clock.arrow.circlepath") {
                    end = .now
                    model.position = 0.97
                }
            }
            .toolbar {
                Menu(L.export, systemImage: "square.and.arrow.up") {
                    ForEach(ids, id: \.self) { id in
                        Button(store.camera(id)?.title ?? id) {
                            exportCamera = id
                            exporting = true
                        }
                    }
                }.disabled(ids.isEmpty)
            }
            .onChange(of: store.cameras.map(\.id), initial: true) { _, cameras in
                ids = ids.filter(cameras.contains)
                if ids.isEmpty, let first = cameras.first { ids = [first] }
            }
            .task(id: Load(ids: ids, span: span, active: store.tab == 2 && phase == .active)) {
                guard store.tab == 2, phase == .active else {
                    model.stop()
                    return
                }
                await store.perform { try await model.load(store.api, ids: ids, span: span) }
                while !Task.isCancelled {
                    model.tick(span)
                    try? await Task.sleep(for: .milliseconds(250))
                }
            }
            .task(id: model.scrubbing ? span.at(model.position) : nil) {
                guard model.scrubbing, let camera = ids.first else {
                    preview = nil
                    return
                }
                let at = span.at(model.position)
                do {
                    try await Task.sleep(for: .milliseconds(65))
                    let next = try await Frames.snapshot(store.api, id: camera, width: 720, at: at)
                    try Task.checkCancellation()
                    preview = next
                } catch { if !Task.isCancelled { preview = nil } }
            }
            .onDisappear { model.stop() }
            .sheet(isPresented: $exporting) {
                ExportView(camera: exportCamera, span: Span(from: span.at(min(model.position, 0.99)), to: span.to))
                    .modifier(Feedback())
            }
        }
    }
    var cameraMenu: some View {
        Menu(L.cameras, systemImage: "rectangle.on.rectangle") {
            ForEach(store.cameras) { camera in
                Toggle(
                    camera.title,
                    isOn: Binding(
                        get: { ids.contains(camera.id) },
                        set: { value in
                            if value {
                                ids.append(camera.id)
                            } else if ids.count > 1 {
                                ids.removeAll { $0 == camera.id }
                            }
                        }))
            }
        }.labelStyle(.iconOnly).buttonStyle(.bordered)

    }
    var transport: some View {
        @Bindable var model = model
        return VStack {
            Text(span.at(model.position), format: .dateTime.hour().minute().second()).font(
                .largeTitle.weight(.semibold).monospacedDigit()
            )
            .lineLimit(1).minimumScaleFactor(0.55)
            ForEach(model.rows, id: \.cameraId) { row in
                VStack(alignment: .leading, spacing: 6) {
                    if model.rows.count > 1 {
                        Text(store.camera(row.cameraId)?.title ?? row.cameraId).font(.caption.bold())
                    }
                    TimelineStrip(row: row, span: span, position: model.position)
                        .frame(height: 36)
                        .overlay {
                            GeometryReader { proxy in
                                Color.clear.contentShape(.rect).onTapGesture { point in
                                    model.position = min(1, max(0, point.x / proxy.size.width))
                                    Task { await model.seek(span, play: true) }
                                }
                            }
                        }
                }
            }

            Slider(value: $model.position, in: 0...1) {
                Text(L.scrub)
            } onEditingChanged: { changing in
                model.scrubbing = changing
                if changing { model.pause() } else { Task { await model.seek(span, play: true) } }
            }
            HStack(spacing: 36) {
                Button(L.previousWindow, systemImage: "backward.end") {
                    end = span.from
                    model.position = 0
                }
                Button(model.playing ? L.pause : L.play, systemImage: model.playing ? "pause.fill" : "play.fill") {
                    if model.playing { model.pause() } else { Task { await model.seek(span, play: true) } }
                }.accessibilityIdentifier(model.playing ? "review.playing" : "review.paused")
                    .buttonStyle(TransportButton(primary: true))
                let next = Timeline.next(model.rows, after: span.at(model.position))
                Button(L.nextEvent, systemImage: "forward.end") {
                    if let next {
                        model.position = span.fraction(next)
                        Task { await model.seek(span, play: true) }
                    }
                }.disabled(next == nil)
            }.font(.title2.weight(.semibold)).labelStyle(.iconOnly).buttonStyle(TransportButton())
        }
    }
}

private struct TransportButton: ButtonStyle {
    var primary = false
    @Environment(\.isEnabled) private var enabled
    @Environment(\.colorScheme) private var scheme

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .dynamicTypeSize(...DynamicTypeSize.xxLarge)
            .frame(width: 56, height: 56)
            .foregroundStyle(primary ? (scheme == .dark ? Color.black : .white) : Color.primary)
            .background(primary ? Iris.accent : .clear, in: .circle)
            .contentShape(.circle)
            .opacity(!enabled ? 0.33 : configuration.isPressed ? 0.65 : 1)
    }
}

struct ReviewSurface: UIViewRepresentable {
    let player: AVPlayer
    final class Screen: UIView { override class var layerClass: AnyClass { AVPlayerLayer.self } }
    func makeUIView(context: Context) -> Screen { Screen() }
    func updateUIView(_ view: Screen, context: Context) {
        guard let layer = view.layer as? AVPlayerLayer, layer.player !== player else { return }
        layer.player = player
        #if JIRIS_METRICS && targetEnvironment(simulator)
            Task { @MainActor [weak layer] in
                for _ in 0..<400 {
                    guard let layer else { return }
                    if layer.isReadyForDisplay {
                        Diagnostics.mark("timeline picture")
                        return
                    }
                    try? await Task.sleep(for: .milliseconds(50))
                }
            }
        #endif
    }
}
struct TimelineStrip: View {
    let row: Timeline
    let span: Span
    let position: Double
    var body: some View {
        Canvas { context, size in
            for tick in 0...48 {
                let height: CGFloat = tick.isMultiple(of: 8) ? 12 : tick.isMultiple(of: 4) ? 8 : 5
                let rect = CGRect(x: size.width * CGFloat(tick) / 48, y: 13 - height, width: 1, height: height)
                context.fill(Path(rect), with: .color(.secondary.opacity(0.48)))
            }
            for range in row.recorded ?? [] {
                let x = span.fraction(range.from)
                context.fill(
                    Path(
                        CGRect(
                            x: x * size.width, y: 19, width: max(0, span.fraction(range.to) - x) * size.width,
                            height: 8)), with: .color(.secondary.opacity(0.44)))
            }
            for mark in row.events ?? [] {
                let x = span.fraction(mark.from)
                context.fill(
                    Path(ellipseIn: CGRect(x: x * size.width - 5, y: 18, width: 10, height: 10)),
                    with: .color(Iris.orange))
            }
            context.fill(
                Path(CGRect(x: position * size.width - 1, y: 0, width: 2, height: size.height)),
                with: .color(Iris.accent))
        }.accessibilityLabel(L.recorded)
    }
}
struct ExportView: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    let camera: String
    @State private var start: Date
    @State private var end: Date
    @State private var file: URL?
    @State private var busy = false
    @State private var progress = 0.0
    @State private var showPicker = false
    @State private var job: Task<Void, Never>?
    init(camera: String, span: Span) {
        self.camera = camera
        _start = State(initialValue: span.from)
        _end = State(initialValue: span.to)
    }
    var body: some View {
        NavigationStack {
            Form {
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
                        .sheet(isPresented: $showPicker) { FilesPicker(file: file) }
                } else {
                    DatePicker(L.start, selection: $start)
                    DatePicker(L.end, selection: $end)
                    if busy { ProgressView(value: progress) }
                    Button(L.export) { job = Task { await makeFile() } }.disabled(start >= end || busy)
                }
            }.irisList().navigationTitle(L.export).toolbar { Button(L.done) { dismiss() } }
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
