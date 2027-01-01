import Foundation
import Network
import Observation
import Synchronization
import UIKit
import UserNotifications

struct LaunchSnapshot: Sendable {
    let session: Session?
    let cameras: [Camera]
    let ordered: [Camera]
    let user: User?
    let firstStill: UIImage?
}

/// Runs Keychain read, cached camera-list load, parallel still decoding, and
/// raw HTTP live-stream prewarm off the main thread starting in `Entry.main()`.
final class LaunchBootstrap: @unchecked Sendable {
    static let shared = LaunchBootstrap()

    private struct State {
        var scene = false
        var expired = false
        var started = false
        var snapshot: LaunchSnapshot?
        var onReady: (@Sendable (LaunchSnapshot) -> Void)?
    }

    private let state = Mutex(State())

    static func initialVisibleItems(
        cameras: [Camera], defaults: UserDefaults = .standard
    ) -> (ordered: [Camera], items: [(id: String, width: Int)]) {
        let ordered = Store.orderedCameras(cameras, defaults: defaults)
        let rawSize = defaults.object(forKey: "wall.size") as? Int
        let size = rawSize.flatMap(WallSize.init(rawValue:)) ?? .large
        let items: [(id: String, width: Int)]
        switch size {
        case .large:
            items = ordered.prefix(4).map { ($0.id, 960) }
        case .featured:
            items = ordered.prefix(5).enumerated().map { index, cam in (cam.id, index == 0 ? 960 : 560) }
        case .grid:
            items = ordered.prefix(6).map { ($0.id, 560) }
        }
        return (ordered, items)
    }

    func sceneConnected() { state.withLock { $0.scene = true } }

    func guardLaunch(after delay: DispatchTimeInterval = .seconds(3),
                     cancel: @escaping @Sendable () -> Void = { PrewarmedStreamHub.shared.cancelAll() }) {
        DispatchQueue.global(qos: .utility).asyncAfter(deadline: .now() + delay) { [self] in
            let expired = state.withLock {
                $0.expired = !$0.scene
                return $0.expired
            }
            if expired { cancel() }
        }
    }

    func start() {
        let shouldStart = state.withLock { s -> Bool in
            if s.started { return false }
            s.started = true
            return true
        }
        guard shouldStart else { return }
        guardLaunch()

        #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
            let args = ProcessInfo.processInfo.arguments
            if args.contains("-mock") {
                if !args.contains("-measure-wall") {
                    publish(LaunchSnapshot(session: nil, cameras: [], ordered: [], user: nil, firstStill: nil))
                    return
                }
                let mockSession = Store.mockServerURL.map {
                    Session(server: $0, token: "admin", needsPassword: false)
                }
                DispatchQueue.global(qos: .userInteractive).async { [self] in
                    self.runBackground(preloadedSession: mockSession)
                }
                return
            }
        #endif

        DispatchQueue.global(qos: .userInteractive).async { [self] in
            self.runBackground(preloadedSession: nil)
        }
    }

    func consume(_ onReady: @escaping @Sendable (LaunchSnapshot) -> Void) -> LaunchSnapshot? {
        start()
        return state.withLock { s in
            if let snapshot = s.snapshot { return snapshot }
            s.onReady = onReady
            return nil
        }
    }

    private func runBackground(preloadedSession: Session?) {
        let session: Session?
        if let preloadedSession {
            session = preloadedSession
        } else {
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("keychain start")
            #endif
            session = Vault.read()
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("keychain end")
            #endif
        }

        guard let session, !session.needsPassword else {
            publish(LaunchSnapshot(session: session, cameras: [], ordered: [], user: nil, firstStill: nil))
            return
        }

        let origin = API(server: session.server, token: session.token, fingerprint: session.fingerprint)
        let savedCameras = Frames.loadCamerasSync(session.token)
        let savedUser = Frames.loadUserSync(session.token)
        if !savedCameras.isEmpty {
            let (ordered, items) = Self.initialVisibleItems(cameras: savedCameras)
            let visibleCameras = Array(ordered.prefix(items.count))
            // Decode all visible stills first so LaunchSnapshot is ready with zero contention.
            Frames.preloadParallel(session.token, items: items)
            publish(
                LaunchSnapshot(
                    session: session, cameras: savedCameras, ordered: ordered, user: savedUser, firstStill: nil))
            // Immediately connect and pre-decode live sub streams off the main thread while UIKit finishes boot.
            DispatchQueue.global(qos: .userInitiated).async {
                guard !self.state.withLock({ $0.expired }) else { return }
                PrewarmedStreamHub.shared.prewarm(api: origin, cameras: visibleCameras)
                if self.state.withLock({ $0.expired }) { PrewarmedStreamHub.shared.cancelAll() }
            }
            // Warm disk-cached Events list + top 3 thumbnails off the main thread so
            // tapping the Events tab right after launch renders immediately.
            DispatchQueue.global(qos: .utility).async {
                Frames.warmEventsFromDisk(session.token)
            }
            if session.server.scheme == "https", session.fingerprint == nil, let local = session.local {
                Task.detached(priority: .userInitiated) {
                    if let home = await local.direct(for: origin) {
                        await MainActor.run { Store.shared.adoptDirect(home, for: session) }
                    }
                }
            }
        } else {
            let firstStill = Frames.preloadFirstSync(session.token)
            publish(
                LaunchSnapshot(
                    session: session, cameras: [], ordered: [], user: savedUser, firstStill: firstStill))
        }
    }

    private func publish(_ snapshot: LaunchSnapshot) {
        let callback: (@Sendable (LaunchSnapshot) -> Void)? = state.withLock { s in
            s.snapshot = snapshot
            let cb = s.onReady
            s.onReady = nil
            return cb
        }
        callback?(snapshot)
    }
}

@MainActor @Observable final class Store {
    static let shared = Store()
    var session: Session?
    var bootstrapping = false
    var wallPresented = false
    @ObservationIgnored let streams = StreamPool()
    @ObservationIgnored var pipStreamKey: StreamKey?
    @ObservationIgnored weak var review: ReviewDeck?
    // Start decoding while SwiftUI builds the first scene. A new login must
    // never inherit a previous session's still.
    @ObservationIgnored private(set) var initialStill: LaunchStill?
    @ObservationIgnored private(set) var launchOrdered: [Camera] = []
    var showingLaunchStill = false
    init() {
        if let snapshot = LaunchBootstrap.shared.consume({ snapshot in
            Task { @MainActor in Store.shared.applyBootstrap(snapshot) }
        }) {
            applyBootstrap(snapshot)
        } else {
            bootstrapping = true
        }
    }
    func applyBootstrap(_ snapshot: LaunchSnapshot) {
        if let token = snapshot.session?.token { Frames.activateToken(token) }
        session = snapshot.session
        if session == nil && !isolatedTest {
            UNUserNotificationCenter.current().setNotificationCategories([])
        }
        bootstrapping = false
        guard let session = snapshot.session, !session.needsPassword else { return }
        let origin = API(server: session.server, token: session.token, fingerprint: session.fingerprint)
        if !snapshot.cameras.isEmpty {
            cameras = snapshot.cameras
            launchOrdered = snapshot.ordered.isEmpty ? snapshot.cameras : snapshot.ordered
            user = snapshot.user
            showingLaunchStill = false
        } else {
            if let firstStill = snapshot.firstStill {
                initialStill = LaunchStill(preloaded: firstStill)
            } else {
                initialStill = LaunchStill(api: origin)
            }
            showingLaunchStill = true
        }
    }
    func markWallPresented() {
        guard !wallPresented else { return }
        if session != nil { streams.adoptPrewarmed(api: api) }
        wallPresented = true
    }
    func adoptDirect(_ home: API, for saved: Session) {
        guard session == saved, direct == nil else { return }
        setDirect(home)
    }
    nonisolated static func orderedCameras(_ list: [Camera], defaults: UserDefaults = .standard) -> [Camera] {
        guard let data = defaults.data(forKey: "wall.order"), !data.isEmpty,
            let ids = try? JSONDecoder().decode([String].self, from: data), !ids.isEmpty
        else { return list }
        let byID = Dictionary(uniqueKeysWithValues: list.map { ($0.id, $0) })
        let idSet = Set(ids)
        return ids.compactMap { byID[$0] } + list.filter { !idSet.contains($0.id) }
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
    struct EventUpdate: Equatable, Sendable {
        let event: Event
        let preserveUserFlags: Bool
    }

    var revision = 0
    var eventsRevision = 0
    private(set) var eventUpdateRevision = 0
    private(set) var thumbnailGeneration: [String: Int] = [:]
    @ObservationIgnored private(set) var recentEventUpdates: [(seq: Int, update: EventUpdate)] = []

    func bumpThumbnailGeneration(_ id: String) {
        thumbnailGeneration[id, default: 0] &+= 1
    }

    func recordEventUpdate(_ event: Event, preserveUserFlags: Bool) {
        eventUpdateRevision &+= 1
        recentEventUpdates.append((eventUpdateRevision, EventUpdate(event: event, preserveUserFlags: preserveUserFlags)))
        if recentEventUpdates.count > 64 {
            recentEventUpdates.removeFirst(recentEventUpdates.count - 64)
        }
    }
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
        nonisolated static var mockServerURL: URL? {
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
        LinkQuality.shared.reset()
        if next != nil { PrewarmedStreamHub.shared.cancelAll() }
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
            Frames.activateToken(value.token)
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
        PrewarmedStreamHub.shared.cancelAll()
        streams.stopAll()
        pipStreamKey = nil
        clearNotifications()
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
        Frames.cancelAllEventFetches()
        recentEventUpdates.removeAll()
        thumbnailGeneration.removeAll()
        if let token {
            Frames.revokeToken(token)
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
        let items = await Vault.pendingAsync()
        for item in items where !revoking.contains(item) {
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
        eventsRevision += 1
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
            if session == saved, controls, profiles != modes { profiles = modes }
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
    var notificationSettings: NotificationSettings?
    var updatingNotifications = false
    var notificationRevision = 0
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
        defer {
            if !Task.isCancelled && session?.token == saved.token { PhonePresence.shared.retry() }
        }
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
        let persisted = isolatedTest ? nil : await Vault.readAsync()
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
                        if event == "event.updated",
                            let parsed = try? API.decoder.decode(Event.self, from: Data(payload.utf8))
                        {
                            if parsed.endedAt == nil {
                                // Ongoing event may have a sharper thumbnail on the server.
                                Frames.invalidateEvent(token: client.token, id: parsed.id)
                                bumpThumbnailGeneration(parsed.id)
                            }
                            recordEventUpdate(parsed, preserveUserFlags: parsed.endedAt == nil)
                            revision += 1
                        } else if event.hasPrefix("event.") {
                            if event == "event.ended",
                                let parsed = try? API.decoder.decode(Event.self, from: Data(payload.utf8))
                            {
                                Frames.invalidateEvent(token: client.token, id: parsed.id)
                                bumpThumbnailGeneration(parsed.id)
                            }
                            revision += 1
                            eventsRevision += 1
                        } else if event.hasPrefix("system.") || event.hasPrefix("update.") {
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
    private final class PathFlag: Sendable { let seen = Mutex(false) }
    private let initialPath = PathFlag()
    func application(
        _ application: UIApplication,
        didFinishLaunchingWithOptions options: [UIApplication.LaunchOptionsKey: Any]? = nil
    ) -> Bool {
        #if JIRIS_METRICS && targetEnvironment(simulator)
            Diagnostics.mark("did finish")
        #endif
        UNUserNotificationCenter.current().delegate = self
        if !Store.shared.isolatedTest { PhonePresence.shared.launch() }
        let flag = initialPath
        monitor.pathUpdateHandler = { _ in
            let isChange = flag.seen.withLock { seen -> Bool in
                if !seen {
                    seen = true
                    return false
                }
                return true
            }
            guard isChange else { return }
            Task { @MainActor in
                Store.shared.networkRevision += 1
                PhonePresence.shared.retry()
            }
        }
        let pathQueue = DispatchQueue(label: "JIris.path")
        let pathMonitor = monitor
        pathQueue.async { pathMonitor.start(queue: pathQueue) }
        if UserDefaults.standard.bool(forKey: "notifications") { application.registerForRemoteNotifications() }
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
        let content = response.notification.request.content
        let action = response.actionIdentifier
        let id = content.userInfo["event_id"] as? String
        let camera = content.userInfo["camera_id"] as? String
        let aps = content.userInfo["aps"] as? [String: Any]
        let alert = aps?["alert"] as? [String: Any]
        let name = (alert?["loc-args"] as? [String])?.first
        nonisolated(unsafe) let done = completionHandler
        Task { @MainActor in
            let background = UIApplication.shared.beginBackgroundTask(expirationHandler: nil)
            defer {
                if background != .invalid { UIApplication.shared.endBackgroundTask(background) }
                done()
            }
            await EventActions.handle(action: action, event: id, camera: camera, name: name,
                                      open: { Store.shared.pendingEvent = $0 })
        }
    }
    nonisolated func userNotificationCenter(
        _ center: UNUserNotificationCenter, willPresent notification: UNNotification,
        withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void
    ) { completionHandler(EventActions.presentation(notification.request.content.interruptionLevel)) }
}
