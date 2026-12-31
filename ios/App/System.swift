import SwiftUI

struct Health: View {
    @Environment(Store.self) var store
    @State private var system: SystemInfo?
    @State private var failure: String?
    var body: some View {
        List {
            if let system {
                Section(system.name ?? L.recorder) {
                    if let version = system.version { LabeledContent(L.version, value: version) }
                    if let days = system.daysOfRecording {
                        LabeledContent(L.days, value: days.formatted(.number.precision(.fractionLength(1))))
                    }
                    if let cpu = system.cpuPercent {
                        LabeledContent(L.cpu, value: (cpu / 100).formatted(.percent))
                    }
                    if let memory = system.memoryPercent {
                        LabeledContent(L.memory, value: (memory / 100).formatted(.percent))
                    }
                    if let temperature = system.temperature {
                        LabeledContent(
                            L.temperature,
                            value: Measurement(value: temperature, unit: UnitTemperature.celsius).formatted())
                    }
                }
                Section(header: SectionLabel(L.disks, "externaldrive")) {
                    ForEach(system.disks ?? [], id: \.path) { disk in
                        VStack(alignment: .leading) {
                            Label(disk.path == "archive" ? L.archive : disk.path, systemImage: "externaldrive.fill")
                                .font(.headline)
                            ProgressView(
                                value: min(disk.usedGb, max(1, disk.totalGb)), total: max(1, disk.totalGb)
                            ).accessibilityLabel(L.used)
                            LabeledContent(L.used, value: disk.usedGb.formatted())
                            LabeledContent(L.capacity, value: disk.totalGb.formatted())
                        }
                    }
                }
                ForEach(Array((system.problems ?? []).enumerated()), id: \.offset) { _, problem in
                    VStack(alignment: .leading) {
                        Label(L.failure(APIError(problem.code)), systemImage: "exclamationmark.triangle")
                        if let camera = problem.cameraId.flatMap(store.camera) {
                            Text(camera.title).foregroundStyle(.secondary)
                        }
                    }
                }
            }
        }.overlay { if system == nil { LoadingScene(failure: failure) } }.irisList().navigationTitle(L.health).task(
            id: store.revision
        ) { await load() }.refreshable { await load() }
    }
    func load() async {
        failure = nil
        await store.perform { system = try await store.api.send(Route<SystemInfo>("system")) }
        if system == nil && !Task.isCancelled { failure = store.notice }
    }
}
struct Updates: View {
    @Environment(Store.self) var store
    @State private var status: Update?
    @State private var failure: String?
    @State private var action: String?
    var body: some View {
        Form {
            if let status {
                LabeledContent(L.status, value: L.term(status.state))
                if let version = status.version { LabeledContent(L.version, value: version) }
                if let newest = status.newest { LabeledContent(L.available, value: newest) }
                if let notes = status.notes { Section(header: SectionLabel(L.notes, "note.text")) { Text(notes) } }
                if let problem = status.problem { Text(L.failure(APIError(problem))) }
                Button(L.check, systemImage: "arrow.clockwise") { send("check") }
                if status.newest != nil && status.newest != status.version {
                    Button(L.install) { action = "install" }
                }
                if status.canRollBack == true { Button(L.rollback, role: .destructive) { action = "rollback" } }
            }
        }.overlay { if status == nil { LoadingScene(failure: failure) } }
            .irisList().navigationTitle(L.updates).task(id: store.revision) {
                failure = nil
                await store.perform { status = try await store.api.send(Route<Update>("update")) }
                if status == nil && !Task.isCancelled { failure = store.notice }
            }.confirmationDialog(
                L.restart, isPresented: Binding(get: { action != nil }, set: { if !$0 { action = nil } }),
                titleVisibility: .visible, presenting: action
            ) { value in
                Button(L.term(value), role: .destructive) { send(value) }
            }
    }
    func send(_ action: String) {
        Task {
            await store.perform {
                _ = try await store.api.send(Route<Empty>("update", "POST", UpdateAction(action: action)))
                store.revision += 1
            }
        }
    }
}
struct History: View {
    @Environment(Store.self) var store
    @State private var rows: [Change] = []
    @State private var next: String?
    @State private var undo: Change?
    var body: some View {
        List {
            ForEach(rows) { change in
                VStack(alignment: .leading, spacing: 6) {
                    Label(change.by, systemImage: change.byAgent == true ? "cpu" : "person").font(.headline)
                    Text(L.term(change.operation)).font(.body.weight(.medium))
                    if let target = change.targetId {
                        Text(store.camera(target)?.title ?? target).font(.subheadline)
                    }
                    Text(change.at, format: .dateTime.month().day().hour().minute()).font(.caption)
                        .foregroundStyle(.secondary)
                    if change.canUndo == true {
                        Button(L.undo, systemImage: "arrow.uturn.backward") { undo = change }.buttonStyle(.bordered)
                    }
                }
            }
            if let next { Button(L.more) { Task { await load(next) } } }
        }.irisList().navigationTitle(L.history).task(id: store.revision) { await load(nil) }
            .confirmationDialog(
                L.undo, isPresented: Binding(get: { undo != nil }, set: { if !$0 { undo = nil } }),
                presenting: undo
            ) { change in
                Button(L.undo, role: .destructive) {
                    Task {
                        await store.perform {
                            _ = try await store.api.send(.post("changes/\(change.id)/undo"))
                            try await store.reload()
                        }
                    }
                }
            }
    }
    func load(_ cursor: String?) async {
        await store.perform {
            let page = try await store.api.send(
                Route<ChangePage>("changes", query: cursor.map { [.init(name: "cursor", value: $0)] } ?? []))
            rows = cursor == nil ? page.changes : rows + page.changes
            next = page.next
        }
    }
}
