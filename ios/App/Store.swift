import Foundation
import Network
import Observation
import UIKit
import UserNotifications

@MainActor @Observable final class Store {
    static let shared = Store()
    var session: Session? = {
        #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
            if ProcessInfo.processInfo.arguments.contains("-mock") {
                if ProcessInfo.processInfo.arguments.contains("-measure-wall"),
                    let url = Store.mockServerURL
                {
                    return Session(server: url, token: "admin", needsPassword: false)
                }
                return nil
            }
        #endif
        #if JIRIS_METRICS && targetEnvironment(simulator)
            Diagnostics.mark("keychain start")
            defer { Diagnostics.mark("keychain end") }
        #endif
        return Vault.read()
    }()
    @ObservationIgnored let streams = StreamPool()
    @ObservationIgnored var pipStreamKey: StreamKey?
    @ObservationIgnored weak var review: ReviewDeck?
    // Start decoding while SwiftUI builds the first scene. A new login must
    // never inherit a previous session's still.
    @ObservationIgnored private(set) var initialStill: LaunchStill?
    var showingLaunchStill = false
    init() {
        if let session, !session.needsPassword {
            let origin = API(server: session.server, token: session.token, fingerprint: session.fingerprint)
            let savedCameras = Frames.loadCamerasSync(session.token)
            let savedUser = Frames.loadUserSync(session.token)
            if !savedCameras.isEmpty {
                cameras = savedCameras
                user = savedUser
                let ordered = Self.orderedCameras(savedCameras)
                Frames.preload(origin, ids: Array(ordered.prefix(4).map(\.id)))
                // Start live requests immediately in parallel with /me, /cameras, and route racing.
                streams.prewarm(api: origin, cameras: ordered, limit: 4)
                showingLaunchStill = false
                if session.server.scheme == "https", session.fingerprint == nil, let local = session.local {
                    Task { @MainActor [weak self] in
                        if let home = await local.direct(for: origin), let self, self.session == session {
                            self.setDirect(home)
                        }
                    }
                }
            } else {
                initialStill = LaunchStill(api: origin)
                showingLaunchStill = true
            }
        }
    }
    static func orderedCameras(_ list: [Camera]) -> [Camera] {
        let data = UserDefaults.standard.data(forKey: "wall.order") ?? Data()
        let ids = (try? JSONDecoder().decode([String].self, from: data)) ?? []
        let byID = Dictionary(uniqueKeysWithValues: list.map { ($0.id, $0) })
        return ids.compactMap { byID[$0] } + list.filter { !ids.contains($0.id) }
    }
    var isolatedTest: Bool {
        #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
            return ProcessInfo.processInfo.arguments.contains("-mock")
        #else
            return false
        #endif
    }
    var user: User?
    var cameras: [Camera] = []
    var profiles: [Profile] = []
    var revision = 0
    var notice: String?
    var push: PushTarget?
    var recordingsCamera: String?
    var eventsCamera: String?
    var recordingsTime: Date?
    var selectedEvent: EventSelection?
    var pendingEvent: String?
    var tab = 0 {
        didSet {
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("tab \(tab)")
            #endif
        }
    }
    var offline = false
    var busy = false
    #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
        static var mockServerURL: URL? {
            if let value = Bundle.main.object(forInfoDictionaryKey: "JIrisServer") as? String,
                let url = URL(string: value), url.host == "localhost"
            {
                return url
            }
            return URL(string: "http://localhost:8799")
        }
    #endif
    var configured: URL? {
        #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
            if ProcessInfo.processInfo.arguments.contains("-mock") { return Self.mockServerURL }
        #endif
        guard let value = Bundle.main.object(forInfoDictionaryKey: "JIrisServer") as? String,
            let url = URL(string: value), url.host != nil
        else { return nil }
        #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
            if url.host == "localhost" { return url }
        #endif
        return url.scheme == "https" ? url : nil
    }
    var networkRevision = 0
    private var direct: API?
    private func setDirect(_ next: API?) {
        guard direct != next else { return }
        direct = next
        streams.switchAPI(api)
    }
    var api: API {
        guard let session else { return API(server: URL(fileURLWithPath: "/")) }
        if let direct, direct.token == session.token { return direct }
        return API(server: session.server, token: session.token, fingerprint: session.fingerprint)
    }
    var admin: Bool { user?.role.manages == true }
    var controls: Bool { user?.role.controls == true }
    func camera(_ id: String) -> Camera? { cameras.first { $0.id == id } }
    func explain(_ error: Error) {
        if error is CancellationError || (error as? URLError)?.code == .cancelled { return }
        if let failure = error as? APIError {
            if failure.status == 401 && session != nil {
                clear()
                notice = L.expired
                return
            }
            notice = L.failure(failure)
        } else {
            notice = L.network
        }
    }
    func perform(_ work: @MainActor () async throws -> Void) async {
        do { try await work() } catch { explain(error) }
    }
    func signIn(
        server: URL, username: String? = nil, password: String? = nil, code: String? = nil,
        fingerprint: String? = nil
    ) async {
        guard !busy, session == nil else { return }
        busy = true
        defer { busy = false }
        await perform {
            let client = API(server: server, fingerprint: fingerprint)
            if fingerprint != nil, !(await client.probe()) { throw APIError("pin") }
            let input = SignIn(
                username: username, password: password, code: code, deviceName: UIDevice.current.model,
                push: notificationsEnabled ? push : nil)
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("login sent")
            #endif
            let grant = try await client.send(.signIn(input))
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("login returned")
            #endif
            let value = Session(
                server: server, token: grant.token, needsPassword: code != nil, fingerprint: fingerprint,
                tokenID: grant.id)
            if !isolatedTest { try Vault.save(value) }
            session = value
        }
    }
    var pairing = Pairing()
    func pair(_ url: URL) async {
        guard session == nil, !busy, pairing.pending == nil else { return }
        guard var invitation = PairLink(url) else {
            notice = L.invalidLink
            return
        }
        #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
            if invitation.server.host == "localhost", invitation.server.port == nil,
                invitation.fingerprint == nil, configured?.host == "localhost", let configured
            { invitation.server = configured }
        #endif
        pairing.receive(invitation, configured: configured, send: connect)
    }
    func connect(_ invitation: PairLink) {
        Task { await signIn(server: invitation.server, code: invitation.code, fingerprint: invitation.fingerprint) }
    }
    func password(_ value: Password) async throws {
        guard var saved = session else { return }
        _ = try await api.send(.password(value))
        saved.needsPassword = false
        if !isolatedTest { try Vault.save(saved) }
        session = saved
    }
    func clear() {
        streams.stopAll()
        pipStreamKey = nil
        UIApplication.shared.unregisterForRemoteNotifications()
        UNUserNotificationCenter.current().removeAllDeliveredNotifications()
        push = nil
        notificationsEnabled = false
        if !isolatedTest { UserDefaults.standard.set(false, forKey: "notifications") }
        pairing.pending = nil
        initialStill = nil
        showingLaunchStill = false
        let token = session?.token
        review?.forget(token: token)
        Strips.shared.clear(token: token)
        if let token {
            Frames.clearMemory(token)
            Task { await Frames.clear(token) }
        }
        if !isolatedTest { Vault.clear() }
        Task { await MediaTokens.shared.reset() }
        direct = nil
        session = nil
        cameras = []
        profiles = []
        user = nil
        tab = 0
        selectedEvent = nil
        recordingsTime = nil
        recordingsCamera = nil
        eventsCamera = nil
        pendingEvent = nil
        offline = false
    }
    private var revoking: [PendingLogout] = []
    func logout() async {
        guard let session else { return }
        let item = PendingLogout(session)
        let current = api
        // Persist before clearing the active session, even if iOS suspends
        // the app during the first network request.
        if !isolatedTest {
            do { try Vault.savePending(Vault.pending() + [item]) }
            catch { notice = L.storage }
        }
        clear()
        if !(await revoke(item, via: current)), notice != L.storage { notice = L.signOutLater }
    }
    func retryLogouts() async {
        guard !isolatedTest else { return }
        for item in Vault.pending() where !revoking.contains(item) {
            _ = await revoke(item)
        }
    }
    private func revoke(_ item: PendingLogout, via current: API? = nil) async -> Bool {
        revoking.append(item)
        defer { revoking.removeAll { $0 == item } }
        // A verified home route may be reachable while the public address
        // is down. Retries after a restart use the saved recorder address.
        guard await item.finish(via: current) else { return false }
        if !isolatedTest { try? Vault.savePending(Vault.pending().filter { $0 != item }) }
        return true
    }
    private static func fetchOverview(_ client: API) async throws -> (API, User, [Camera]) {
        async let camerasRequest = client.send(Route<[Camera]>("cameras"))
        let me = try await client.send(Route<User>("me"))
        let list = try await camerasRequest
        return (client, me, list)
    }
    func reload() async throws {
        guard let saved = session else { return }
        let startClient = api
        let winner: (API, User, [Camera])
        if direct == nil, saved.server.scheme == "https", saved.fingerprint == nil, let local = saved.local,
            !local.addresses.isEmpty
        {
            // Ask the home address and the tunnel at the same time and use whoever answers first.
            winner = try await raceOverview(tunnel: startClient, local: local)
        } else {
            winner = try await Self.fetchOverview(startClient)
        }
        let (client, me, list) = winner
        guard session == saved, !Task.isCancelled else { return }
        if client.transport != nil && direct == nil {
            setDirect(client)
        }
        if !me.role.controls && !profiles.isEmpty { profiles = [] }
        if !me.role.manages {
            if tab == 3 { tab = 0 }
        }
        if cameras != list { cameras = list }
        if user != me { user = me }
        initialStill = nil
        if showingLaunchStill { showingLaunchStill = false }
        if offline { offline = false }
        revision += 1
        let token = saved.token
        Task {
            await Frames.saveCameras(token, cameras: list)
            await Frames.saveUser(token, user: me)
        }
        if me.role.controls {
            let modes: [Profile]
            do { modes = try await client.send(Route<[Profile]>("profiles")) } catch let error as APIError
                where error.status == 404
            { modes = [] }
            if session == saved, controls { profiles = modes }
        }
    }
    private func raceOverview(tunnel: API, local: LocalAccess) async throws -> (API, User, [Camera]) {
        try await withThrowingTaskGroup(of: (API, User, [Camera])?.self) { group in
            group.addTask {
                try await Self.fetchOverview(tunnel)
            }
            group.addTask {
                guard let home = await local.direct(for: tunnel) else { return nil }
                return try await Self.fetchOverview(home)
            }
            var firstError: (any Error)?
            while let outcome = await { () -> Result<(API, User, [Camera])?, any Error>? in
                do { return try await group.next().map(Result.success) } catch { return .failure(error) }
            }() {
                switch outcome {
                case .success(let value):
                    if let value {
                        group.cancelAll()
                        return value
                    }
                case .failure(let error):
                    if firstError == nil { firstError = error }
                }
            }
            throw firstError ?? APIError("network")
        }
    }
    var notificationsEnabled = UserDefaults.standard.bool(forKey: "notifications")
    func setNotifications(_ enabled: Bool) async throws {
        if enabled {
            needsRegistration()
            if let push { _ = try await api.send(Route<Empty>("me/push", "PUT", push)) }
        } else {
            _ = try await api.send(.delete("me/push"))
        }
        notificationsEnabled = enabled
        UserDefaults.standard.set(enabled, forKey: "notifications")
    }
    private func needsRegistration() {
        UIApplication.shared.registerForRemoteNotifications()
    }
    func refreshPush() async {
        guard notificationsEnabled, let push, session != nil else { return }
        _ = try? await api.send(Route<Empty>("me/push", "PUT", push))
    }
    // Local discovery runs alongside the first read. When a probe wins,
    // running video streams migrate to the home origin without going black.
    func selectRoute(_ saved: Session) async {
        guard saved.server.scheme == "https" else { return }
        let origin = API(server: saved.server, token: saved.token, fingerprint: saved.fingerprint)
        if saved.fingerprint != nil {
            do {
                let local = try await origin.send(Route<LocalAccess>("local"))
                guard session == saved, !Task.isCancelled, let updated = local.publicSession(for: saved) else {
                    return
                }
                if !isolatedTest { try Vault.save(updated) }
                let home = API(
                    server: saved.server, token: saved.token, fingerprint: saved.fingerprint,
                    publicServer: updated.server)
                session = updated
                setDirect(home)
            } catch { if session == saved && !Task.isCancelled { explain(error) } }
            return
        }
        let persisted = isolatedTest ? nil : Vault.read()
        let cached = persisted?.token == saved.token ? persisted?.local : saved.local
        if let cached, let home = await cached.direct(for: origin), !Task.isCancelled, session == saved {
            setDirect(home)
            return
        }
        guard !Task.isCancelled, session == saved else { return }
        setDirect(nil)
        do {
            let local = try await origin.send(Route<LocalAccess>("local"))
            guard !Task.isCancelled, session == saved, local != cached else { return }
            var copy = saved
            copy.local = local
            if !isolatedTest { try Vault.save(copy) }
            if let home = await local.direct(for: origin), !Task.isCancelled, session == saved {
                setDirect(home)
            }
        } catch { return }
    }
    private struct CameraStatusPatch: Decodable {
        let id: String
        let status: Camera.Status
    }
    private func applyCameraStatus(_ raw: String) -> Bool {
        let data = Data(raw.utf8)
        if let full = try? API.decoder.decode(Camera.self, from: data),
            let idx = cameras.firstIndex(where: { $0.id == full.id })
        {
            cameras[idx] = full
            if let token = session?.token {
                let snapshot = cameras
                Task { await Frames.saveCameras(token, cameras: snapshot) }
            }
            return true
        }
        if let patch = try? API.decoder.decode(CameraStatusPatch.self, from: data),
            let idx = cameras.firstIndex(where: { $0.id == patch.id })
        {
            let existing = cameras[idx]
            cameras[idx] = Camera(
                id: existing.id, name: existing.name, status: patch.status, can: existing.can,
                enabled: existing.enabled, audio: existing.audio, main: existing.main, sub: existing.sub,
                onvifUrl: existing.onvifUrl, username: existing.username, record: existing.record,
                motion: existing.motion, detect: existing.detect, zones: existing.zones)
            return true
        }
        return false
    }
    func listen() async {
        guard let session, !session.needsPassword else { return }
        #if JIRIS_METRICS && targetEnvironment(simulator)
            Diagnostics.mark("session check")
        #endif
        while !Task.isCancelled && self.session == session {
            let client = api
            do {
                try await reload()
                guard !Task.isCancelled, api == client else { return }
                var request = try client.request(client.url("stream"))
                request.setValue("text/event-stream", forHTTPHeaderField: "Accept")
                let (bytes, response) = try await client.connection.bytes(for: request)
                _ = try API.validate(response)
                var event = ""
                for try await line in bytes.lines {
                    try Task.checkCancellation()
                    guard api == client else { return }
                    if line.hasPrefix("event:") { event = line.dropFirst(6).trimmingCharacters(in: .whitespaces) }
                    if line.hasPrefix("data:") {
                        let payload = line.dropFirst(5).trimmingCharacters(in: .whitespaces)
                        if event.hasPrefix("event.") || event.hasPrefix("system.") || event.hasPrefix("update.") {
                            revision += 1
                        } else if event == "camera.status" && applyCameraStatus(payload) {
                            // Updated camera metadata in place without restarting working streams.
                        } else {
                            if event == "settings.changed", session.fingerprint != nil {
                                await selectRoute(session)
                            }
                            try await reload()
                        }
                    }
                }
            } catch {
                guard !Task.isCancelled, api == client else { return }
                if (error as? APIError)?.status == 401 {
                    explain(error)
                    return
                }
                if direct != nil {
                    setDirect(nil)
                    continue
                }
                offline = true
            }
            try? await Task.sleep(for: .seconds(3))
        }
    }
    func openEvent() async {
        guard user != nil, let id = pendingEvent, id.isIdentifier else { return }
        pendingEvent = nil
        await perform {
            let event = try await api.send(Route<Event>("events/\(id)"))
            tab = 1
            selectedEvent = EventSelection(event: event, rows: [event])
        }
    }
}
final class AppDelegate: NSObject, UIApplicationDelegate, UNUserNotificationCenterDelegate {
    private let monitor = NWPathMonitor()
    func application(
        _ application: UIApplication,
        didFinishLaunchingWithOptions options: [UIApplication.LaunchOptionsKey: Any]? = nil
    ) -> Bool {
        #if JIRIS_METRICS && targetEnvironment(simulator)
            Diagnostics.mark("did finish")
        #endif
        UNUserNotificationCenter.current().delegate = self
        monitor.pathUpdateHandler = { _ in Task { @MainActor in Store.shared.networkRevision += 1 } }
        monitor.start(queue: DispatchQueue(label: "JIris.path"))
        if Store.shared.notificationsEnabled { application.registerForRemoteNotifications() }
        return true
    }
    func application(
        _ application: UIApplication, didRegisterForRemoteNotificationsWithDeviceToken deviceToken: Data
    ) {
        Store.shared.push = PushTarget(token: deviceToken.map { String(format: "%02x", $0) }.joined())
        Task { await Store.shared.refreshPush() }
    }
    // These two have a completion handler and are not async: Swift would call the handler of an async one on
    // a thread of its own, and UIKit ends the app when it does not come from the main thread.
    nonisolated func userNotificationCenter(
        _ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse,
        withCompletionHandler completionHandler: @escaping () -> Void
    ) {
        let id = response.notification.request.content.userInfo["event_id"] as? String
        nonisolated(unsafe) let done = completionHandler
        Task { @MainActor in
            if let id { Store.shared.pendingEvent = id }
            done()
        }
    }
    nonisolated func userNotificationCenter(
        _ center: UNUserNotificationCenter, willPresent notification: UNNotification,
        withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void
    ) { completionHandler([.banner, .sound]) }
}
