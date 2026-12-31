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
                    EventLink(item: event) { image in
                        store.selectedEvent = EventSelection(event: event, rows: rows, preview: image)
                    } content: { photo in
                        let wide = width == .regular
                        let layout =
                            type.isAccessibilitySize
                            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 12))
                            : AnyLayout(HStackLayout(spacing: 14))
                        layout {
                            photo
                                .frame(width: type.isAccessibilitySize ? nil : wide ? 190 : 148)
                                .clipShape(.rect(cornerRadius: 10))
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
                                        Image(systemName: "star.fill").foregroundStyle(.white).font(.caption)
                                            .accessibilityLabel(L.starred)
                                    }
                                    if event.reviewed != true {
                                        Circle().fill(Iris.orange).frame(width: 8, height: 8)
                                            .accessibilityLabel(L.unreviewed)
                                    }
                                }
                            }
                        }.contentShape(.rect)
                    }
                        .listRowSeparator(.hidden).listRowBackground(Color.clear)
                        .listRowInsets(EdgeInsets(top: 9, leading: 18, bottom: 9, trailing: 18))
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
struct EventLink<Content: View>: View {
    let item: Event
    let open: (UIImage?) -> Void
    @ViewBuilder let content: (EventPhoto) -> Content
    @State private var picture: DetectionPicture?

    var body: some View {
        Button { open(picture.map { UIImage(cgImage: $0.image) }) } label: {
            content(EventPhoto(event: item, picture: $picture))
        }
        .buttonStyle(.plain).accessibilityIdentifier("event." + item.id)
    }
}

/// A detection belongs to one still. Never reuse the rectangle on frames of the recording.
struct EventPhoto: View {
    @Environment(Store.self) private var store
    @Environment(\.displayScale) private var scale
    let event: Event
    @State private var width: CGFloat = 0
    @Binding var picture: DetectionPicture?
    @State private var failed = false

    var body: some View {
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
        .aspectRatio(16 / 9, contentMode: .fit)
    }
}
