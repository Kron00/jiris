import SwiftUI

struct Detectors: View {
    @Environment(Store.self) var store
    @State private var devices: [Detector] = []
    @State private var settings = Hardware(order: [])
    var body: some View {
        List {
            Section(header: SectionLabel(L.hardware, "cpu")) {
                ForEach(devices) { device in
                    VStack(alignment: .leading, spacing: 6) {
                        Label(device.name, systemImage: "cpu").font(.headline)
                        Text(L.term(device.state)).foregroundStyle(.secondary)
                        if let model = device.model { Text(model).font(.caption) }
                    }
                }
            }
            Section(header: SectionLabel(L.priority, "list.number")) {
                ForEach(settings.order, id: \.self) { Text(L.term($0)) }
                    .onMove { settings.order.move(fromOffsets: $0, toOffset: $1) }
            }
            TextField(iris: L.model, text: $settings.model.or(""))
        }.environment(\.editMode, .constant(.active)).irisList().navigationTitle(L.detection).toolbar {
            Button(L.save) {
                Task {
                    await store.perform {
                        settings = try await store.api.send(Route<Hardware>("detection", "PATCH", settings))
                        store.notice = L.saved
                    }
                }
            }
        }.task(id: store.revision) {
            await store.perform {
                devices = try await store.api.send(Route<[Detector]>("detectors"))
                settings = try await store.api.send(Route<Hardware>("detection"))
                for device in devices where !settings.order.contains(device.kind) {
                    settings.order.append(device.kind)
                }
            }
        }
    }
}
struct Profiles: View {
    @Environment(Store.self) var store
    var body: some View {
        List {
            ForEach(store.profiles) { profile in
                HStack {
                    Button(profile.name, systemImage: profile.active == true ? "checkmark.circle.fill" : "circle") {
                        Task { await store.activate(profile) }
                    }.buttonStyle(.borderless)
                    Spacer()
                    NavigationLink {
                        ProfileEditor(profile: profile)
                    } label: {
                        Text(L.edit)
                    }.fixedSize()
                }
            }
            NavigationLink {
                ProfileEditor(profile: nil)
            } label: {
                Label(L.add, systemImage: "plus.circle.fill").foregroundStyle(Iris.accent)
            }
        }.irisList().navigationTitle(L.profiles)
    }
}
struct ProfileEditor: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    let profile: Profile?
    @State private var draft: Mode
    init(profile: Profile?) {
        self.profile = profile
        _draft = State(initialValue: Mode(name: profile?.name ?? "", schedule: profile?.schedule ?? []))
    }
    var body: some View {
        Form {
            TextField(iris: L.name, text: $draft.name)
            Section(header: SectionLabel(L.schedule, "calendar")) {
                ForEach((draft.schedule ?? []).indices, id: \.self) { index in
                    let period = $draft.schedule.or([])[index]
                    VStack {
                        HStack {
                            TextField(iris: L.start, text: period.from)
                            TextField(iris: L.end, text: period.to)
                        }
                        LazyVGrid(columns: [GridItem(.adaptive(minimum: 58))]) {
                            ForEach(["mon", "tue", "wed", "thu", "fri", "sat", "sun"], id: \.self) { day in
                                Toggle(L.term(day), isOn: period.days.includes(day)).toggleStyle(.button)
                                    .controlSize(.small)
                            }
                        }
                    }
                }.onDelete { draft.schedule?.remove(atOffsets: $0) }
                Button(L.add) {
                    draft.schedule?.append(
                        Schedule(
                            days: ["mon", "tue", "wed", "thu", "fri", "sat", "sun"], from: "22:00", to: "06:00"))
                }
            }
            if let profile { Remove(path: "profiles/\(profile.id)") }
        }.irisList().navigationTitle(L.profile)
            .toolbar {
                Button(L.save) {
                    Task {
                        await store.perform {
                            _ = try await store.api.send(
                                Route<Profile>(
                                    profile.map { "profiles/\($0.id)" } ?? "profiles",
                                    profile == nil ? "POST" : "PATCH", draft))
                            try await store.reload()
                            dismiss()
                        }
                    }
                }.disabled(draft.name.isEmpty)
            }
    }
}
extension Binding where Value == [String] {
    func includes(_ item: String) -> Binding<Bool> {
        Binding<Bool>(
            get: { wrappedValue.contains(item) },
            set: { flag in
                if flag { wrappedValue.append(item) } else { wrappedValue.removeAll { $0 == item } }
            })
    }
}
struct Remove: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    let path: String
    @State private var confirm = false
    var body: some View {
        Button(L.remove, role: .destructive) { confirm = true }
            .confirmationDialog(L.remove, isPresented: $confirm) {
                Button(L.remove, role: .destructive) {
                    Task {
                        await store.perform {
                            _ = try await store.api.send(.delete(path))
                            try await store.reload()
                            dismiss()
                        }
                    }
                }
            }
    }
}
struct Rules: View {
    @Environment(Store.self) var store
    @State private var rules: [Rule] = []
    var body: some View {
        List {
            ForEach(rules) { rule in
                NavigationLink {
                    RuleEditor(rule: rule)
                } label: {
                    Label(rule.name, systemImage: rule.enabled == false ? "bell.slash" : "bell.fill")
                        .labelStyle(RecorderLabel())
                }
            }
            NavigationLink {
                RuleEditor(rule: nil)
            } label: {
                Label(L.add, systemImage: "plus.circle.fill").foregroundStyle(Iris.accent)
            }
        }.irisList().navigationTitle(L.rules).task(id: store.revision) {
            await store.perform { rules = try await store.api.send(Route<[Rule]>("alert-rules")) }
        }
    }
}
struct RuleEditor: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    let rule: Rule?
    @State private var draft: RuleInput
    @State private var outcomes: [Outcome] = []
    init(rule: Rule?) {
        self.rule = rule
        _draft = State(
            initialValue: RuleInput(
                name: rule?.name ?? "", enabled: rule?.enabled ?? true, cameraIds: rule?.cameraIds,
                profileIds: rule?.profileIds, labels: rule?.labels, minScore: rule?.minScore ?? 0.6,
                cooldownSeconds: rule?.cooldownSeconds ?? 60,
                actions: rule?.actions ?? [Delivery(kind: "push", picture: true)]))
    }
    var body: some View {
        Form {
            TextField(iris: L.name, text: $draft.name)
            Toggle(L.enabled, isOn: $draft.enabled)
            CameraSelection(ids: $draft.cameraIds)
            Section(header: SectionLabel(L.profiles, "house")) {
                Toggle(
                    L.all,
                    isOn: Binding(get: { draft.profileIds == nil }, set: { draft.profileIds = $0 ? nil : [] }))
                if draft.profileIds != nil {
                    ForEach(store.profiles) { Toggle($0.name, isOn: $draft.profileIds.or([]).includes($0.id)) }
                }
            }
            DisclosureGroup(L.activity) {
                ForEach(L.labels, id: \.self) { name in
                    Toggle(L.label(name), isOn: $draft.labels.or([]).includes(name))
                }
            }
            LabeledContent(L.minimumScore, value: draft.minScore.formatted(.percent))
            Slider(value: $draft.minScore, in: 0...1, step: 0.01) { Text(L.minimumScore) }
            Stepper(value: $draft.cooldownSeconds, in: 0...3600, step: 10) {
                LabeledContent(L.cooldown, value: draft.cooldownSeconds.formatted())
            }
            Section(header: SectionLabel(L.actions, "bolt")) {
                ForEach(draft.actions.indices, id: \.self) { i in
                    DeliveryEditor(action: $draft.actions[i])
                }.onDelete { draft.actions.remove(atOffsets: $0) }
                Button(L.add) { draft.actions.append(Delivery(kind: "push", picture: true)) }
            }
            if let rule {
                Button(L.testRule) {
                    Task {
                        await store.perform {
                            outcomes = try await store.api.send(
                                Route<[Outcome]>("alert-rules/\(rule.id)/test", method: "POST"))
                        }
                    }
                }
                ForEach(outcomes.indices, id: \.self) { i in
                    let result = outcomes[i]
                    Label(
                        L.term(result.action),
                        systemImage: result.ok ? "checkmark.circle" : "exclamationmark.triangle")
                    if let problem = result.problem { Text(L.failure(APIError(problem))) }
                }
                Remove(path: "alert-rules/\(rule.id)")
            }
        }.irisList().navigationTitle(L.rule)
            .toolbar {
                Button(L.save) {
                    Task {
                        await store.perform {
                            _ = try await store.api.send(
                                Route<Rule>(
                                    rule.map { "alert-rules/\($0.id)" } ?? "alert-rules",
                                    rule == nil ? "POST" : "PATCH", draft))
                            store.revision += 1
                            dismiss()
                        }
                    }
                }.disabled(draft.name.isEmpty || draft.actions.isEmpty)
            }
    }
}
struct DeliveryEditor: View {
    @Environment(Store.self) var store
    @Binding var action: Delivery
    var body: some View {
        Picker(L.action, selection: $action.kind) {
            ForEach(["push", "email", "webhook", "mqtt"], id: \.self) {
                Text(L.term($0)).tag($0)
            }
        }
        switch action.kind {
        case "push": Toggle(L.picture, isOn: $action.picture.or(true))
        case "email":
            TextField(
                iris: L.recipients,
                text: Binding(
                    get: { action.to?.joined(separator: ",") ?? "" },
                    set: { action.to = $0.components(separatedBy: ",") })
            ).textInputAutocapitalization(.never)
        case "webhook": TextField(iris: L.webhook, text: $action.url.or("")).textInputAutocapitalization(.never)
        case "mqtt": TextField(iris: L.topic, text: $action.topic.or(""))
        default: EmptyView()
        }
    }
}
