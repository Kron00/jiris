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
            if let token = key.api.token {
                Task.detached(priority: .utility) { await Frames.saveEventPage(token, page: page) }
            }
            preview = Self(key: key, page: page)
            if let previous, previous.key.api == key.api {
                for event in page.events.prefix(3) { preview.pictures[event.id] = previous.pictures[event.id] }
            }
            if let token = key.api.token {
                for event in page.events.prefix(3) where preview.pictures[event.id] == nil {
                    if let cached = Frames.cachedEventMemory(token: token, id: event.id, showTag: false, minPixels: 540) {
                        preview.pictures[event.id] = cached
                    }
                }
            }
            publish(preview)
        }
        // One speculative transfer at a time so live wall video always keeps priority.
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
    private struct DaySection: Identifiable {
        let day: Date
        let title: String
        let events: [Event]
        var id: Date { day }
    }

    private struct LoadKey: Equatable {
        let api: API
        let query: [URLQueryItem]
        let revision: Int
    }

    let reselection: Int
    @State private var scroll = ScrollPosition()
    @Environment(Store.self) var store
    @State private var filter = EventFilter()
    @State private var rows: [Event] = []
    @State private var sections: [DaySection] = []
    @State private var next: String?
    @State private var prepared: EventPreview?
    @State private var loadedKey: LoadKey?
    @State private var cardWidth: CGFloat = 370
    @State private var filtering = false
    @State private var loaded = false
    @State private var failure: String?
    @Environment(\.dynamicTypeSize) var type
    @Environment(\.verticalSizeClass) private var height
    @Environment(\.displayScale) private var scale

    init(reselection: Int, preview: EventPreview?) {
        self.reselection = reselection
        _prepared = State(initialValue: preview)
        let initialPage: EventPage?
        if let preview {
            initialPage = preview.page
        } else if Store.shared.eventsCamera == nil, !Frames.isMockSession {
            initialPage = Frames.preloadedEventPage(Store.shared.api.token)
        } else {
            initialPage = nil
        }
        let initialRows = initialPage?.events ?? []
        _rows = State(initialValue: initialRows)
        _sections = State(initialValue: Self.group(initialRows))
        _next = State(initialValue: initialPage?.next)
        _loaded = State(initialValue: initialPage != nil)
    }

    private static let dayName: DateFormatter = {
        let formatter = DateFormatter()
        formatter.dateStyle = .long
        formatter.doesRelativeDateFormatting = true
        return formatter
    }()

    /// Single O(N) pass grouping events by civil day (newest first), avoiding repeated
    /// Calendar date comparisons on every SwiftUI body evaluation.
    private static func group(_ events: [Event]) -> [DaySection] {
        guard !events.isEmpty else { return [] }
        let cal = Calendar.current
        var bucketOrder: [Date] = []
        var byDay: [Date: [Event]] = [:]
        for event in events {
            let day = cal.startOfDay(for: event.startedAt)
            if byDay[day] == nil { bucketOrder.append(day) }
            byDay[day, default: []].append(event)
        }
        bucketOrder.sort(by: >)
        return bucketOrder.map { day in
            DaySection(day: day, title: dayName.string(from: day), events: byDay[day] ?? [])
        }
    }

    private func card(_ event: Event, cameraTitles: [String: String], cardPoints: CGFloat, index: Int?) -> some View {
        EventLink(item: event, initial: prepared?.pictures[event.id], widthHint: cardPoints) { picture in
            store.selectedEvent = EventSelection(
                event: event, rows: rows,
                preview: picture.map { UIImage(cgImage: $0.image) },
                boxBounds: picture?.boxBounds)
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
                        Text(cameraTitles[event.cameraId] ?? event.cameraId)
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
        .onAppear {
            if let index { prefetchAhead(after: index, points: cardPoints) }
        }
    }

    private func prefetchAhead(after index: Int, points: CGFloat) {
        guard store.tab == HomeTab.events.rawValue, store.selectedEvent == nil else { return }
        // Only look ahead from near the tail of currently rendered cards so opening the tab
        // does not queue extra off-screen downloads on slow links.
        let api = store.api
        let currentScale = scale
        let lookahead = LinkQuality.shared.isConstrained ? 1 : 2
        let start = index + 1
        let end = min(rows.count, start + lookahead)
        guard start < end else { return }
        let upcoming = Array(rows[start..<end])
        for item in upcoming {
            if Frames.cachedEventMemory(token: api.token, id: item.id, showTag: false, minPixels: 540) != nil {
                continue
            }
            Task.detached(priority: .utility) {
                _ = try? await Frames.event(
                    api, id: item.id, label: item.label, points: points, scale: currentScale,
                    showTag: false, background: true)
            }
        }
    }

    var body: some View {
        let count = height == .compact && !type.isAccessibilitySize ? 2 : 1
        let columnWidth = max(160, (cardWidth - CGFloat(count - 1) * Iris.inset) / CGFloat(count))
        let cameraTitles = Dictionary(uniqueKeysWithValues: store.cameras.map { ($0.id, $0.title) })
        let rowIndexByID = Dictionary(uniqueKeysWithValues: rows.enumerated().map { ($0.element.id, $0.offset) })
        let currentKey = LoadKey(api: store.api, query: filter.query, revision: store.eventsRevision)
        NavigationStack {
            ScrollView {
                let columns = Array(repeating: GridItem(.flexible(), spacing: Iris.inset, alignment: .top), count: count)
                LazyVGrid(columns: columns, alignment: .leading, spacing: 24) {
                    ForEach(sections) { section in
                        Section {
                            ForEach(section.events) { event in
                                card(
                                    event, cameraTitles: cameraTitles, cardPoints: columnWidth,
                                    index: rowIndexByID[event.id])
                            }
                        } header: {
                            Text(section.title)
                                .font(.headline).foregroundStyle(.white)
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .accessibilityAddTraits(.isHeader)
                        }
                    }
                }.padding(.horizontal, Iris.inset).padding(.vertical, 8)
                if let next { Button(L.more) { Task { await load(cursor: next) } } }
            }
            .onGeometryChange(for: CGFloat.self) { proxy in
                max(160, (proxy.size.width - 2 * Iris.inset).rounded(.up))
            } action: { cardWidth = $0 }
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
                    loadedKey = nil
                }
            }
            .onChange(of: store.updatedEvent) { _, updated in
                guard let updated else { return }
                let matchesFilter =
                    (filter.camera.isEmpty || updated.cameraId == filter.camera)
                    && (filter.label.isEmpty || updated.label == filter.label)
                    && (filter.zone.isEmpty || (updated.zones?.contains(filter.zone) ?? false))
                    && (!filter.starred || updated.starred == true)
                    && (!filter.unreviewed || updated.reviewed != true)
                if let idx = rows.firstIndex(where: { $0.id == updated.id }) {
                    if !matchesFilter {
                        rows.remove(at: idx)
                        sections = Self.group(rows)
                    } else if rows[idx] != updated {
                        rows[idx] = updated
                        sections = Self.group(rows)
                    }
                    if filter == EventFilter(), let token = store.api.token {
                        let page = EventPage(events: rows, next: next)
                        Task.detached(priority: .utility) { await Frames.saveEventPage(token, page: page) }
                    }
                } else if matchesFilter && (filter.starred || filter.unreviewed) {
                    Task { await load(for: currentKey) }
                }
            }
            .onDisappear { Frames.cancelBackgroundEventFetches() }
            .task(id: currentKey) {
                if loadedKey == currentKey { return }
                if filter == EventFilter(),
                    prepared?.key == EventPreview.Key(api: store.api, revision: store.eventsRevision)
                {
                    loadedKey = currentKey
                    return
                }
                await load(for: currentKey)
            }
            .refreshable { await load(for: currentKey) }
        }
    }

    private func load(cursor: String? = nil, for key: LoadKey? = nil) async {
        if rows.isEmpty {
            loaded = false
            failure = nil
        }
        let isUnfilteredFirst = cursor == nil && filter == EventFilter()
        let api = store.api
        var succeeded = false
        await store.perform {
            var query = filter.query
            if let cursor { query.append(.init(name: "cursor", value: cursor)) }
            let page = try await api.send(Route<EventPage>("events", query: query))
            try Task.checkCancellation()
            if cursor == nil { prepared = nil }
            let updated = cursor == nil ? page.events : rows + page.events
            if updated != rows {
                rows = updated
                sections = Self.group(updated)
            }
            loaded = true
            next = page.next
            succeeded = true
            if isUnfilteredFirst, let token = api.token {
                Task.detached(priority: .utility) { await Frames.saveEventPage(token, page: page) }
            }
        }
        if succeeded, let key { loadedKey = key }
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
    let initial: DetectionPicture?
    let widthHint: CGFloat
    let open: (DetectionPicture?) -> Void
    @ViewBuilder let content: (EventPhoto) -> Content
    @State private var picture: DetectionPicture?

    init(
        item: Event, initial: DetectionPicture? = nil, widthHint: CGFloat = 370,
        open: @escaping (DetectionPicture?) -> Void,
        @ViewBuilder content: @escaping (EventPhoto) -> Content
    ) {
        self.item = item
        self.initial = initial
        self.widthHint = widthHint
        self.open = open
        self.content = content
        let minPixels = widthHint <= 160 ? 240 : 540
        let cached = initial ?? Frames.cachedEventMemory(
            token: Store.shared.api.token, id: item.id, showTag: false, minPixels: minPixels)
        _picture = State(initialValue: cached)
    }

    var body: some View {
        Button { open(picture ?? initial) } label: {
            content(EventPhoto(event: item, initial: initial, widthHint: widthHint, picture: $picture))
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
    let widthHint: CGFloat
    @Binding var picture: DetectionPicture?
    @State private var failed = false

    private var minAcceptPixels: Int { widthHint <= 160 ? 240 : 540 }

    var body: some View {
        let shown = picture ?? initial ?? Frames.cachedEventMemory(
            token: store.api.token, id: event.id, showTag: false, minPixels: minAcceptPixels)
        Color.black.overlay {
            if let shown {
                let still = Image(decorative: shown.image, scale: 1).resizable().scaledToFit()
                if let label = shown.label {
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
        .task(id: event.id) {
            if let ready = picture ?? initial {
                if picture == nil { picture = ready }
                #if JIRIS_METRICS && targetEnvironment(simulator)
                    Diagnostics.mark("event picture cached")
                #endif
                return
            }
            if let cached = Frames.cachedEventMemory(
                token: store.api.token, id: event.id, showTag: false, minPixels: minAcceptPixels)
            {
                picture = cached
                #if JIRIS_METRICS && targetEnvironment(simulator)
                    Diagnostics.mark("event picture cached")
                #endif
                return
            }
            let result = try? await Frames.event(
                store.api, id: event.id, label: event.label, points: widthHint, scale: scale, showTag: false)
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
