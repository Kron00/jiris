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
    let updateSeq: Int
    var pictures: [String: DetectionPicture] = [:]

    @MainActor static func load(
        _ key: Key, previous: Self?, points: CGFloat, scale: CGFloat, publish: (Self) -> Void
    ) async {
        var preview: Self
        if let previous, previous.key == key {
            preview = previous
        } else {
            let seqBeforeFetch = Store.shared.eventUpdateRevision
            let route = Route<EventPage>("events", query: EventFilter().query)
            guard let page = try? await key.api.send(route, background: true), !Task.isCancelled else { return }
            if let token = key.api.token {
                Task.detached(priority: .utility) { await Frames.saveEventPage(token, page: page) }
            }
            preview = Self(key: key, page: page, updateSeq: seqBeforeFetch)
            if let previous, previous.key.api == key.api {
                for event in page.events.prefix(3) { preview.pictures[event.id] = previous.pictures[event.id] }
            }
            if let token = key.api.token {
                for event in page.events.prefix(3) where preview.pictures[event.id] == nil {
                    if let cached = Frames.cachedEventMemory(
                        token: token, id: event.id, style: .outline, minPixels: 540)
                    {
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

/// Tracks paged event rows, deduplicating overlapping page boundaries and dropping
/// stale pagination replies if page 1 refreshed or filters changed while in flight.
struct EventsPageState: Equatable, Sendable {
    var rows: [Event] = []
    var next: String?
    private(set) var generation = 0
    private(set) var loadingFirst = false
    private(set) var loadingMore = false

    init(page: EventPage? = nil) {
        if let page {
            rows = Self.deduplicated(page.events)
            next = page.next
        }
    }

    var isLoading: Bool { loadingFirst || loadingMore }

    mutating func beginFirst() -> Int {
        generation &+= 1
        loadingFirst = true
        loadingMore = false
        return generation
    }

    mutating func beginMore() -> (generation: Int, cursor: String)? {
        guard !loadingFirst, !loadingMore, let cursor = next else { return nil }
        loadingMore = true
        return (generation, cursor)
    }

    mutating func cancelFirst(generation expected: Int) {
        if generation == expected { loadingFirst = false }
    }

    mutating func cancelMore(generation expected: Int) {
        if generation == expected { loadingMore = false }
    }

    @discardableResult
    mutating func applyFirst(generation expected: Int, page: EventPage) -> Bool {
        guard generation == expected else { return false }
        loadingFirst = false
        loadingMore = false
        rows = Self.deduplicated(page.events)
        next = page.next
        return true
    }

    @discardableResult
    mutating func applyMore(generation expected: Int, cursor expectedCursor: String, page: EventPage) -> Bool {
        guard generation == expected, next == expectedCursor else {
            if generation == expected { loadingMore = false }
            return false
        }
        loadingMore = false
        var seen = Set(rows.map(\.id))
        var merged = rows
        for item in page.events where seen.insert(item.id).inserted {
            merged.append(item)
        }
        rows = merged
        next = page.next
        return true
    }

    @discardableResult
    mutating func applyUpdates(
        _ updates: [(seq: Int, update: Store.EventUpdate)],
        after appliedSeq: inout Int,
        filter: EventFilter
    ) -> (changed: Bool, needsReload: Bool) {
        let pending = updates.filter { $0.seq > appliedSeq }
        guard !pending.isEmpty else { return (false, false) }
        appliedSeq = pending.last!.seq
        var changed = false
        var needsReload = false
        for entry in pending {
            let incoming = entry.update.event
            let existingIndex = rows.firstIndex(where: { $0.id == incoming.id })
            let effective = existingIndex.map {
                rows[$0].mergingLiveUpdate(incoming, preserveUserFlags: entry.update.preserveUserFlags)
            } ?? incoming
            let matchesFilter =
                (filter.camera.isEmpty || effective.cameraId == filter.camera)
                && (filter.label.isEmpty || effective.label == filter.label)
                && (filter.zone.isEmpty || (effective.zones?.contains(filter.zone) ?? false))
                && (!filter.starred || effective.starred == true)
                && (!filter.unreviewed || effective.reviewed != true)
            if let idx = existingIndex {
                if !matchesFilter {
                    rows.remove(at: idx)
                    changed = true
                } else if rows[idx] != effective {
                    rows[idx] = effective
                    changed = true
                }
            } else if matchesFilter && (filter.starred || filter.unreviewed) {
                needsReload = true
            }
        }
        return (changed, needsReload)
    }

    static func deduplicated(_ events: [Event]) -> [Event] {
        var seen = Set<String>()
        return events.filter { seen.insert($0.id).inserted }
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
    @State private var paging = EventsPageState()
    @State private var sections: [DaySection] = []
    @State private var prepared: EventPreview?
    @State private var loadedKey: LoadKey?
    @State private var appliedUpdateSeq = 0
    @State private var moreTask: Task<Void, Never>?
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
        var initialState = EventsPageState(page: initialPage)
        var initialSeq = preview?.updateSeq ?? 0
        if Store.shared.eventsCamera == nil {
            initialState.applyUpdates(
                Store.shared.recentEventUpdates, after: &initialSeq, filter: EventFilter())
        }
        _paging = State(initialValue: initialState)
        _sections = State(initialValue: Self.group(initialState.rows))
        _loaded = State(initialValue: initialPage != nil)
        _appliedUpdateSeq = State(initialValue: initialSeq)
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
                event: event, rows: paging.rows,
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
        let end = min(paging.rows.count, start + lookahead)
        guard start < end else { return }
        let upcoming = Array(paging.rows[start..<end])
        for item in upcoming {
            if Frames.cachedEventMemory(token: api.token, id: item.id, style: .outline, minPixels: 540) != nil {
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
        let cameraTitles = Dictionary(store.cameras.map { ($0.id, $0.title) }, uniquingKeysWith: { first, _ in first })
        let rowIndexByID = Dictionary(
            paging.rows.enumerated().map { ($0.element.id, $0.offset) }, uniquingKeysWith: { first, _ in first })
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
                if paging.next != nil {
                    Button(L.more) { loadMore() }
                        .disabled(paging.isLoading)
                }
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
                if paging.rows.isEmpty {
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
            .onChange(of: store.eventUpdateRevision) { _, _ in
                applyPendingUpdates(for: currentKey)
            }
            .onAppear {
                applyPendingUpdates(for: currentKey)
            }
            .onDisappear {
                moreTask?.cancel()
                moreTask = nil
                Frames.cancelBackgroundEventFetches()
            }
            .task(id: currentKey) {
                if loadedKey == currentKey { return }
                if filter == EventFilter(),
                    prepared?.key == EventPreview.Key(api: store.api, revision: store.eventsRevision)
                {
                    loadedKey = currentKey
                    return
                }
                await loadFirst(for: currentKey)
            }
            .refreshable { await loadFirst(for: currentKey) }
        }
    }

    private func applyPendingUpdates(for currentKey: LoadKey) {
        let outcome = paging.applyUpdates(
            store.recentEventUpdates, after: &appliedUpdateSeq, filter: filter)
        if outcome.changed {
            sections = Self.group(paging.rows)
            if filter == EventFilter(), let token = store.api.token {
                let page = EventPage(events: paging.rows, next: paging.next)
                Task.detached(priority: .utility) { await Frames.saveEventPage(token, page: page) }
            }
        }
        if outcome.needsReload {
            Task { await loadFirst(for: currentKey) }
        }
    }

    private func loadFirst(for key: LoadKey) async {
        moreTask?.cancel()
        moreTask = nil
        if paging.rows.isEmpty {
            loaded = false
            failure = nil
        }
        let gen = paging.beginFirst()
        let seqBeforeFetch = store.eventUpdateRevision
        let isUnfiltered = filter == EventFilter()
        let query = filter.query
        let api = store.api
        var succeeded = false
        await store.perform {
            let page = try await api.send(Route<EventPage>("events", query: query))
            try Task.checkCancellation()
            guard paging.applyFirst(generation: gen, page: page) else { return }
            prepared = nil
            appliedUpdateSeq = seqBeforeFetch
            _ = paging.applyUpdates(
                store.recentEventUpdates, after: &appliedUpdateSeq, filter: filter)
            sections = Self.group(paging.rows)
            loaded = true
            succeeded = true
            if isUnfiltered, let token = api.token {
                let saved = EventPage(events: paging.rows, next: paging.next)
                Task.detached(priority: .utility) { await Frames.saveEventPage(token, page: saved) }
            }
        }
        if !succeeded { paging.cancelFirst(generation: gen) }
        if succeeded { loadedKey = key }
        if !loaded && !Task.isCancelled { failure = store.notice }
    }

    private func loadMore() {
        guard let request = paging.beginMore() else { return }
        let query = filter.query + [URLQueryItem(name: "cursor", value: request.cursor)]
        let api = store.api
        moreTask?.cancel()
        moreTask = Task {
            var succeeded = false
            await store.perform {
                let page = try await api.send(Route<EventPage>("events", query: query))
                try Task.checkCancellation()
                if paging.applyMore(generation: request.generation, cursor: request.cursor, page: page) {
                    sections = Self.group(paging.rows)
                    loaded = true
                    succeeded = true
                }
            }
            if !succeeded { paging.cancelMore(generation: request.generation) }
        }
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
            token: Store.shared.api.token, id: item.id, style: .outline, minPixels: minPixels)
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

    private struct PhotoTaskKey: Equatable {
        let id: String
        let generation: Int
    }

    private var minAcceptPixels: Int { widthHint <= 160 ? 240 : 540 }

    var body: some View {
        let generation = store.thumbnailGeneration[event.id, default: 0]
        let shown = picture ?? (generation == 0 ? initial : nil) ?? Frames.cachedEventMemory(
            token: store.api.token, id: event.id, style: .outline, minPixels: minAcceptPixels)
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
        .task(id: PhotoTaskKey(id: event.id, generation: generation)) {
            if let cached = Frames.cachedEventMemory(
                token: store.api.token, id: event.id, style: .outline, minPixels: minAcceptPixels)
            {
                if picture == nil || picture?.image !== cached.image { picture = cached }
                failed = false
                #if JIRIS_METRICS && targetEnvironment(simulator)
                    Diagnostics.mark("event picture cached")
                #endif
                return
            }
            if generation == 0, let initial, initial.image.width >= minAcceptPixels {
                if picture == nil { picture = initial }
                failed = false
                #if JIRIS_METRICS && targetEnvironment(simulator)
                    Diagnostics.mark("event picture cached")
                #endif
                return
            }
            let result = try? await Frames.event(
                store.api, id: event.id, label: event.label, points: widthHint, scale: scale, showTag: false)
            guard !Task.isCancelled else { return }
            if let result {
                picture = result
                failed = false
            } else if picture == nil {
                failed = true
            }
            #if JIRIS_METRICS && targetEnvironment(simulator)
                if result != nil { Diagnostics.mark("event picture") }
            #endif
        }
        .aspectRatio(16 / 9, contentMode: .fit)
    }
}
