import CryptoKit
import Foundation
import ImageIO
import Synchronization
import UIKit

// Start once, before the first scene. If decoding has already completed, the
// initial view can render the image without scheduling a second layout.
final class LaunchStill: Sendable {
    private final class Box: Sendable { let image = Mutex<UIImage?>(nil) }
    private let value = Box()
    let task: Task<UIImage?, Never>
    var ready: UIImage? { value.image.withLock { $0 } }

    init(preloaded image: UIImage) {
        value.image.withLock { $0 = image }
        task = Task { image }
    }

    init(api: API) {
        task = Task.detached(priority: .userInitiated) { [value] in
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("decode start")
                defer { Diagnostics.mark("decode end") }
            #endif
            let decoded = await Frames.first(api)
            value.image.withLock { $0 = decoded }
            return decoded
        }
    }
}

/// Coalesces duplicate event-thumbnail downloads, enforces adaptive concurrency
/// so slow links fill top-to-bottom instead of stalling all cards, and preserves
/// an in-flight wall prefetch for a short handoff grace window when the user taps
/// the Events tab.
actor EventFetchPool {
    static let shared = EventFetchPool()

    struct Key: Hashable, Sendable {
        let token: String
        let id: String
        let width: Int
        var generation: UInt64 = 0
    }

    struct Payload: Sendable {
        let bytes: Data
        let boxHeader: String?
        let width: Int
        let cacheable: Bool
    }

    private final class Flight {
        let id = UUID()
        var waiters = Set<UUID>()
        var interactiveWaiters = Set<UUID>()
        var queueID: UUID?
        var task: Task<Payload, Error>?
        var graceTask: Task<Void, Never>?
        var started = false
        let fetch: @Sendable () async throws -> Payload

        init(fetch: @escaping @Sendable () async throws -> Payload) {
            self.fetch = fetch
        }
    }

    private struct Queued {
        let id: UUID
        var interactive: Bool
        let continuation: CheckedContinuation<Bool, Error>
    }

    private var flights: [Key: Flight] = [:]
    private var activeInteractive = 0
    private var activeBackground = 0
    private var waitQueue: [Queued] = []

    private var interactiveLimit: Int { LinkQuality.shared.isConstrained ? 2 : 4 }

    func fetch(
        key: Key,
        interactive: Bool,
        perform: @escaping @Sendable () async throws -> Payload
    ) async throws -> Payload {
        let flight: Flight
        if let existing = flights[key] {
            flight = existing
            flight.graceTask?.cancel()
            flight.graceTask = nil
            // Promote a queued background prefetch immediately if the user tapped Events.
            if interactive, let qid = flight.queueID,
                let idx = waitQueue.firstIndex(where: { $0.id == qid }), !waitQueue[idx].interactive
            {
                waitQueue[idx].interactive = true
                pump()
            }
        } else {
            let created = Flight(fetch: perform)
            flights[key] = created
            flight = created
        }

        let flightID = flight.id
        let waiterID = UUID()
        flight.waiters.insert(waiterID)
        if interactive { flight.interactiveWaiters.insert(waiterID) }

        if flight.task == nil {
            let isInteractive = !flight.interactiveWaiters.isEmpty
            flight.task = Task.detached(priority: isInteractive ? .userInitiated : .utility) {
                try await EventFetchPool.shared.runFlight(
                    key: key, flightID: flightID, initialInteractive: isInteractive)
            }
        }

        let sharedTask = flight.task!
        return try await withTaskCancellationHandler {
            let result = try await sharedTask.value
            releaseWaiter(key: key, flightID: flightID, waiterID: waiterID, completed: true)
            return result
        } onCancel: {
            Task {
                await EventFetchPool.shared.releaseWaiter(
                    key: key, flightID: flightID, waiterID: waiterID, completed: false)
            }
        }
    }

    private func runFlight(key: Key, flightID: UUID, initialInteractive: Bool) async throws -> Payload {
        guard let flight = flights[key], flight.id == flightID else { throw CancellationError() }
        let fetchClosure = flight.fetch
        let usedInteractive: Bool
        do {
            usedInteractive = try await acquireSlot(key: key, flightID: flightID, interactive: initialInteractive)
        } catch {
            if let current = flights[key], current.id == flightID {
                current.graceTask?.cancel()
                flights.removeValue(forKey: key)
            }
            throw error
        }
        if let current = flights[key], current.id == flightID {
            current.started = true
        }
        defer { releaseSlot(interactive: usedInteractive) }
        do {
            let payload = try await fetchClosure()
            if let current = flights[key], current.id == flightID {
                current.graceTask?.cancel()
                flights.removeValue(forKey: key)
            }
            return payload
        } catch {
            if let current = flights[key], current.id == flightID {
                current.graceTask?.cancel()
                flights.removeValue(forKey: key)
            }
            throw error
        }
    }

    private func releaseWaiter(key: Key, flightID: UUID, waiterID: UUID, completed: Bool) {
        guard let flight = flights[key], flight.id == flightID else { return }
        guard flight.waiters.remove(waiterID) != nil else { return }
        flight.interactiveWaiters.remove(waiterID)
        guard !completed, flight.waiters.isEmpty else { return }
        if !flight.started {
            // Still waiting in the queue; cancel immediately so it never takes a slot.
            flight.task?.cancel()
            flights.removeValue(forKey: key)
            return
        }
        // Keep an already-downloading thumbnail alive briefly so tapping Events
        // mid-prefetch inherits the in-progress transfer instead of restarting it.
        flight.graceTask?.cancel()
        flight.graceTask = Task {
            try? await Task.sleep(for: .milliseconds(450))
            guard !Task.isCancelled else { return }
            self.expireFlight(key: key, flightID: flightID)
        }
    }

    private func expireFlight(key: Key, flightID: UUID) {
        guard let flight = flights[key], flight.id == flightID, flight.waiters.isEmpty else { return }
        flight.task?.cancel()
        flights.removeValue(forKey: key)
    }

    /// Cancels only background-only prefetches for an invalidated event so active
    /// interactive downloads (visible cards or EventView opened from a notification)
    /// finish cleanly instead of failing.
    func cancelBackground(token: String, id: String) {
        for (key, flight) in flights
            where key.token == token && key.id == id && flight.interactiveWaiters.isEmpty
        {
            flight.graceTask?.cancel()
            flight.task?.cancel()
            flights.removeValue(forKey: key)
        }
    }

    func cancelBackground() {
        for (key, flight) in flights where flight.interactiveWaiters.isEmpty {
            flight.graceTask?.cancel()
            flight.task?.cancel()
            flights.removeValue(forKey: key)
        }
    }

    func cancelAll() {
        for (_, flight) in flights {
            flight.graceTask?.cancel()
            flight.task?.cancel()
        }
        flights.removeAll()
        let pending = waitQueue
        waitQueue.removeAll()
        for entry in pending {
            entry.continuation.resume(throwing: CancellationError())
        }
    }

    private func acquireSlot(key: Key, flightID: UUID, interactive: Bool) async throws -> Bool {
        let wantInteractive = interactive
            || (flights[key]?.id == flightID && !(flights[key]?.interactiveWaiters.isEmpty ?? true))
        if canStart(interactive: wantInteractive) {
            if wantInteractive { activeInteractive += 1 } else { activeBackground += 1 }
            return wantInteractive
        }
        let id = UUID()
        if let flight = flights[key], flight.id == flightID {
            flight.queueID = id
        }
        defer {
            if let flight = flights[key], flight.id == flightID, flight.queueID == id {
                flight.queueID = nil
            }
        }
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { continuation in
                if Task.isCancelled {
                    continuation.resume(throwing: CancellationError())
                    return
                }
                let effective = interactive
                    || (flights[key]?.id == flightID && !(flights[key]?.interactiveWaiters.isEmpty ?? true))
                if canStart(interactive: effective) {
                    if effective { activeInteractive += 1 } else { activeBackground += 1 }
                    continuation.resume(returning: effective)
                    return
                }
                waitQueue.append(Queued(id: id, interactive: effective, continuation: continuation))
            }
        } onCancel: {
            Task { await EventFetchPool.shared.cancelQueued(id: id) }
        }
    }

    private func cancelQueued(id: UUID) {
        guard let idx = waitQueue.firstIndex(where: { $0.id == id }) else { return }
        let removed = waitQueue.remove(at: idx)
        removed.continuation.resume(throwing: CancellationError())
    }

    private func canStart(interactive: Bool) -> Bool {
        if interactive {
            return activeInteractive < interactiveLimit
        }
        let hasInteractiveWaiting = waitQueue.contains(where: \.interactive)
        return !hasInteractiveWaiting && activeBackground < 1 && activeInteractive == 0
    }

    private func releaseSlot(interactive: Bool) {
        if interactive {
            activeInteractive = max(0, activeInteractive - 1)
        } else {
            activeBackground = max(0, activeBackground - 1)
        }
        pump()
    }

    private func pump() {
        while !waitQueue.isEmpty {
            if activeInteractive < interactiveLimit,
                let idx = waitQueue.firstIndex(where: \.interactive)
            {
                let next = waitQueue.remove(at: idx)
                activeInteractive += 1
                next.continuation.resume(returning: true)
                continue
            }
            if activeBackground < 1 && activeInteractive == 0,
                let idx = waitQueue.firstIndex(where: { !$0.interactive })
            {
                let next = waitQueue.remove(at: idx)
                activeBackground += 1
                next.continuation.resume(returning: false)
                continue
            }
            break
        }
    }
}

enum Frames {
    // Scoped by login token so switching accounts never reveals another wall.
    private static let memory = Mutex<[String: [String: UIImage]]>([:])
    private static let eventPageMemory = Mutex<[String: EventPage]>([:])

    private struct EventPicKey: Hashable, Sendable {
        let token: String
        let id: String
        let style: DetectionPicture.Style
    }

    private struct EventGenKey: Hashable, Sendable {
        let token: String
        let id: String
    }

    private struct EventPicEntry: Sendable {
        let picture: DetectionPicture
        let pixelWidth: Int
        var lastUsed: UInt64
        let expiresAt: Double?
    }

    private struct EventPicCacheState: Sendable {
        var entries: [EventPicKey: EventPicEntry] = [:]
        var generations: [EventGenKey: UInt64] = [:]
        var tick: UInt64 = 0
    }

    private struct TokenCacheState: Sendable {
        var generations: [String: UInt64] = [:]
        var revoked: Set<String> = []
    }

    private static let eventPicMemory = Mutex(EventPicCacheState())
    private static let tokenState = Mutex(TokenCacheState())
    private static let eventMemoryLimit = 48
    private static let eventDiskLimitBytes = 40 * 1024 * 1024
    static let ephemeralEventTTL: Double = 6.0
    private static let eventDiskQueue = DispatchQueue(label: "JIris.events.disk", qos: .utility)

    nonisolated static var isMockSession: Bool {
        #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
            return ProcessInfo.processInfo.arguments.contains("-mock")
        #else
            return false
        #endif
    }

    static func activateToken(_ token: String) {
        tokenState.withLock { state in
            state.revoked.remove(token)
            state.generations[token, default: 0] &+= 1
        }
    }

    static func revokeToken(_ token: String) {
        tokenState.withLock { state in
            state.revoked.insert(token)
            state.generations[token, default: 0] &+= 1
        }
        clearMemory(token)
    }

    static func tokenGeneration(_ token: String) -> UInt64? {
        tokenState.withLock { state in
            guard !state.revoked.contains(token) else { return nil }
            return state.generations[token, default: 0]
        }
    }

    private static func isTokenValid(_ token: String, expected: UInt64) -> Bool {
        tokenState.withLock { state in
            !state.revoked.contains(token) && state.generations[token, default: 0] == expected
        }
    }

    static func currentEventGeneration(token: String, id: String) -> UInt64 {
        eventPicMemory.withLock { $0.generations[EventGenKey(token: token, id: id), default: 0] }
    }

    static func directory(_ token: String) -> URL {
        let name = SHA256.hash(data: Data(token.utf8)).map { String(format: "%02x", $0) }.joined()
        return URL.cachesDirectory.appending(path: "JIris").appending(path: name)
    }

    static func preloaded(_ token: String?, id: String) -> UIImage? {
        guard let token else { return nil }
        return memory.withLock { $0[token]?[id] }
    }

    static func rememberMemory(_ token: String, id: String, image: UIImage) {
        memory.withLock { map in
            var perUser = map[token] ?? [:]
            perUser[id] = image
            map[token] = perUser
        }
    }

    static func clearMemory(_ token: String? = nil) {
        tokenState.withLock { state in
            if let token {
                state.generations[token, default: 0] &+= 1
            } else {
                for key in state.generations.keys {
                    state.generations[key, default: 0] &+= 1
                }
            }
        }
        memory.withLock { map in
            if let token { map.removeValue(forKey: token) } else { map.removeAll() }
        }
        eventPageMemory.withLock { map in
            if let token { map.removeValue(forKey: token) } else { map.removeAll() }
        }
        eventPicMemory.withLock { state in
            if let token {
                state.entries = state.entries.filter { $0.key.token != token }
                for key in state.generations.keys where key.token == token {
                    state.generations[key, default: 0] &+= 1
                }
            } else {
                state.entries.removeAll()
                for key in state.generations.keys {
                    state.generations[key, default: 0] &+= 1
                }
            }
        }
    }

    static func cancelBackgroundEventFetches() {
        Task { await EventFetchPool.shared.cancelBackground() }
    }

    static func cancelAllEventFetches() {
        Task { await EventFetchPool.shared.cancelAll() }
    }

    // MARK: - Event Page Cache

    static func preloadedEventPage(_ token: String?) -> EventPage? {
        guard let token else { return nil }
        return eventPageMemory.withLock { $0[token] }
    }

    static func rememberEventPage(_ token: String, page: EventPage) {
        eventPageMemory.withLock { $0[token] = page }
    }

    static func loadEventPageSync(_ token: String) -> EventPage? {
        guard !isMockSession else { return nil }
        let file = directory(token).appending(path: ".events.json")
        guard let data = try? Data(contentsOf: file),
            let page = try? JSONDecoder().decode(EventPage.self, from: data)
        else { return nil }
        rememberEventPage(token, page: page)
        return page
    }

    @concurrent static func saveEventPage(_ token: String, page: EventPage) async {
        guard let tokenGen = tokenGeneration(token) else { return }
        rememberEventPage(token, page: page)
        guard !isMockSession, let data = try? JSONEncoder().encode(page) else { return }
        let folder = directory(token)
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            eventDiskQueue.async {
                defer { continuation.resume() }
                guard isTokenValid(token, expected: tokenGen) else { return }
                try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
                try? data.write(to: folder.appending(path: ".events.json"), options: [.atomic, .completeFileProtection])
            }
        }
    }

    /// Loads cached event list and decodes the top 3 cached event thumbnails from disk
    /// off the main thread during launch so tapping Events immediately is 0 ms.
    static func warmEventsFromDisk(_ token: String) {
        guard !isMockSession, let tokenGen = tokenGeneration(token), let page = loadEventPageSync(token) else { return }
        for event in page.events.prefix(3) where event.id.isIdentifier {
            guard isTokenValid(token, expected: tokenGen) else { return }
            if cachedEventMemory(token: token, id: event.id, style: .outline, minPixels: 320) != nil { continue }
            let eventGen = currentEventGeneration(token: token, id: event.id)
            guard let disk = readEventDisk(token: token, id: event.id),
                let source = CGImageSourceCreateWithData(disk.bytes as CFData, nil)
            else { continue }
            let target = max(320, min(960, disk.storedWidth > 0 ? disk.storedWidth : 640))
            if let decoded = DetectionPicture.decode(
                source, boxHeader: disk.boxHeader, word: event.label,
                maxPixels: target, displayWidth: 370, style: .outline
            ) {
                rememberEventPicture(
                    token: token, id: event.id, style: .outline,
                    picture: decoded, pixelWidth: decoded.image.width,
                    cacheable: true, expectedGeneration: eventGen, expectedTokenGeneration: tokenGen)
            }
        }
    }

    // MARK: - Event Picture Cache

    /// Picks a bandwidth-efficient target width matching server resize buckets.
    nonisolated static func eventTargetPixels(points: CGFloat, scale: CGFloat, constrained: Bool) -> Int {
        if points <= 160 {
            return constrained ? 320 : 480
        }
        if points <= 480 {
            return constrained ? 640 : 960
        }
        return constrained ? 960 : min(1600, max(960, Int(points * scale)))
    }

    static func cachedEventMemory(
        token: String?, id: String, style: DetectionPicture.Style, minPixels: Int = 0,
        now: Double = CFAbsoluteTimeGetCurrent()
    ) -> DetectionPicture? {
        guard let token else { return nil }
        let key = EventPicKey(token: token, id: id, style: style)
        return eventPicMemory.withLock { state in
            guard var entry = state.entries[key] else { return nil }
            if let expiresAt = entry.expiresAt, now >= expiresAt {
                state.entries.removeValue(forKey: key)
                return nil
            }
            guard entry.pixelWidth >= minPixels else { return nil }
            state.tick &+= 1
            entry.lastUsed = state.tick
            state.entries[key] = entry
            return entry.picture
        }
    }

    /// Returns any decoded event picture in RAM (prefers outline card picture) so
    /// EventView renders immediately on Frame 1 with its detection focus bounds.
    static func anyCachedEventMemory(
        token: String?, id: String, now: Double = CFAbsoluteTimeGetCurrent()
    ) -> DetectionPicture? {
        guard let token else { return nil }
        return eventPicMemory.withLock { state in
            for style: DetectionPicture.Style in [.outline, .tagged, .notification] {
                let key = EventPicKey(token: token, id: id, style: style)
                if var entry = state.entries[key] {
                    if let expiresAt = entry.expiresAt, now >= expiresAt {
                        state.entries.removeValue(forKey: key)
                        continue
                    }
                    state.tick &+= 1
                    entry.lastUsed = state.tick
                    state.entries[key] = entry
                    return entry.picture
                }
            }
            return nil
        }
    }

    @discardableResult
    static func rememberEventPicture(
        token: String, id: String, style: DetectionPicture.Style, picture: DetectionPicture,
        pixelWidth: Int, cacheable: Bool,
        expectedGeneration: UInt64? = nil,
        expectedTokenGeneration: UInt64? = nil,
        now: Double = CFAbsoluteTimeGetCurrent()
    ) -> Bool {
        if let expectedTokenGeneration, !isTokenValid(token, expected: expectedTokenGeneration) {
            return false
        }
        let key = EventPicKey(token: token, id: id, style: style)
        let genKey = EventGenKey(token: token, id: id)
        return eventPicMemory.withLock { state in
            if let expectedGeneration, state.generations[genKey, default: 0] != expectedGeneration {
                return false
            }
            state.tick &+= 1
            if let existing = state.entries[key] {
                let existingExpired = existing.expiresAt.map { now >= $0 } ?? false
                if !existingExpired && existing.pixelWidth > pixelWidth && (existing.expiresAt == nil || !cacheable) {
                    return false
                }
            }
            let expiresAt: Double? = cacheable ? nil : (now + ephemeralEventTTL)
            state.entries[key] = EventPicEntry(
                picture: picture, pixelWidth: pixelWidth, lastUsed: state.tick, expiresAt: expiresAt)
            while state.entries.count > eventMemoryLimit {
                guard let oldest = state.entries.min(by: { $0.value.lastUsed < $1.value.lastUsed })?.key else {
                    break
                }
                state.entries.removeValue(forKey: oldest)
            }
            return true
        }
    }

    static func invalidateEvent(token: String?, id: String) {
        guard let token, id.isIdentifier else { return }
        eventPicMemory.withLock { state in
            state.generations[EventGenKey(token: token, id: id), default: 0] &+= 1
            for style: DetectionPicture.Style in [.outline, .tagged, .notification] {
                state.entries.removeValue(forKey: EventPicKey(token: token, id: id, style: style))
            }
        }
        Task { await EventFetchPool.shared.cancelBackground(token: token, id: id) }
        guard !isMockSession else { return }
        let file = eventDiskFile(token: token, id: id)
        eventDiskQueue.async {
            try? FileManager.default.removeItem(at: file)
        }
    }

    private static let diskMagic = Data("JIMG".utf8)

    private static func eventDiskFile(token: String, id: String) -> URL {
        directory(token).appending(path: "events").appending(path: id + ".jimg")
    }

    private static func readEventDisk(token: String, id: String) -> (bytes: Data, boxHeader: String?, storedWidth: Int)? {
        guard id.isIdentifier else { return nil }
        let file = eventDiskFile(token: token, id: id)
        guard let data = try? Data(contentsOf: file), data.count >= 8,
            data.prefix(4) == diskMagic
        else { return nil }
        let storedWidth = (Int(data[4]) << 8) | Int(data[5])
        let boxLen = (Int(data[6]) << 8) | Int(data[7])
        let headerEnd = 8 + boxLen
        guard headerEnd < data.count else { return nil }
        let boxHeader: String? = boxLen > 0
            ? String(decoding: data[8..<headerEnd], as: UTF8.self)
            : nil
        return (Data(data[headerEnd...]), boxHeader, storedWidth)
    }

    static func writeEventDisk(
        token: String, id: String, bytes: Data, boxHeader: String?, storedWidth: Int,
        expectedGeneration: UInt64? = nil, expectedTokenGeneration: UInt64? = nil
    ) {
        guard !isMockSession, id.isIdentifier, !bytes.isEmpty, bytes.count <= 2 * 1024 * 1024 else { return }
        guard let capturedTokenGen = expectedTokenGeneration ?? tokenGeneration(token) else { return }
        let capturedEventGen = expectedGeneration ?? currentEventGeneration(token: token, id: id)
        let folder = directory(token).appending(path: "events")
        let file = folder.appending(path: id + ".jimg")
        let boxData = Data((boxHeader ?? "").utf8)
        guard boxData.count <= Int(UInt16.max) else { return }
        let clampedWidth = min(Int(UInt16.max), max(0, storedWidth))
        eventDiskQueue.async {
            guard isTokenValid(token, expected: capturedTokenGen),
                currentEventGeneration(token: token, id: id) == capturedEventGen
            else { return }
            if let existing = try? Data(contentsOf: file), existing.count >= 8, existing.prefix(4) == diskMagic {
                let existingWidth = (Int(existing[4]) << 8) | Int(existing[5])
                let existingBoxLen = (Int(existing[6]) << 8) | Int(existing[7])
                let existingBox: String? = (existingBoxLen > 0 && 8 + existingBoxLen <= existing.count)
                    ? String(decoding: existing[8..<(8 + existingBoxLen)], as: UTF8.self)
                    : nil
                // Never overwrite a sharper cached thumbnail with a smaller one if the box is unchanged.
                if (existingWidth == 0 || (clampedWidth > 0 && existingWidth >= clampedWidth)) && existingBox == boxHeader {
                    return
                }
            }
            try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
            var out = Data(capacity: 8 + boxData.count + bytes.count)
            out.append(diskMagic)
            out.append(UInt8((clampedWidth >> 8) & 0xFF))
            out.append(UInt8(clampedWidth & 0xFF))
            out.append(UInt8((boxData.count >> 8) & 0xFF))
            out.append(UInt8(boxData.count & 0xFF))
            out.append(boxData)
            out.append(bytes)
            try? out.write(to: file, options: [.atomic, .completeFileProtection])
            pruneEventDisk(folder: folder, limitBytes: eventDiskLimitBytes)
        }
    }

    private static func pruneEventDisk(folder: URL, limitBytes: Int) {
        let fm = FileManager.default
        let keys: Set<URLResourceKey> = [.fileSizeKey, .contentModificationDateKey]
        guard let urls = try? fm.contentsOfDirectory(at: folder, includingPropertiesForKeys: Array(keys)) else {
            return
        }
        var items: [(url: URL, size: Int, date: Date)] = []
        var total = 0
        for url in urls {
            guard let values = try? url.resourceValues(forKeys: keys), let size = values.fileSize else { continue }
            total += size
            items.append((url, size, values.contentModificationDate ?? .distantPast))
        }
        guard total > limitBytes else { return }
        let target = limitBytes * 80 / 100
        items.sort { $0.date < $1.date }
        for item in items {
            if total <= target { break }
            try? fm.removeItem(at: item.url)
            total -= item.size
        }
    }

    // MARK: - Camera Still Cache

    static func preload(_ api: API, ids: [String], width: Int = 1120) {
        guard let token = api.token, !ids.isEmpty else { return }
        for (index, id) in ids.enumerated() where id.isIdentifier {
            Task.detached(priority: .userInitiated) {
                #if JIRIS_METRICS && targetEnvironment(simulator)
                    if index == 0 { Diagnostics.mark("decode start") }
                #endif
                let file = directory(token).appending(path: id)
                if let data = try? Data(contentsOf: file), let image = decode(data, width: width) {
                    rememberMemory(token, id: id, image: image)
                }
                #if JIRIS_METRICS && targetEnvironment(simulator)
                    if index == 0 { Diagnostics.mark("decode end") }
                #endif
            }
        }
    }

    /// Decodes the initial visible stills in parallel on background threads.
    /// Must only be called off the main thread (during LaunchBootstrap).
    static func preloadParallel(_ token: String, items: [(id: String, width: Int)]) {
        let valid = items.filter { $0.id.isIdentifier }
        guard !valid.isEmpty else { return }
        let folder = directory(token)
        #if JIRIS_METRICS && targetEnvironment(simulator)
            Diagnostics.mark("decode start")
            defer { Diagnostics.mark("decode end") }
        #endif
        if valid.count == 1 {
            let item = valid[0]
            if let data = try? Data(contentsOf: folder.appending(path: item.id)),
                let image = decode(data, width: item.width)
            {
                rememberMemory(token, id: item.id, image: image)
            }
            return
        }
        DispatchQueue.concurrentPerform(iterations: valid.count) { index in
            let item = valid[index]
            if let data = try? Data(contentsOf: folder.appending(path: item.id)),
                let image = decode(data, width: item.width)
            {
                rememberMemory(token, id: item.id, image: image)
            }
        }
    }

    /// Decodes `.first` synchronously on a background thread when `.cameras.json` is absent.
    static func preloadFirstSync(_ token: String, width: Int = 960) -> UIImage? {
        let folder = directory(token)
        guard let id = try? String(contentsOf: folder.appending(path: ".first"), encoding: .utf8),
            id.isIdentifier,
            let data = try? Data(contentsOf: folder.appending(path: id)),
            let image = decode(data, width: width)
        else { return nil }
        rememberMemory(token, id: id, image: image)
        return image
    }

    static func loadCamerasSync(_ token: String) -> [Camera] {
        let file = directory(token).appending(path: ".cameras.json")
        guard let data = try? Data(contentsOf: file),
            let cameras = try? JSONDecoder().decode([Camera].self, from: data)
        else { return [] }
        return cameras
    }

    @concurrent static func saveCameras(_ token: String, cameras: [Camera]) async {
        guard let tokenGen = tokenGeneration(token), let data = try? JSONEncoder().encode(cameras) else { return }
        let folder = directory(token)
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            eventDiskQueue.async {
                defer { continuation.resume() }
                guard isTokenValid(token, expected: tokenGen) else { return }
                try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
                try? data.write(to: folder.appending(path: ".cameras.json"), options: [.atomic, .completeFileProtection])
            }
        }
    }

    static func loadUserSync(_ token: String) -> User? {
        let file = directory(token).appending(path: ".user.json")
        guard let data = try? Data(contentsOf: file),
            let user = try? JSONDecoder().decode(User.self, from: data)
        else { return nil }
        return user
    }

    @concurrent static func saveUser(_ token: String, user: User) async {
        guard let tokenGen = tokenGeneration(token), let data = try? JSONEncoder().encode(user) else { return }
        let folder = directory(token)
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            eventDiskQueue.async {
                defer { continuation.resume() }
                guard isTokenValid(token, expected: tokenGen) else { return }
                try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
                try? data.write(to: folder.appending(path: ".user.json"), options: [.atomic, .completeFileProtection])
            }
        }
    }

    @concurrent static func rememberFirst(_ api: API, id: String) async {
        guard let token = api.token, id.isIdentifier, let tokenGen = tokenGeneration(token) else { return }
        let folder = directory(token)
        let bytes = Data(id.utf8)
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            eventDiskQueue.async {
                defer { continuation.resume() }
                guard isTokenValid(token, expected: tokenGen) else { return }
                try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
                try? bytes.write(
                    to: folder.appending(path: ".first"), options: [.atomic, .completeFileProtection])
            }
        }
    }

    @concurrent static func first(_ api: API) async -> UIImage? {
        guard let token = api.token,
            let id = try? String(contentsOf: directory(token).appending(path: ".first"), encoding: .utf8)
        else { return nil }
        return await cached(api, id: id, width: 1120)
    }

    static func drainDiskQueue() async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            eventDiskQueue.async { continuation.resume() }
        }
    }

    @concurrent static func clear(_ token: String) async {
        clearMemory(token)
        await EventFetchPool.shared.cancelAll()
        let folder = directory(token)
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            eventDiskQueue.async {
                try? FileManager.default.removeItem(at: folder)
                continuation.resume()
            }
        }
    }

    @concurrent static func cached(_ api: API, id: String, width: Int) async -> UIImage? {
        guard let token = api.token, id.isIdentifier else { return nil }
        if let hit = preloaded(token, id: id) { return hit }
        let file = directory(token).appending(path: id)
        guard let data = try? Data(contentsOf: file), let image = decode(data, width: width) else { return nil }
        rememberMemory(token, id: id, image: image)
        return image
    }

    @concurrent static func snapshot(_ api: API, id: String, width: Int, at: Date? = nil) async throws -> UIImage? {
        let tokenGen = api.token.flatMap { tokenGeneration($0) }
        var query = [URLQueryItem(name: "width", value: String(min(1920, max(64, width))))]
        if let at { query.append(.init(name: "at", value: at.ISO8601Format())) }
        let data = try await api.image("cameras/\(id)/snapshot", query: query)
        try Task.checkCancellation()
        guard let image = decode(data, width: width) else { return nil }
        if at == nil, let token = api.token, let tokenGen, id.isIdentifier, isTokenValid(token, expected: tokenGen) {
            rememberMemory(token, id: id, image: image)
            let folder = directory(token)
            eventDiskQueue.async {
                guard isTokenValid(token, expected: tokenGen) else { return }
                try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
                try? data.write(to: folder.appending(path: id), options: [.atomic, .completeFileProtection])
            }
        }
        return image
    }

    @concurrent static func event(
        _ api: API, id: String, label: String, points: CGFloat, scale: CGFloat, showTag: Bool = true,
        background: Bool = false
    ) async throws -> DetectionPicture? {
        guard id.isIdentifier else { return nil }
        let constrained = LinkQuality.shared.isConstrained
        let targetPixels = eventTargetPixels(points: points, scale: scale, constrained: constrained)
        let minAccept = points <= 160 ? 240 : (points <= 480 ? 540 : 800)

        let style: DetectionPicture.Style = showTag ? .tagged : .outline
        let tokenGen = api.token.flatMap { tokenGeneration($0) }
        let eventGen = api.token.map { currentEventGeneration(token: $0, id: id) }

        if let token = api.token,
            let cached = cachedEventMemory(token: token, id: id, style: style, minPixels: minAccept)
        {
            return cached
        }

        if let token = api.token, let tokenGen, let eventGen, !isMockSession,
            let disk = readEventDisk(token: token, id: id),
            disk.storedWidth == 0 || disk.storedWidth >= minAccept
        {
            try Task.checkCancellation()
            if let source = CGImageSourceCreateWithData(disk.bytes as CFData, nil),
                let decoded = DetectionPicture.decode(
                    source, boxHeader: disk.boxHeader, word: label,
                    maxPixels: targetPixels, displayWidth: points, style: style
                )
            {
                rememberEventPicture(
                    token: token, id: id, style: style, picture: decoded,
                    pixelWidth: decoded.image.width, cacheable: true,
                    expectedGeneration: eventGen, expectedTokenGeneration: tokenGen)
                return decoded
            }
        }

        let serverWidth = targetPixels < 1600 ? targetPixels : 0
        var query: [URLQueryItem] = []
        if serverWidth > 0 {
            query.append(.init(name: "width", value: String(serverWidth)))
        }
        var request = try api.request(api.url("events/\(id)/thumbnail", query))
        request.timeoutInterval = background ? 20 : 15

        let payload: EventFetchPool.Payload
        if let token = api.token {
            let key = EventFetchPool.Key(
                token: token, id: id, width: serverWidth, generation: eventGen ?? 0)
            let reqCopy = request
            payload = try await EventFetchPool.shared.fetch(key: key, interactive: !background) {
                let (bytes, response) = try await api.data(reqCopy)
                let box = response.value(forHTTPHeaderField: "Jiris-Box")
                let cacheControl = response.value(forHTTPHeaderField: "Cache-Control") ?? ""
                return EventFetchPool.Payload(
                    bytes: bytes, boxHeader: box, width: serverWidth,
                    cacheable: cacheControl.contains("max-age") && !cacheControl.contains("no-store"))
            }
        } else {
            let (bytes, response) = try await api.data(request)
            payload = EventFetchPool.Payload(
                bytes: bytes, boxHeader: response.value(forHTTPHeaderField: "Jiris-Box"),
                width: serverWidth, cacheable: false)
        }
        try Task.checkCancellation()
        guard let source = CGImageSourceCreateWithData(payload.bytes as CFData, nil),
            let decoded = DetectionPicture.decode(
                source, boxHeader: payload.boxHeader, word: label,
                maxPixels: targetPixels, displayWidth: points, style: style
            )
        else { return nil }
        if let token = api.token, let tokenGen, let eventGen {
            let stored = rememberEventPicture(
                token: token, id: id, style: style, picture: decoded,
                pixelWidth: decoded.image.width, cacheable: payload.cacheable,
                expectedGeneration: eventGen, expectedTokenGeneration: tokenGen)
            if stored && payload.cacheable {
                writeEventDisk(
                    token: token, id: id, bytes: payload.bytes, boxHeader: payload.boxHeader,
                    storedWidth: decoded.image.width,
                    expectedGeneration: eventGen, expectedTokenGeneration: tokenGen)
            }
        }
        return decoded
    }

    @concurrent static func thumbnail(_ api: API, path: String, width: Int) async throws -> UIImage? {
        let data = try await api.image(path)
        try Task.checkCancellation()
        return decode(data, width: width)
    }

    private static func decode(_ data: Data, width: Int) -> UIImage? {
        let options: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceShouldCacheImmediately: true,
            kCGImageSourceThumbnailMaxPixelSize: max(1, width),
        ]
        guard let source = CGImageSourceCreateWithData(data as CFData, nil),
            let image = CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary)
        else { return nil }
        return UIImage(cgImage: image)
    }
}
