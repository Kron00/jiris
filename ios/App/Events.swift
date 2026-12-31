import AVFoundation
import SwiftUI

struct EventFilter: Equatable {
    var camera = ""
    var label = ""
    var zone = ""
    var starred = false
    var unreviewed = false
    var query: [URLQueryItem] {
        var items = [URLQueryItem(name: "limit", value: "50")]
        for (key, value) in [("camera", camera), ("label", label), ("zone", zone)] where !value.isEmpty {
            items.append(.init(name: key, value: value))
        }
        if starred { items.append(.init(name: "starred", value: "true")) }
        if unreviewed { items.append(.init(name: "reviewed", value: "false")) }
        return items
    }
}
struct EventsView: View {
    @Environment(Store.self) var store
    @State private var filter = EventFilter()
    @State private var rows: [Event] = []
    @State private var next: String?
    @State private var filtering = false
    @State private var loaded = false
    @State private var failure: String?
    @Environment(\.dynamicTypeSize) var type
    @Environment(\.horizontalSizeClass) var width

    func time(_ event: Event) -> some View {
        Text(
            event.startedAt,
            format: Calendar.current.isDateInToday(event.startedAt)
                ? .dateTime.hour().minute() : .dateTime.month(.abbreviated).day().hour().minute()
        )
        .font(.caption.monospacedDigit()).foregroundStyle(.secondary)
    }

    var body: some View {
        NavigationStack {
            List {
                ForEach(rows) { event in
                    Button {
                        store.selectedEvent = event
                    } label: {
                        let wide = width == .regular
                        let layout =
                            type.isAccessibilitySize
                            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 12))
                            : AnyLayout(HStackLayout(spacing: 14))
                        layout {
                            EventPhoto(event: event)
                                .frame(width: type.isAccessibilitySize ? nil : wide ? 190 : 148)
                                .clipShape(.rect(cornerRadius: Iris.radius))
                            VStack(alignment: .leading, spacing: 6) {
                                ViewThatFits(in: .horizontal) {
                                    HStack(alignment: .firstTextBaseline) {
                                        Text(L.label(event.label)).font(.headline).fixedSize()
                                        Spacer(minLength: 4)
                                        time(event).fixedSize()
                                    }
                                    VStack(alignment: .leading, spacing: 5) {
                                        Text(L.label(event.label)).font(.headline)
                                        time(event)
                                    }
                                }
                                HStack(spacing: 6) {
                                    Text(store.camera(event.cameraId)?.title ?? event.cameraId)
                                        .font(.subheadline).foregroundStyle(.secondary)
                                    Spacer(minLength: 0)
                                    if event.starred == true {
                                        Image(systemName: "star.fill").foregroundStyle(Iris.accent).font(.caption)
                                            .accessibilityLabel(L.starred)
                                    }
                                    if event.reviewed != true {
                                        Circle().fill(Iris.orange).frame(width: 8, height: 8)
                                            .accessibilityLabel(L.unreviewed)
                                    }
                                }
                            }
                        }.contentShape(.rect)
                    }.buttonStyle(.plain).accessibilityIdentifier("event." + event.id)
                        .listRowSeparator(.hidden).listRowBackground(Color.clear)
                        .listRowInsets(EdgeInsets(top: 9, leading: 16, bottom: 9, trailing: 18))
                }
                if let next { Button(L.more) { Task { await load(cursor: next) } } }
            }
            .listStyle(.plain).irisList().irisTitle(L.events)
            .overlay {
                if rows.isEmpty {
                    if loaded {
                        EmptyScene(title: L.noEvents, symbol: "bell")
                    } else {
                        LoadingScene(failure: failure)
                    }
                }
            }
            .toolbar {
                Button(
                    L.filters,
                    systemImage: filter == EventFilter()
                        ? "line.3.horizontal.decrease.circle" : "line.3.horizontal.decrease.circle.fill"
                ) { filtering = true }
            }
            .sheet(isPresented: $filtering) {
                NavigationStack {
                    Form {
                        Picker(L.camera, selection: $filter.camera) {
                            Text(L.all).tag("")
                            ForEach(store.cameras) { Text($0.title).tag($0.id) }
                        }
                        Picker(L.activity, selection: $filter.label) {
                            Text(L.all).tag("")
                            ForEach(L.labels, id: \.self) { Text(L.label($0)).tag($0) }
                        }
                        TextField(iris: L.zone, text: $filter.zone)
                        Toggle(L.starred, isOn: $filter.starred)
                        Toggle(L.unreviewed, isOn: $filter.unreviewed)
                        Button(L.reset) { filter = EventFilter() }
                    }.irisList().navigationTitle(L.filters).toolbar { Button(L.done) { filtering = false } }
                }.presentationDetents([.medium, .large])
            }
            .onChange(of: store.eventsCamera, initial: true) {
                if let id = store.eventsCamera {
                    filter = EventFilter(camera: id)
                    store.eventsCamera = nil
                }
            }
            .task(id: filter.query + [.init(name: "revision", value: String(store.revision))]) { await load() }
            .refreshable { await load() }
        }
    }
    func load(cursor: String? = nil) async {
        if rows.isEmpty {
            loaded = false
            failure = nil
        }
        await store.perform {
            var query = filter.query
            if let cursor { query.append(.init(name: "cursor", value: cursor)) }
            let page = try await store.api.send(Route<EventPage>("events", query: query))
            try Task.checkCancellation()
            rows = cursor == nil ? page.events : rows + page.events
            loaded = true
            next = page.next
        }
        if !loaded && !Task.isCancelled { failure = store.notice }
    }
}
struct Thumbnail: View {
    @Environment(Store.self) var store
    let path: String
    @Environment(\.displayScale) var scale
    @State private var width = 0
    @State private var image: UIImage?
    var body: some View {
        Color.secondary.opacity(0.12).aspectRatio(16 / 9, contentMode: .fit)
            .overlay {
                if let image {
                    Image(uiImage: image).resizable().scaledToFill()
                } else {
                    Image(systemName: "photo")
                }
            }
            .clipped().accessibilityHidden(true)
            .onGeometryChange(for: Int.self) { [scale] proxy in
                Int(proxy.size.width * scale)
            } action: {
                width = $0
            }
            .task(id: path + String(width)) {
                guard width > 0 else { return }
                image = try? await Frames.thumbnail(store.api, path: path, width: width)
                #if JIRIS_METRICS && targetEnvironment(simulator)
                    if image != nil { Diagnostics.mark("event picture") }
                #endif

            }
    }
}
/// A detection belongs to one still. Never reuse the rectangle on frames of the recording.
struct EventPhoto: View {
    @Environment(Store.self) private var store
    @Environment(\.displayScale) private var scale
    let event: Event
    var recording: Span?
    @State private var width: CGFloat = 0
    @State private var picture: DetectionPicture?
    @State private var failed = false
    @State private var playing = false

    var body: some View {
        Group {
            if let recording, playing || failed || event.label == "motion" || (picture != nil && picture?.label == nil) {
                Clip(camera: event.cameraId, span: recording)
            } else {
                Color.black.overlay {
                    if let picture {
                        let still = Image(decorative: picture.image, scale: 1).resizable().scaledToFit()
                        if let label = picture.label {
                            still.accessibilityElement()
                                .accessibilityLabel(L.highlighted(
                                    label, camera: store.camera(event.cameraId)?.title ?? event.cameraId))
                        } else {
                            still
                        }
                    } else if failed {
                        Image(systemName: "photo").foregroundStyle(.secondary).accessibilityHidden(true)
                    } else {
                        ProgressView().tint(.white).accessibilityHidden(true)
                    }
                }
                .overlay(alignment: .bottomTrailing) {
                    if recording != nil {
                        Button(L.play, systemImage: "play.fill") { playing = true }
                            .labelStyle(.iconOnly).buttonStyle(.glass).controlSize(.large).tint(.white)
                            .padding(10)
                    }
                }
                .onGeometryChange(for: CGFloat.self) { $0.size.width.rounded(.up) } action: { width = $0 }
                .task(id: width) {
                    guard width > 0 else { return }
                    let result = try? await Frames.event(
                        store.api, id: event.id, label: event.label, points: width, scale: scale)
                    guard !Task.isCancelled else { return }
                    picture = result
                    failed = result == nil
                    #if JIRIS_METRICS && targetEnvironment(simulator)
                        if result != nil { Diagnostics.mark("event picture") }
                    #endif
                }
            }
        }
        .aspectRatio(16 / 9, contentMode: .fit)
    }
}

struct EventView: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    @State var event: Event
    @Environment(\.dynamicTypeSize) var type
    @State private var export = false
    @State private var draft: String?
    @FocusState private var editingNote: Bool
    @State private var confirmDelete = false
    var range: Span {
        Span(from: event.startedAt.addingTimeInterval(-3), to: event.endedAt?.addingTimeInterval(3) ?? .now)
    }
    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: 16) {
                    EventPhoto(event: event, recording: event.hasRecording == false ? nil : range)
                    VStack(alignment: .leading, spacing: 16) {
                        Text(store.camera(event.cameraId)?.title ?? event.cameraId).font(.title.bold())
                        Text(event.startedAt, format: .dateTime.day().month().year().hour().minute().second())
                            .font(.subheadline).foregroundStyle(.secondary)
                        if let zones = event.zones { Text(zones.joined(separator: ", ")) }
                        TextField(
                            L.eventNote,
                            text: Binding(
                                get: { draft ?? event.note ?? "" }, set: { draft = $0 }
                            ), prompt: Iris.prompt(L.eventNote), axis: .vertical
                        )
                        .lineLimit(1...6).padding(16)
                        .background(Color(.secondarySystemGroupedBackground), in: .rect(cornerRadius: Iris.radius))
                        .focused($editingNote).accessibilityIdentifier("event.note")
                        let actions =
                            type.isAccessibilitySize
                            ? AnyLayout(VStackLayout(alignment: .leading))
                            : AnyLayout(HStackLayout(spacing: 12))
                        actions {
                            Button(
                                event.starred == true ? L.unstar : L.star,
                                systemImage: event.starred == true ? "star.fill" : "star"
                            ) { edit(EventEdit(starred: event.starred != true)) }.accessibilityIdentifier(
                                "event.star")
                            Button(
                                event.reviewed == true ? L.markNew : L.markReviewed,
                                systemImage: event.reviewed == true ? "checkmark.circle.fill" : "checkmark.circle"
                            ) { edit(EventEdit(reviewed: event.reviewed != true)) }.accessibilityIdentifier(
                                "event.review")
                        }.controlSize(.large).buttonStyle(.bordered)
                        if event.hasRecording != false {
                            Button(L.export, systemImage: "square.and.arrow.up") { export = true }
                                .buttonStyle(PrimaryAction(forward: false))
                        }
                        if store.controls {
                            Button(L.deleteEvent, role: .destructive) { confirmDelete = true }
                                .accessibilityIdentifier("event.delete")
                                .confirmationDialog(L.deleteEvent, isPresented: $confirmDelete) {
                                    Button(L.deleteEvent, role: .destructive) {
                                        Task {
                                            await store.perform {
                                                _ = try await store.api.send(.delete("events/\(event.id)"))
                                                dismiss()
                                                store.revision += 1
                                            }
                                        }
                                    }
                                }
                        }
                    }.padding(.horizontal, 20).padding(.vertical, 8)
                }
            }
            .scrollDismissesKeyboard(.interactively)
            .background(Iris.canvas)
            .navigationTitle(L.label(event.label)).navigationBarTitleDisplayMode(.inline)
            .toolbar {
                if let draft, draft != (event.note ?? "") {
                    Button(L.save) {
                        editingNote = false
                        edit(EventEdit(note: draft))
                    }
                    .disabled(draft.unicodeScalars.count > 1000)
                    .accessibilityIdentifier("event.save")
                } else {
                    Button(L.done) { dismiss() }.accessibilityIdentifier("event.done")
                }
            }
            .sheet(isPresented: $export) { ExportView(camera: event.cameraId, span: range).modifier(Feedback()) }
            .task(id: store.revision) {
                if let updated = try? await store.api.send(Route<Event>("events/\(event.id)")) { event = updated }
            }
        }
    }
    func edit(_ patch: EventEdit) {
        Task {
            await store.perform {
                event = try await store.api.send(Route<Event>("events/\(event.id)", "PATCH", patch))
                if patch.note == draft { draft = nil }
                store.revision += 1
            }
        }
    }
}
struct Clip: View {
    @Environment(Store.self) var store
    let camera: String
    let span: Span
    @State private var stream = VideoStream()
    @State private var muted = true

    var body: some View {
        Color.black
            .overlay {
                VideoSurface(stream: stream).opacity(stream.hasPicture ? 1 : 0)
                if !stream.hasPicture {
                    if stream.state == .ended || stream.state == .offline {
                        Label(L.badStream, systemImage: "video.slash").foregroundStyle(.white)
                    } else {
                        ProgressView().tint(.white)
                    }
                }
            }
            .overlay(alignment: .bottomTrailing) {
                HStack(spacing: 8) {
                    Button(
                        muted ? L.listen : L.mute,
                        systemImage: muted ? "speaker.slash.fill" : "speaker.wave.2.fill"
                    ) {
                        muted.toggle()
                        if !muted {
                            try? AVAudioSession.sharedInstance().setCategory(.playback, mode: .moviePlayback)
                            try? AVAudioSession.sharedInstance().setActive(true)
                        }
                        stream.muted = muted
                    }
                    Button(
                        stream.state == .playing ? L.pause : L.play,
                        systemImage: stream.state == .playing ? "pause.fill" : "play.fill"
                    ) {
                        if stream.state == .playing {
                            stream.pause()
                        } else {
                            let start: Date
                            if let cur = stream.time, cur >= span.from, cur < span.to.addingTimeInterval(-0.5) {
                                start = cur
                            } else {
                                start = span.from
                            }
                            stream.play(store.api, camera: camera, from: start)
                        }
                    }
                }
                .labelStyle(.iconOnly).buttonStyle(.glass).controlSize(.regular).tint(.white).padding(10)
            }
            .task(id: camera) {
                stream.muted = muted
                stream.play(store.api, camera: camera, from: span.from)
            }
            .onChange(of: stream.time) { _, now in
                if stream.state == .playing, let now, now >= span.to {
                    stream.pause()
                }
            }
            .onDisappear {
                stream.stop()
            }
    }
}
