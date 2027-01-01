import CoreLocation
import CryptoKit
import Foundation
import Observation
import UIKit

@MainActor @Observable final class PhonePresence: NSObject, CLLocationManagerDelegate {
    static let shared = PhonePresence()
    private static let key = "phonePresence"
    private static let condition = "home"

    private struct Saved: Codable {
        let owner: Data
        var home: HomeLocation?
        var state = PhoneState.unknown
        var pending: PresenceReport?
        var deleting = false

        static func owner(_ session: Session) -> Data {
            Data(SHA256.hash(data: Data(session.token.utf8)))
        }
    }

    typealias Send = @MainActor (API, PresenceReport?) async throws -> Void
    typealias Direct = @MainActor (Session, API) async -> API?

    private let makeManager: () -> CLLocationManager?
    private let defaults: UserDefaults
    private let send: Send
    private let direct: Direct
    private var retryRequested = false
    private var assertion: UIBackgroundTaskIdentifier = .invalid

    init(
        defaults: UserDefaults = .standard,
        makeManager: @escaping () -> CLLocationManager? = { CLLocationManager() },
        send: @escaping Send = { api, report in
            if let report {
                _ = try await api.send(Route<Presence>("me/presence", "PUT", report), timeout: 5)
            } else {
                _ = try await api.send(.delete("me/presence"), timeout: 5)
            }
        },
        direct: @escaping Direct = { session, origin in
            let current = Store.shared.api
            if current.token == session.token, current.transport != nil, current.publicServer == session.server {
                return current
            }
            return await session.local?.direct(for: origin)
        }
    ) {
        self.makeManager = makeManager
        self.defaults = defaults
        self.send = send
        self.direct = direct
        super.init()
    }

    var pending: PresenceReport? { saved?.pending }

    private var saved: Saved? {
        didSet {
            if let saved {
                defaults.set(try? JSONEncoder().encode(saved), forKey: Self.key)
            } else { defaults.removeObject(forKey: Self.key) }
        }
    }
    private var session: Session?
    private var service: CLServiceSession?
    private var watching: Task<Void, Never>?
    private(set) var sending: Task<Void, Never>?
    private var manager: CLLocationManager?
    private(set) var authorization = CLAuthorizationStatus.notDetermined
    private(set) var precise = false
    private var onFix: ((CLLocation) -> Void)?
    private var authorized: Bool { authorization == .authorizedAlways && precise }

    func launch() {
        guard let data = defaults.data(forKey: Self.key),
            let cached = try? JSONDecoder().decode(Saved.self, from: data),
            let session = Vault.read(), cached.owner == Saved.owner(session)
        else { return }
        self.session = session
        saved = cached
        if !cached.deleting { observeAuthorization() }
        retry()
    }

    func configure(_ settings: NotificationSettings, session: Session, prompt: Bool = false) {
        let owner = Saved.owner(session)
        if let saved, saved.owner != owner { clear() }
        self.session = session
        guard settings.quietWhenHome else {
            if prompt || (saved != nil && saved?.deleting == false) {
                stop()
                saved = Saved(owner: owner, deleting: true)
                retry()
            }
            return
        }
        let changed = saved?.home != settings.home || saved?.deleting != false
        if changed {
            stop()
            saved = Saved(owner: owner, home: settings.home)
        }
        observeAuthorization()
        if prompt && (authorization == .notDetermined || authorization == .authorizedWhenInUse) {
            manager?.requestAlwaysAuthorization()
        }
        if changed || prompt { foreground() }
    }

    private func observeAuthorization() {
        if manager == nil, let manager = makeManager() {
            self.manager = manager
            manager.delegate = self
        }
        if let manager { update(manager) }
    }

    nonisolated func locationManagerDidChangeAuthorization(_ manager: CLLocationManager) {
        Task { @MainActor in
            if let current = self.manager { update(current) }
        }
    }

    private func update(_ manager: CLLocationManager) {
        authorization = manager.authorizationStatus
        precise = manager.accuracyAuthorization == .fullAccuracy
        guard saved?.deleting == false else { return }
        guard authorized, let home = saved?.home else {
            let lost = watching != nil || saved?.state != .unknown
            stop()
            if lost { report(.unknown, source: .app) }
            return
        }
        guard watching == nil else { return }
        service = CLServiceSession(authorization: .always)
        let previous = cleanup
        watching = Task {
            await previous?.value
            guard !Task.isCancelled else { return }
            let monitor = await CLMonitor("JIrisHome")
            let region = CLMonitor.CircularGeographicCondition(
                center: .init(latitude: home.latitude, longitude: home.longitude), radius: Double(home.radiusM))
            let existing = await monitor.record(for: Self.condition)?.condition as? CLMonitor.CircularGeographicCondition
            if existing?.center.latitude != region.center.latitude || existing?.center.longitude != region.center.longitude
                || existing?.radius != region.radius {
                await monitor.add(region, identifier: Self.condition)
            }
            do {
                for try await event in await monitor.events {
                    guard !Task.isCancelled, authorized, event.identifier == Self.condition else { break }
                    report(Self.state(event.state), source: .fence)
                }
            } catch {
                if !Task.isCancelled { report(.unknown, source: .app) }
            }
            await monitor.remove(Self.condition)
            if !Task.isCancelled { watching = nil }
        }
    }

    static func state(_ value: CLMonitor.Event.State) -> PhoneState {
        switch value {
        case .satisfied: .home
        case .unsatisfied: .away
        default: .unknown
        }
    }

    private var cleanup: Task<Void, Never>?
    private func stop() {
        if let watching {
            watching.cancel()
            cleanup = watching
            self.watching = nil
        }
        service?.invalidate()
        service = nil
        onFix = nil
    }

    func clear() {
        stop()
        cancelUpload()
        session = nil
        saved = nil
        manager = nil
    }

    func foreground() {
        guard let saved, !saved.deleting else { retry(); return }
        report(authorized ? saved.state : .unknown, source: .app)
    }

    func report(_ state: PhoneState, source: PresenceReport.Source) {
        guard source != .lan, saved?.deleting == false else { return }
        // A newer fence state must still claim ownership if the app report is offline.
        let source: PresenceReport.Source = pending?.source == .app ? .app : source
        var next = saved
        next?.state = state
        next?.pending = PresenceReport(state: state, source: source)
        saved = next
        retry()
    }

    private func endAssertion() {
        let id = assertion
        assertion = .invalid
        if id != .invalid { UIApplication.shared.endBackgroundTask(id) }
    }

    private func cancelUpload() {
        sending?.cancel()
        sending = nil
        retryRequested = false
        endAssertion()
    }

    private func upload(_ report: PresenceReport?, session: Session) async throws {
        try Task.checkCancellation()
        // A fence exit can wake a suspended process whose selected route is still home Wi-Fi.
        let origin = API(server: session.server, token: session.token, fingerprint: session.fingerprint)
        do {
            try await send(origin, report)
        } catch {
            try Task.checkCancellation()
            if let status = (error as? APIError)?.status, (400..<500).contains(status) { throw error }
            guard session.fingerprint == nil, let local = await direct(session, origin) else { throw error }
            try Task.checkCancellation()
            try await send(local, report)
        }
    }

    func retry() {
        guard let item = saved, let session, item.deleting || item.pending != nil else { return }
        // Route selection can finish while a previous attempt is still in flight.
        guard sending == nil else {
            retryRequested = true
            return
        }
        assertion = UIApplication.shared.beginBackgroundTask { [weak self] in
            self?.cancelUpload()
        }
        sending = Task {
            defer {
                if !Task.isCancelled {
                    sending = nil
                    endAssertion()
                    if retryRequested {
                        retryRequested = false
                        retry()
                    }
                }
            }
            do {
                try await upload(item.pending, session: session)
                guard !Task.isCancelled else { return }
                if item.deleting {
                    if saved?.deleting == true { saved = nil }
                } else if let report = item.pending, pending == report {
                    saved?.pending = nil
                    // Only a fresh, independently pinned LAN proof restores trust after a missed challenge.
                    if report.source == .app { _ = await HomeNetwork.check(self.session ?? session) }
                }
            } catch {
                if !Task.isCancelled, (error as? APIError)?.status == 409, pending == item.pending {
                    saved?.pending = nil
                }
            }
        }
    }

    func locate(_ action: @escaping (CLLocation) -> Void) {
        guard authorized, saved?.home == nil, saved?.deleting == false else { return }
        onFix = action
        manager?.desiredAccuracy = kCLLocationAccuracyBest
        manager?.requestLocation()
    }

    nonisolated func locationManager(_ manager: CLLocationManager, didUpdateLocations locations: [CLLocation]) {
        guard let fix = locations.last else { return }
        Task { @MainActor in
            defer { onFix = nil }
            guard authorized, Self.usable(fix) else { return }
            onFix?(fix)
        }
    }

    static func usable(_ fix: CLLocation) -> Bool {
        fix.horizontalAccuracy > 0 && fix.horizontalAccuracy <= 50 && abs(fix.timestamp.timeIntervalSinceNow) < 30
    }

    nonisolated func locationManager(_ manager: CLLocationManager, didFailWithError error: Error) {
        Task { @MainActor in onFix = nil }
    }
}
