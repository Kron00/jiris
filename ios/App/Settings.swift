import SwiftUI

struct RecorderSettings: Codable {
    struct Storage: Codable {
        var keepFreePercent = 5
        var defaultKeepDays: Int?
        enum CodingKeys: CodingKey { case keepFreePercent, defaultKeepDays }
        func encode(to encoder: Encoder) throws {
            var values = encoder.container(keyedBy: CodingKeys.self)
            try values.encode(keepFreePercent, forKey: .keepFreePercent)
            try values.encode(defaultKeepDays, forKey: .defaultKeepDays)
        }
    }
    struct Updates: Codable {
        var mode = "automatic"
        var fromHour = 3
        var toHour = 5
    }
    struct Remote: Codable {
        var enabled = false
        var address = ""
        var stun = ""
        var tunnelToken: String?
    }
    struct Mail: Codable {
        var host = ""
        var port = 587
        var username = ""
        var from = ""
        var password: String?
    }
    struct Broker: Codable {
        var url = ""
        var prefix = "jiris"
        var username = ""
        var password: String?
    }
    var name = ""
    var timezone = "UTC"
    var storage = Storage()
    var updates = Updates()
    var remote = Remote()
    var email: Mail?
    var mqtt: Broker?
    enum CodingKeys: CodingKey { case name, timezone, storage, updates, remote, email, mqtt }
    func encode(to encoder: Encoder) throws {
        var values = encoder.container(keyedBy: CodingKeys.self)
        try values.encode(name, forKey: .name)
        try values.encode(timezone, forKey: .timezone)
        try values.encode(storage, forKey: .storage)
        try values.encode(updates, forKey: .updates)
        try values.encode(remote, forKey: .remote)
        try values.encode(email, forKey: .email)
        try values.encode(mqtt, forKey: .mqtt)
    }
}

struct SettingsView: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    @State private var draft = RecorderSettings()
    @State private var initial: RecorderSettings?
    @State private var confirmRemote = false
    @State private var saving = false
    var body: some View {
        List {
            Section {
                TextField(iris: L.name, text: $draft.name).accessibilityIdentifier("settings.name")
                Picker(L.timezone, selection: $draft.timezone) {
                    ForEach(TimeZone.knownTimeZoneIdentifiers + ["UTC"], id: \.self) { Text($0).tag($0) }
                }
            }
            DisclosureGroup(L.disks) {
                Stepper(value: $draft.storage.keepFreePercent, in: 1...50) {
                    LabeledContent(L.reserve, value: draft.storage.keepFreePercent.formatted())
                }
                Toggle(
                    L.retentionAuto,
                    isOn: Binding(
                        get: { draft.storage.defaultKeepDays == nil },
                        set: { draft.storage.defaultKeepDays = $0 ? nil : 30 }))
                if let days = draft.storage.defaultKeepDays {
                    Stepper(value: $draft.storage.defaultKeepDays.or(30), in: 1...3650) {
                        LabeledContent(L.retention, value: days.formatted())
                    }
                }
            }
            DisclosureGroup(L.updates) {
                Picker(L.updates, selection: $draft.updates.mode) {
                    Text(L.automatic).tag("automatic")
                    Text(L.notify).tag("notify")
                    Text(L.off).tag("off")
                }
                if draft.updates.mode == "automatic" {
                    Stepper(value: $draft.updates.fromHour, in: 0...23) {
                        LabeledContent(L.updateFrom, value: draft.updates.fromHour.formatted())
                    }
                    Stepper(value: $draft.updates.toHour, in: 0...23) {
                        LabeledContent(L.updateTo, value: draft.updates.toHour.formatted())
                    }
                }
            }
            DisclosureGroup(L.remote) {
                Toggle(L.remote, isOn: $draft.remote.enabled)
                if draft.remote.enabled {
                    TextField(iris: L.remoteHost, text: $draft.remote.address)
                    SecureField(iris: L.tunnel, text: $draft.remote.tunnelToken.or(""))
                    TextField(iris: L.stun, text: $draft.remote.stun)
                }
                Text(L.remoteExplain).font(.subheadline).foregroundStyle(.secondary)
            }
            delivery
        }
        .autocorrectionDisabled()
        .textInputAutocapitalization(.never)
        .disabled(initial == nil || saving)
        .recorderList().navigationTitle(L.settings)
        .toolbar {
            Button(L.save) {
                if draft.remote.enabled
                    && (initial?.remote.enabled != true || initial?.remote.address != draft.remote.address
                        || draft.remote.tunnelToken != nil)
                {
                    confirmRemote = true
                } else {
                    save()
                }
            }.disabled(initial == nil || saving || draft.name.isEmpty)
        }
        .confirmationDialog(L.remoteWarning, isPresented: $confirmRemote, titleVisibility: .visible) {
            Button(L.enable) { save() }
        }
        .task {
            await store.perform {
                draft = try await store.api.send(Route<RecorderSettings>("settings"))
                initial = draft
            }
        }
    }
    var delivery: some View {
        Group {
            DisclosureGroup(L.email) {
                Toggle(
                    L.enableMail,
                    isOn: Binding(get: { draft.email != nil }, set: { draft.email = $0 ? .init() : nil }))
                if draft.email != nil {
                    let mail = $draft.email.or(.init())
                    TextField(iris: L.emailHost, text: mail.host)
                    TextField(L.port, value: mail.port, format: .number.grouping(.never)).keyboardType(.numberPad)
                    TextField(iris: L.sender, text: mail.from)
                    TextField(iris: L.username, text: mail.username)
                    SecureField(iris: L.password, text: mail.password.or(""))
                }
            }
            DisclosureGroup(L.mqtt) {
                Toggle(
                    L.enableMQTT,
                    isOn: Binding(get: { draft.mqtt != nil }, set: { draft.mqtt = $0 ? .init() : nil }))
                if draft.mqtt != nil {
                    let broker = $draft.mqtt.or(.init())
                    TextField(iris: L.mqttAddress, text: broker.url)
                    TextField(iris: L.prefix, text: broker.prefix)
                    TextField(iris: L.username, text: broker.username)
                    SecureField(iris: L.password, text: broker.password.or(""))
                }
            }
        }
    }
    func save() {
        Task {
            saving = true
            defer { saving = false }
            await store.perform {
                if draft.remote.tunnelToken == "" { draft.remote.tunnelToken = nil }
                if draft.email?.password == "" { draft.email?.password = nil }
                if draft.mqtt?.password == "" { draft.mqtt?.password = nil }
                _ = try await store.api.send(Route<RecorderSettings>("settings", "PATCH", draft))
                dismiss()
            }
        }
    }
}

extension DisplaySettings.Mode {
    var title: String {
        switch self {
        case .off: L.off
        case .wake: L.displayWake
        case .always: L.displayAlways
        }
    }

    var note: String {
        switch self {
        case .off: L.displayOffNote
        case .wake: L.displayWakeNote
        case .always: L.displayAlwaysNote
        }
    }
}

struct DisplayView: View {
    @Environment(Store.self) private var store
    @Binding var display: DisplaySettings
    @State private var saving = false

    var body: some View {
        List {
            Section {
                ForEach(DisplaySettings.Mode.allCases, id: \.self) { mode in
                    Button {
                        save(mode)
                    } label: {
                        HStack {
                            VStack(alignment: .leading, spacing: 4) {
                                Text(mode.title)
                                Text(mode.note).font(.subheadline).foregroundStyle(.secondary)
                            }
                            Spacer()
                            if display.mode == mode {
                                Image(systemName: "checkmark")
                            }
                        }
                        .foregroundStyle(.primary)
                        .contentShape(Rectangle())
                    }
                    .accessibilityIdentifier("display.\(mode.rawValue)")
                    .accessibilityAddTraits(display.mode == mode ? .isSelected : [])
                    .listRowSeparator(.hidden)
                }
            } footer: {
                Text(L.displayNote).font(.footnote).foregroundStyle(.secondary)
            }
        }
        .disabled(saving)
        .recorderList()
        .navigationTitle(L.display)
    }

    private func save(_ mode: DisplaySettings.Mode) {
        guard !saving, mode != display.mode else { return }
        saving = true
        Task {
            defer { saving = false }
            await store.perform {
                if let saved = try await store.api.send(.display(mode)).display {
                    display = saved
                }
            }
        }
    }
}
