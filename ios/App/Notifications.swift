import CoreLocation
import SwiftUI
import UserNotifications

enum EventActions {
    static let durations = ["mute30": 30, "mute120": 120]

    static func categories(supported: Bool) -> Set<UNNotificationCategory> {
        guard supported else { return [] }
        let actions = [
            UNNotificationAction(identifier: "mute30", title: L.muteCamera30Min),
            UNNotificationAction(identifier: "mute120", title: L.muteCamera2Hours),
        ]
        return [UNNotificationCategory(identifier: "EVENT", actions: actions, intentIdentifiers: [])]
    }

    static func presentation(_ level: UNNotificationInterruptionLevel) -> UNNotificationPresentationOptions {
        level == .passive ? [.list] : [.banner, .sound]
    }

    @MainActor static func handle(
        action: String, event: String?, camera: String?, name: String?,
        open: (String) -> Void,
        mute: (Route<Mute>, Int) async throws -> Void = { route, attempt in
            guard let session = await Vault.readAsync() else { throw APIError("session") }
            let api = API(server: session.server, token: session.token, fingerprint: session.fingerprint)
            let direct = attempt == 1 ? await session.local?.direct(for: api) : nil
            _ = try await (direct ?? api).send(route, timeout: 2)
        },
        failed: (UNNotificationRequest) async -> Void = { try? await UNUserNotificationCenter.current().add($0) }
    ) async {
        if action == UNNotificationDefaultActionIdentifier {
            if let event, event.isIdentifier { open(event) }
            return
        }
        guard let minutes = durations[action], let camera,
            let route = try? Mute.route(camera: camera, minutes: minutes) else { return }
        for (attempt, delay) in [0, 250, 500].enumerated() {
            do {
                if delay > 0 { try await Task.sleep(for: .milliseconds(delay)) }
                try await mute(route, attempt)
                return
            } catch {
                if Task.isCancelled { return }
            }
        }
        let content = UNMutableNotificationContent()
        content.title = name.flatMap { $0.isEmpty ? nil : $0 } ?? L.muteFailedTitle
        content.body = L.muteFailedBody
        await failed(UNNotificationRequest(identifier: UUID().uuidString, content: content, trigger: nil))
    }
}

extension Store {
    private func presenceSession(_ session: Session) -> Session {
        guard !isolatedTest, notificationSettings?.quietWhenHome == true, session.fingerprint == nil,
            let saved = Vault.read(), saved.token == session.token else { return session }
        return saved
    }

    func refreshNotifications() async {
        guard let session, !session.needsPassword, !updatingNotifications else { return }
        notificationRevision += 1
        let revision = notificationRevision
        do {
            let settings = try await api.send(Route<NotificationSettings>("me/notifications"))
            guard self.session?.token == session.token, revision == notificationRevision else { return }
            notificationSettings = settings
            UNUserNotificationCenter.current().setNotificationCategories(EventActions.categories(supported: true))
            PhonePresence.shared.configure(settings, session: presenceSession(session))
        } catch {
            if self.session?.token == session.token, revision == notificationRevision,
                (error as? APIError)?.status == 404 { clearNotifications() }
        }
    }

    func clearNotifications() {
        notificationRevision += 1
        notificationSettings = nil
        UNUserNotificationCenter.current().setNotificationCategories([])
        PhonePresence.shared.clear()
    }

    func changeNotifications(_ change: NotificationSettings.Change) async {
        guard let session, !updatingNotifications else { return }
        updatingNotifications = true
        notificationRevision += 1
        defer { updatingNotifications = false }
        await perform {
            let result = try await api.send(Route<NotificationSettings>("me/notifications", "PATCH", change))
            guard self.session?.token == session.token else { return }
            notificationSettings = result
            if case .quiet = change { PhonePresence.shared.configure(result, session: presenceSession(session), prompt: true) }
        }
    }

    func finishHome() {
        guard admin, user?.cameraIds == nil, notificationSettings?.quietWhenHome == true, notificationSettings?.home == nil,
            let session else { return }
        PhonePresence.shared.locate { fix in
            Task {
                guard await HomeNetwork.check(self.presenceSession(session)), self.session?.token == session.token,
                    self.admin, self.user?.cameraIds == nil, self.notificationSettings?.quietWhenHome == true, self.notificationSettings?.home == nil,
                    PhonePresence.shared.precise, PhonePresence.shared.authorization == .authorizedAlways,
                    PhonePresence.usable(fix) else { return }
                let home = HomeLocation(latitude: fix.coordinate.latitude, longitude: fix.coordinate.longitude)
                _ = try? await self.api.send(Route<Empty>("settings", "PATCH", ["home": home]))
                await self.refreshNotifications()
            }
        }
    }
}

struct NotificationsView: View {
    @Environment(Store.self) private var store
    @Environment(\.scenePhase) private var phase
    @Environment(\.openURL) private var openURL
    @State private var denied = false
    @State private var expanded = false
    private let presence = PhonePresence.shared

    var body: some View {
        List {
            Section {
                Toggle(L.notificationsThisPhone, isOn: Binding(
                    get: { store.notificationsEnabled && !denied },
                    set: { enabled in
                        Task {
                            await store.perform {
                                if enabled {
                                    denied = try await !UNUserNotificationCenter.current()
                                        .requestAuthorization(options: [.alert, .sound, .badge])
                                    if denied { return }
                                }
                                try await store.setNotifications(enabled)
                            }
                        }
                    }))
                    .accessibilityIdentifier("notifications.phone")
                if denied { notice(L.notificationsOff, settings: true) }
            }
            if let settings = store.notificationSettings {
                Section {
                    Toggle(L.quietWhenHome, isOn: Binding(
                        get: { settings.quietWhenHome },
                        set: { value in Task { await store.changeNotifications(.quiet(value)) } }))
                        .accessibilityIdentifier("notifications.home")
                    if settings.quietWhenHome {
                        locationStatus(settings)
                        night(settings.night)
                    }
                } footer: { Text(L.quietWhenHomeNote) }
                .disabled(store.updatingNotifications)
                if !settings.mutes.isEmpty {
                    Section(L.mutedCameras) {
                        ForEach(settings.mutes, id: \.cameraId) { mute in
                            HStack {
                                VStack(alignment: .leading) {
                                    Text(store.camera(mute.cameraId)?.title ?? mute.cameraId)
                                    Text(String(format: L.mutedUntil, mute.until.formatted(date: .omitted, time: .shortened)))
                                        .font(.footnote).foregroundStyle(.secondary)
                                }
                                Spacer()
                                Button(L.unmute) {
                                    Task {
                                        await store.perform {
                                            guard mute.cameraId.isIdentifier else { return }
                                            _ = try await store.api.send(.delete("me/mutes/" + mute.cameraId))
                                            await store.refreshNotifications()
                                        }
                                    }
                                }.buttonStyle(.borderless)
                            }
                        }
                    }
                }
            }
        }
        .recorderList().navigationTitle(L.notifications)
        .task(id: phase) {
            guard phase == .active else { return }
            denied = await UNUserNotificationCenter.current().notificationSettings().authorizationStatus == .denied
            await store.refreshNotifications()
            store.finishHome()
        }
        .onChange(of: presence.authorization) { store.finishHome() }
        .onChange(of: presence.precise) { store.finishHome() }
        .onChange(of: store.notificationSettings?.quietWhenHome) { store.finishHome() }
    }

    private func notice(_ text: String, settings: Bool = false) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(text).font(.footnote).foregroundStyle(.secondary)
            if settings {
                Button(L.openSettings) {
                    if let url = URL(string: UIApplication.openSettingsURLString) { openURL(url) }
                }.buttonStyle(.borderless)
            }
        }
    }

    @ViewBuilder private func locationStatus(_ settings: NotificationSettings) -> some View {
        if presence.authorization != .authorizedAlways {
            notice(L.locationAlwaysNote, settings: true)
        } else if !presence.precise {
            notice(L.locationPreciseNote, settings: true)
        } else if settings.home == nil {
            notice(store.admin && store.user?.cameraIds == nil ? L.homeLocationFinishNote : L.homeLocationPendingNote)
        }
    }

    // A fixed day keeps the recorder's wall times independent of the phone's DST transitions.
    private func date(_ text: String) -> Date {
        let parts = text.split(separator: ":").compactMap { Int($0) }
        guard parts.count == 2 else { return .now }
        return Calendar(identifier: .gregorian).date(from: DateComponents(
            year: 2024, month: 1, day: 15, hour: parts[0], minute: parts[1])) ?? .now
    }

    private func night(_ hours: NightHours?) -> some View {
        DisclosureGroup(isExpanded: $expanded) {
            Toggle(L.nightLoud, isOn: Binding(get: { hours != nil }, set: { enabled in
                Task { await store.changeNotifications(.night(enabled ? .standard : nil)) }
            }))
            if let hours {
                time(L.from, hours, \.from)
                time(L.to, hours, \.to)
            }
        } label: {
            LabeledContent(L.nightLoud) {
                if let hours {
                    Text(date(hours.from).formatted(date: .omitted, time: .shortened) + "–"
                        + date(hours.to).formatted(date: .omitted, time: .shortened))
                } else { Text(L.off) }
            }
        }
    }

    private func time(_ label: String, _ hours: NightHours, _ key: WritableKeyPath<NightHours, String>) -> some View {
        DatePicker(label, selection: Binding(get: { date(hours[keyPath: key]) }, set: { value in
            let parts = Calendar.current.dateComponents([.hour, .minute], from: value)
            var next = hours
            next[keyPath: key] = String(format: "%02d:%02d", parts.hour ?? 0, parts.minute ?? 0)
            Task { await store.changeNotifications(.night(next)) }
        }), displayedComponents: .hourAndMinute)
    }
}
