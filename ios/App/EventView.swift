import ImageIO
import SwiftUI

struct EventSelection: Identifiable {
    let event: Event
    let rows: [Event]
    var preview: UIImage?
    var boxBounds: CGRect?
    var id: String { event.id }
}

struct EventView: View {
    @Environment(Store.self) private var store
    @Environment(\.dismiss) private var dismiss
    @Environment(\.displayScale) private var scale
    @Environment(\.dynamicTypeSize) private var type
    @State private var event: Event
    @State private var source: [Event]
    @State private var day: [Event] = []
    @State private var preview: UIImage?
    @State private var scrubPreview: UIImage?
    @State private var clipFrames: [(time: Date, image: CGImage)] = []
    @State private var focus: CGRect?
    @State private var stream = VideoStream()
    @State private var range: Span
    @State private var dragging: Date?
    @State private var playing = true
    @State private var finished = false
    @State private var export = false
    @State private var draft: String?
    @FocusState private var editingNote: Bool
    @State private var confirmDelete = false
    @State private var saving = false

    init(selection: EventSelection) {
        _event = State(initialValue: selection.event)
        _source = State(initialValue: selection.rows)
        let cached = Frames.anyCachedEventMemory(token: Store.shared.api.token, id: selection.event.id)
        _preview = State(initialValue: selection.preview ?? cached.map { UIImage(cgImage: $0.image) })
        _focus = State(initialValue: selection.boxBounds ?? cached?.boxBounds)
        _range = State(initialValue: Self.span(selection.event))
        let sameDay = selection.rows.filter {
            Calendar.current.isDate($0.startedAt, inSameDayAs: selection.event.startedAt)
        }
        _day = State(initialValue: sameDay)
    }

    static func span(_ item: Event, now: Date = .now) -> Span {
        Span(from: item.startedAt.addingTimeInterval(-3), to: item.endedAt?.addingTimeInterval(3) ?? now)
    }

    private var camera: Camera? { store.camera(event.cameraId) }
    private var name: String { camera?.title ?? event.cameraId }
    private var recorded: Bool { event.hasRecording != false }
    private var position: Date { dragging ?? (finished ? range.to : stream.time ?? range.from) }

    var body: some View {
        let activePreview = dragging != nil ? (scrubPreview ?? preview) : preview
        let showScrubCover = dragging != nil && scrubPreview != nil
        PlayerFrame(
            id: event.id, title: name, camera: camera, preview: activePreview,
            main: recorded ? stream : nil, step: step, prefix: "event", focus: focus,
            scrubCover: showScrubCover
        ) {
            EmptyView()
        } transport: { full, expand in
            if recorded || full {
                HStack(spacing: 4) {
                    if recorded {
                        PlayerButton(
                            playing ? L.pause : L.play,
                            finished ? "arrow.counterclockwise" : playing ? "pause.fill" : "play.fill", "event.play"
                        ) {
                            if playing {
                                stream.pause()
                                playing = false
                            } else {
                                play(from: finished ? range.from : position)
                            }
                        }.frame(width: 44)
                        scrub
                    } else {
                        Spacer()
                    }
                    expand.frame(width: 44)
                }
                .padding(.horizontal, 6).padding(.vertical, 5)
            }
        } details: {
            ScrollView {
                VStack(alignment: .leading, spacing: 10) {
                    Text(L.label(event.label)).font(.title.weight(.semibold)).accessibilityAddTraits(.isHeader)
                    Text(Self.timestamp(event.startedAt))
                        .font(.subheadline).foregroundStyle(.secondary)
                    note
                    actions
                    related
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.horizontal, Iris.inset).padding(.top, 8)
            }.scrollDismissesKeyboard(.interactively)
        }
        .task(id: event.id) { await load() }
        .task(id: event.id) { await loadDay() }
        .task(id: event.id) {
            if event.reviewed != true { await update(EventEdit(reviewed: true)) }
        }
        .onChange(of: stream.time) { _, time in
            if playing, let time, time >= range.to { finish() }
        }
        .onChange(of: stream.state) { _, state in
            if playing && (state == .ended || state == .offline) { finish() }
        }
        .onDisappear { stream.stop() }
        .sheet(isPresented: $export) { ExportView(camera: event.cameraId, span: range).modifier(Feedback()) }
        .confirmationDialog(L.deleteEvent, isPresented: $confirmDelete) {
            Button(L.deleteEvent, role: .destructive) {
                let id = event.id
                Task {
                    await store.perform {
                        _ = try await store.api.send(.delete("events/\(id)"))
                        store.revision += 1
                        store.eventsRevision += 1
                        if id == event.id { dismiss() }
                    }
                }
            }
        }
    }

    private static func timestamp(_ date: Date) -> String {
        let formatter = DateFormatter()
        formatter.doesRelativeDateFormatting = true
        formatter.dateStyle = .medium
        formatter.timeStyle = .short
        return formatter.string(from: date)
    }

    private var scrub: some View {
        GeometryReader { proxy in
            let width = max(1, proxy.size.width)
            let fraction = range.fraction(position)
            ZStack(alignment: .leading) {
                Capsule().fill(.white.opacity(0.28)).frame(height: 3)
                Capsule().fill(.white).frame(width: width * fraction, height: 3)
                Capsule().fill(.white).frame(width: 2, height: 13)
                    .offset(x: range.fraction(event.startedAt) * width - 1)
                Circle().fill(Iris.orange).frame(width: 12, height: 12).offset(x: fraction * (width - 12))
            }.frame(height: 44).contentShape(.rect)
                .gesture(
                    DragGesture(minimumDistance: 0).onChanged { value in
                        if dragging == nil {
                            playing = false
                            stream.pause()
                        }
                        let target = range.at(min(1, max(0, value.location.x / width)))
                        dragging = target
                        finished = false
                        updateScrubPreview(at: target)
                    }.onEnded { _ in
                        let target = position
                        dragging = nil
                        scrubPreview = nil
                        play(from: target)
                    })
        }.frame(height: 44)
            .task(id: dragging != nil) {
                // Use cached 2s strip thumbnails for instant 0 ms scrubbing. Only fall back
                // to a throttled keyframe still when no strip frame is near the finger yet.
                var lastStill: Date?
                var lastRequestTime = 0.0
                while let target = dragging, !Task.isCancelled {
                    let hasNearStrip = updateScrubPreview(at: target)
                    let now = CACurrentMediaTime()
                    if !hasNearStrip && target != lastStill && now - lastRequestTime >= 0.55 {
                        stream.still(store.api, camera: event.cameraId, at: target)
                        lastStill = target
                        lastRequestTime = now
                    }
                    do { try await Task.sleep(for: .milliseconds(80)) } catch { return }
                }
            }
            .accessibilityElement().accessibilityLabel(L.scrub).accessibilityIdentifier("event.scrub")
            .accessibilityValue(range.fraction(position).formatted(.percent.precision(.fractionLength(0))))
            .accessibilityAdjustableAction { direction in
                play(
                    from: max(range.from, min(range.to, position.addingTimeInterval(direction == .increment ? 1 : -1))))
            }
    }

    @ViewBuilder private var note: some View {
        if draft != nil {
            HStack {
                TextField(
                    L.eventNote, text: Binding(get: { draft ?? "" }, set: { draft = $0 }),
                    prompt: Iris.prompt(L.eventNote), axis: .vertical
                )
                .lineLimit(1...6).focused($editingNote).accessibilityIdentifier("event.note")
                .onAppear { editingNote = true }
                Button(L.save) {
                    editingNote = false
                    edit(EventEdit(note: draft))
                }.disabled(saving || (draft?.unicodeScalars.count ?? 0) > 1000).accessibilityIdentifier("event.save")
            }.padding(.vertical, 10)
        } else if let note = event.note, !note.isEmpty {
            Button {
                draft = note
            } label: {
                Text(note).multilineTextAlignment(.leading).frame(maxWidth: .infinity, alignment: .leading)
            }.buttonStyle(.plain).accessibilityIdentifier("event.savedNote")
        }
    }

    private var actions: some View {
        HStack(spacing: 0) {
            PlayerButton(
                event.starred == true ? L.unstar : L.star,
                event.starred == true ? "star.fill" : "star", "event.star"
            ) {
                edit(EventEdit(starred: event.starred != true))
            }.disabled(saving)
            PlayerButton(L.export, "square.and.arrow.up", "event.export") { export = true }.disabled(!recorded)
            PlayerButton(L.showInTimeline, Iris.timelineIcon, "event.timeline") {
                store.recordingsCamera = event.cameraId
                store.recordingsTime = event.startedAt
                dismiss()
            }.disabled(!recorded)
            Menu {
                Button(L.eventNote, systemImage: "square.and.pencil") {
                    draft = event.note ?? ""
                }.accessibilityIdentifier("event.addNote")
                if event.reviewed == true {
                    Button(L.markNew, systemImage: "circle") { edit(EventEdit(reviewed: false)) }
                        .accessibilityIdentifier("event.review")
                }
                if store.controls {
                    Button(L.deleteEvent, systemImage: "trash", role: .destructive) { confirmDelete = true }
                        .accessibilityIdentifier("event.delete")
                }
            } label: {
                PlayerIcon(icon: "ellipsis")
            }
            .accessibilityLabel(L.more).accessibilityIdentifier("event.more")
        }.padding(.vertical, 4)
    }

    @ViewBuilder private var related: some View {
        let others = day.filter { $0.id != event.id }
        if !others.isEmpty {
            Text(L.sameDay).font(.headline).accessibilityAddTraits(.isHeader).padding(.top, 8)
            LazyVGrid(
                columns: Array(repeating: GridItem(.flexible(), spacing: 12), count: type.isAccessibilitySize ? 1 : 2),
                alignment: .leading, spacing: 18
            ) {
                ForEach(others) { item in
                    EventLink(item: item, widthHint: 160) { picture in
                        source = day
                        select(item, picture: picture)
                    } content: { photo in
                        VStack(alignment: .leading, spacing: 6) {
                            photo.clipShape(.rect(cornerRadius: Iris.radius))
                            Text(L.label(item.label)).font(.subheadline.weight(.semibold))
                            Text(item.startedAt, format: .dateTime.hour().minute()).font(.subheadline).foregroundStyle(
                                .secondary)
                        }
                    }
                }
            }
        }
    }

    private func play(from date: Date) {
        finished = false
        playing = true
        stream.play(store.api, camera: event.cameraId, from: date)
    }

    private func finish() {
        stream.pause()
        playing = false
        finished = true
    }

    @discardableResult
    private func updateScrubPreview(at target: Date) -> Bool {
        if let best = nearestClipFrame(at: target) {
            scrubPreview = UIImage(cgImage: best)
            return true
        }
        if let near = Strips.shared.nearest(event.cameraId, target),
            abs(near.time.timeIntervalSince(target)) <= max(6.0, range.duration * 0.4)
        {
            scrubPreview = UIImage(cgImage: near.image)
            return true
        }
        return false
    }

    private func nearestClipFrame(at target: Date) -> CGImage? {
        guard !clipFrames.isEmpty else { return nil }
        var low = 0
        var high = clipFrames.count
        while low < high {
            let mid = (low + high) >> 1
            if clipFrames[mid].time < target { low = mid + 1 } else { high = mid }
        }
        let chosen: Int
        if low == 0 {
            chosen = 0
        } else if low == clipFrames.count {
            chosen = clipFrames.count - 1
        } else {
            let before = abs(clipFrames[low - 1].time.timeIntervalSince(target))
            let after = abs(clipFrames[low].time.timeIntervalSince(target))
            chosen = before <= after ? low - 1 : low
        }
        guard abs(clipFrames[chosen].time.timeIntervalSince(target)) <= max(6.0, range.duration * 0.4) else {
            return nil
        }
        return clipFrames[chosen].image
    }

    /// Loads ONLY the exact event clip span (~5-10 frames, ~30 KB at width=320) instead of
    /// full 60-second aligned blocks so EventView scrubbing is instant without wasting bandwidth.
    private func loadClipStrip(api: API, camera: String, span: Span) async {
        guard camera.isIdentifier, span.duration >= 1 else { return }
        let every = max(2, Int(ceil(span.duration / 15.0)))
        var query = Span(from: span.from.addingTimeInterval(-2), to: span.to.addingTimeInterval(2)).query + [
            URLQueryItem(name: "every", value: String(every)),
        ]
        let constrained = LinkQuality.shared.isConstrained
        let decodeWidth = constrained ? 240 : 320
        if constrained {
            query.append(.init(name: "width", value: String(decodeWidth)))
        }
        guard let req = try? api.request(api.url("cameras/\(camera)/recording/strip", query)),
            let (data, _) = try? await api.data(req), !Task.isCancelled
        else { return }
        let decoded = await Task.detached(priority: .utility) {
            var parser = StreamParser()
            var out: [(time: Date, image: CGImage)] = []
            _ = try? parser.feed(data) { record in
                guard record.kind == StreamRecordKind.jpeg.rawValue,
                    let source = CGImageSourceCreateWithData(record.payload as CFData, nil)
                else { return }
                let opts: [CFString: Any] = [
                    kCGImageSourceCreateThumbnailFromImageAlways: true,
                    kCGImageSourceShouldCacheImmediately: true,
                    kCGImageSourceThumbnailMaxPixelSize: decodeWidth,
                ]
                if let cg = CGImageSourceCreateThumbnailAtIndex(source, 0, opts as CFDictionary) {
                    out.append((Date(timeIntervalSince1970: Double(record.timestampUs) / 1e6), cg))
                }
            }
            out.sort { $0.time < $1.time }
            return out
        }.value
        guard !Task.isCancelled, event.cameraId == camera, !decoded.isEmpty else { return }
        clipFrames = decoded
    }

    private func waitForVideoOrTimeout() async {
        guard recorded else { return }
        for _ in 0..<24 {
            if stream.hasPicture || stream.state == .offline || stream.state == .ended || Task.isCancelled { return }
            try? await Task.sleep(for: .milliseconds(50))
        }
    }

    private func load() async {
        let item = event
        if recorded { play(from: range.from) }
        // When opened without a cached preview (e.g. from a notification), fetch the
        // detection still first so the user sees it immediately instead of waiting on strips.
        if preview == nil {
            if let photo = try? await Frames.event(
                store.api, id: item.id, label: item.label, points: 800, scale: scale,
                background: false
            ), !Task.isCancelled, event.id == item.id {
                focus = photo.boxBounds
                preview = UIImage(cgImage: photo.image)
            }
            guard !Task.isCancelled, event.id == item.id else { return }
        }
        // Keep the slow downlink dedicated to the event video until its first frame appears.
        await waitForVideoOrTimeout()
        guard !Task.isCancelled, event.id == item.id else { return }
        if recorded {
            await loadClipStrip(api: store.api, camera: item.cameraId, span: range)
            guard !Task.isCancelled, event.id == item.id else { return }
        }
        // On fast links, optionally upgrade a card-sized preview to a tagged hero still.
        if !LinkQuality.shared.isConstrained {
            if let photo = try? await Frames.event(
                store.api, id: item.id, label: item.label, points: 800, scale: scale,
                background: true
            ), !Task.isCancelled, event.id == item.id {
                focus = photo.boxBounds
                preview = UIImage(cgImage: photo.image)
            }
        }
    }

    private func loadDay() async {
        await waitForVideoOrTimeout()
        guard !Task.isCancelled else { return }
        guard let interval = Calendar.current.dateInterval(of: .day, for: event.startedAt) else { return }
        let query = Span(from: interval.start, to: interval.end).query + [URLQueryItem(name: "limit", value: "200")]
        if let page = try? await store.api.send(Route<EventPage>("events", query: query)), !Task.isCancelled {
            day = page.events.filter { interval.contains($0.startedAt) }
        }
    }

    private func step(_ delta: Int) {
        guard let index = source.firstIndex(where: { $0.id == event.id }), source.indices.contains(index + delta) else {
            return
        }
        select(source[index + delta], picture: nil)
    }

    private func select(_ item: Event, picture: DetectionPicture?) {
        stream.stop()
        stream = VideoStream()
        saving = false
        draft = nil
        dragging = nil
        scrubPreview = nil
        clipFrames = []
        let cached = picture ?? Frames.anyCachedEventMemory(token: store.api.token, id: item.id)
        preview = cached.map { UIImage(cgImage: $0.image) }
        focus = cached?.boxBounds
        finished = false
        playing = item.hasRecording != false
        if !Calendar.current.isDate(item.startedAt, inSameDayAs: event.startedAt) {
            day = source.filter { Calendar.current.isDate($0.startedAt, inSameDayAs: item.startedAt) }
        }
        range = Self.span(item)
        event = item
    }

    private func edit(_ patch: EventEdit) {
        Task { await update(patch) }
    }

    private func update(_ patch: EventEdit) async {
        let id = event.id
        saving = true
        defer { if event.id == id { saving = false } }
        await store.perform {
            let result = try await store.api.send(Route<Event>("events/\(id)", "PATCH", patch))
            guard id == event.id else { return }
            event = result
            if let i = source.firstIndex(where: { $0.id == id }) { source[i] = result }
            if let i = day.firstIndex(where: { $0.id == id }) { day[i] = result }
            if patch.note != nil { draft = nil }
            store.recordEventUpdate(result, preserveUserFlags: false)
            store.revision += 1
        }
    }
}
