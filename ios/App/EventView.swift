import SwiftUI

struct EventSelection: Identifiable {
    let event: Event
    let rows: [Event]
    var preview: UIImage?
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
        _preview = State(initialValue: selection.preview)
        _range = State(initialValue: Self.span(selection.event))
    }

    static func span(_ item: Event, now: Date = .now) -> Span {
        Span(from: item.startedAt.addingTimeInterval(-3), to: item.endedAt?.addingTimeInterval(3) ?? now)
    }

    private var camera: Camera? { store.camera(event.cameraId) }
    private var name: String { camera?.title ?? event.cameraId }
    private var recorded: Bool { event.hasRecording != false }
    private var position: Date { dragging ?? (finished ? range.to : stream.time ?? range.from) }

    var body: some View {
        PlayerFrame(
            id: event.id, title: name, camera: camera, preview: preview,
            main: recorded ? stream : nil, step: step, prefix: "event", focus: focus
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
                    }.onEnded { _ in
                        let target = position
                        dragging = nil
                        play(from: target)
                    })
        }.frame(height: 44)
            .task(id: dragging != nil) {
                // Sample the most recent finger position, without queuing every touch
                // or waiting for movement to stop before requesting a preview.
                var last: Date?
                while let target = dragging, !Task.isCancelled {
                    if target != last {
                        stream.still(store.api, camera: event.cameraId, at: target)
                        last = target
                    }
                    do { try await Task.sleep(for: .milliseconds(120)) } catch { return }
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
                    EventLink(item: item) { image in
                        source = day
                        select(item, image: image)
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

    private func load() async {
        let item = event
        if recorded { play(from: range.from) }
        if let photo = try? await Frames.event(store.api, id: item.id, label: item.label, points: 800, scale: scale),
            !Task.isCancelled, event.id == item.id
        {
            focus = photo.boxBounds
            preview = UIImage(cgImage: photo.image)
        }
    }

    private func loadDay() async {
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
        select(source[index + delta], image: nil)
    }

    private func select(_ item: Event, image: UIImage?) {
        stream.stop()
        stream = VideoStream()
        saving = false
        draft = nil
        dragging = nil
        preview = image
        focus = nil
        finished = false
        playing = item.hasRecording != false
        if !Calendar.current.isDate(item.startedAt, inSameDayAs: event.startedAt) { day = [] }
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
            store.revision += 1
        }
    }
}
