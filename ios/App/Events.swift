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
// One page scoped to this Home. Publish the list first so a tap during
// prefetch can use every image already decoded and load the rest normally.
struct EventPreview {
    struct Key: Equatable {
        let api: API
        let revision: Int
    }

    let key: Key
    let page: EventPage
    var pictures: [String: DetectionPicture] = [:]

    @MainActor static func load(
        _ key: Key, previous: Self?, points: CGFloat, scale: CGFloat, publish: (Self) -> Void
    ) async {
        var preview: Self
        if let previous, previous.key == key {
            preview = previous
        } else {
            let route = Route<EventPage>("events", query: EventFilter().query)
            guard let page = try? await key.api.send(route, background: true), !Task.isCancelled else { return }
            preview = Self(key: key, page: page)
            if let previous, previous.key.api == key.api {
                for event in page.events.prefix(3) { preview.pictures[event.id] = previous.pictures[event.id] }
            }
            publish(preview)
        }
        // One speculative transfer at a time. Deferring these to the
        // background service class leaves bandwidth for the wall.
        for event in preview.page.events.prefix(3) where preview.pictures[event.id] == nil {
            guard !Task.isCancelled else { return }
            if let picture = try? await Frames.event(
                key.api, id: event.id, label: event.label, points: points, scale: scale,
                showTag: false, background: true
            ), !Task.isCancelled {
                preview.pictures[event.id] = picture
                publish(preview)
            }
        }
    }
}

struct EventsView: View {
    let reselection: Int
    @State private var scroll = ScrollPosition()
    @Environment(Store.self) var store
    @State private var filter = EventFilter()
    @State private var rows: [Event] = []
    @State private var next: String?
    @State private var prepared: EventPreview?
    @State private var filtering = false
    @State private var loaded = false
    @State private var failure: String?
    @Environment(\.dynamicTypeSize) var type
    @Environment(\.verticalSizeClass) private var height
    init(reselection: Int, preview: EventPreview?) {
        self.reselection = reselection
        _prepared = State(initialValue: preview)
        _rows = State(initialValue: preview?.page.events ?? [])
        _next = State(initialValue: preview?.page.next)
        _loaded = State(initialValue: preview != nil)
    }

    private static let dayName: DateFormatter = {
        let formatter = DateFormatter()
        formatter.dateStyle = .long
        formatter.doesRelativeDateFormatting = true
        return formatter
    }()

    private var days: [Date] {
        Set(rows.map { Calendar.current.startOfDay(for: $0.startedAt) }).sorted(by: >)
    }

    private func card(_ event: Event) -> some View {
        EventLink(item: event, initial: prepared?.pictures[event.id]) { image in
            store.selectedEvent = EventSelection(event: event, rows: rows, preview: image)
        } content: { photo in
            VStack(alignment: .leading, spacing: 9) {
                photo
                    .clipShape(.rect(cornerRadius: Iris.radius))
                let layout = type.isAccessibilitySize
                    ? AnyLayout(VStackLayout(alignment: .leading, spacing: 4))
                    : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 8))
                layout {
                    HStack(spacing: 7) {
                        if event.reviewed != true {
                            Circle().fill(Iris.orange).frame(width: 8, height: 8)
                                .accessibilityLabel(L.unreviewed)
                        }
                        Text(L.label(event.label)).fontWeight(.semibold)
                        Text(store.camera(event.cameraId)?.title ?? event.cameraId)
                        if event.starred == true {
                            Image(systemName: "star.fill").font(.caption)
                                .accessibilityLabel(L.starred)
                        }
                    }.lineLimit(type.isAccessibilitySize ? nil : 2)
                    if !type.isAccessibilitySize { Spacer(minLength: 0) }
                    Text(event.startedAt, format: .dateTime.hour().minute())
                        .font(.subheadline.monospacedDigit()).fixedSize()
                }
                .font(.body).foregroundStyle(.white)
            }.contentShape(.rect)
        }
    }

    var body: some View {
        NavigationStack {
            ScrollView {
                let count = height == .compact && !type.isAccessibilitySize ? 2 : 1
                let columns = Array(repeating: GridItem(.flexible(), spacing: Iris.inset, alignment: .top), count: count)
                LazyVGrid(columns: columns, alignment: .leading, spacing: 24) {
                    ForEach(days, id: \.self) { day in
                        Section {
                            ForEach(rows.filter { Calendar.current.isDate($0.startedAt, inSameDayAs: day) }) { event in
                                card(event)
                            }
                        } header: {
                            Text(Self.dayName.string(from: day))
                                .font(.headline).foregroundStyle(.white)
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .accessibilityAddTraits(.isHeader)
                        }
                    }
                }.padding(.horizontal, Iris.inset).padding(.vertical, 8)
                if let next { Button(L.more) { Task { await load(cursor: next) } } }
            }
            .scrollPosition($scroll)
            .onChange(of: reselection) { scroll.scrollTo(edge: .top) }
            .background(Iris.canvas).irisTitle(L.events)
            .toolbarBackground(.black, for: .navigationBar)
            .toolbarBackground(.visible, for: .navigationBar)
            .scrollEdgeEffectHidden(true, for: .top)
            .overlay {
                if rows.isEmpty {
                    if loaded {
                        EmptyScene(title: L.noEvents, symbol: "bell")
                    } else if let failure {
                        EmptyScene(title: failure, symbol: "exclamationmark.triangle")
                    } else {
                        Iris.eventPlaceholder.aspectRatio(16 / 9, contentMode: .fit)
                            .clipShape(.rect(cornerRadius: Iris.radius))
                            .padding(.horizontal, Iris.inset).padding(.top, 8)
                            .frame(maxHeight: .infinity, alignment: .top)
                            .accessibilityHidden(true)
                    }
                }
            }
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    let active = filter != EventFilter()
                    Button { filtering = true } label: {
                        Image(systemName: "line.3.horizontal.decrease")
                            .overlay(alignment: .topTrailing) {
                                if active {
                                    Circle().fill(.white).frame(width: 5, height: 5)
                                        .offset(x: 5, y: -5)
                                }
                            }
                    }
                    .accessibilityLabel(L.filters)
                    .accessibilityAddTraits(active ? .isSelected : [])
                    .accessibilityIdentifier("events.filter")
                }.sharedBackgroundVisibility(.hidden)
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
            .task(id: filter.query + [.init(name: "revision", value: String(store.revision))]) {
                if filter == EventFilter(), prepared?.key == EventPreview.Key(api: store.api, revision: store.revision) {
                    return
                }
                await load()
            }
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
            if cursor == nil { prepared = nil }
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
struct EventLink<Content: View>: View {
    let item: Event
    @State private var initial: DetectionPicture?
    let open: (UIImage?) -> Void
    @ViewBuilder let content: (EventPhoto) -> Content
    @State private var picture: DetectionPicture?

    init(
        item: Event, initial: DetectionPicture? = nil, open: @escaping (UIImage?) -> Void,
        @ViewBuilder content: @escaping (EventPhoto) -> Content
    ) {
        self.item = item
        _initial = State(initialValue: initial)
        self.open = open
        self.content = content
    }

    var body: some View {
        Button { open((picture ?? initial).map { UIImage(cgImage: $0.image) }) } label: {
            content(EventPhoto(event: item, initial: initial, picture: $picture))
        }
        .buttonStyle(.plain).accessibilityIdentifier("event." + item.id)
    }
}

/// A detection belongs to one still. Never reuse the rectangle on frames of the recording.
struct EventPhoto: View {
    @Environment(Store.self) private var store
    @Environment(\.displayScale) private var scale
    let event: Event
    let initial: DetectionPicture?
    @State private var width: CGFloat = 0
    @Binding var picture: DetectionPicture?
    @State private var failed = false

    var body: some View {
        Color.black.overlay {
            if let picture = picture ?? initial {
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
                Iris.eventPlaceholder.accessibilityHidden(true)
            }
        }
        .onGeometryChange(for: CGFloat.self) { $0.size.width.rounded(.up) } action: { width = $0 }
        .task(id: initial == nil ? width : 0) {
            guard initial == nil, width > 0 else { return }
            let result = try? await Frames.event(
                store.api, id: event.id, label: event.label, points: width, scale: scale, showTag: false)
            guard !Task.isCancelled else { return }
            picture = result
            failed = result == nil
            #if JIRIS_METRICS && targetEnvironment(simulator)
                if result != nil { Diagnostics.mark("event picture") }
            #endif
        }
        .aspectRatio(16 / 9, contentMode: .fit)
    }
}
