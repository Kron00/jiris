import Foundation
import ImageIO
import Synchronization
import UniformTypeIdentifiers
import UserNotifications

struct AlertThumbnailResponse: Sendable {
    let data: Data
    let response: HTTPURLResponse
    let usedLocal: Bool
}

/// Races pinned home-LAN endpoints and the public server concurrently with a tight wall-clock
/// deadline so home Wi-Fi alerts arrive in tens of milliseconds without slowing cellular alerts
/// or letting a dead cellular link hold an urgent notification hostage.
enum AlertThumbnailFetcher {
    /// Hard wall-clock budget before delivering the text-only alert immediately.
    static let defaultBudget: Duration = .milliseconds(3500)

    /// Cap each in-memory thumbnail fetch at 4 MiB so concurrent candidates stay well inside
    /// the iOS Notification Service Extension's 24 MiB memory limit.
    static let maxResponseBytes = 4 * 1024 * 1024

    /// Retains the active pinned transport in-process across rapid back-to-back notifications so
    /// `PinnedTransport`'s weak pool does not tear down a warm local TLS+HTTP/2 connection right
    /// after each alert finishes.
    private static let warmTransport = Mutex<PinnedTransport?>(nil)

    static func retainWarmTransport(for session: Session) {
        let fingerprint = session.fingerprint ?? session.local?.fingerprint
        guard let fingerprint, LocalAccess.valid(fingerprint) else {
            clearWarmTransport()
            return
        }
        let key = fingerprint.lowercased()
        warmTransport.withLock { current in
            if current?.fingerprint == key { return }
            current = PinnedTransport.shared(key)
        }
    }

    static func clearWarmTransport() {
        warmTransport.withLock { $0 = nil }
    }

    struct Candidate: Sendable {
        let api: API
        let url: URL
        let isLocal: Bool
    }

    static func candidates(for session: Session, path: String, event: String) -> [Candidate] {
        var list: [Candidate] = []
        if let local = session.local, LocalAccess.valid(local.fingerprint),
            session.fingerprint == nil, session.server.scheme == "https"
        {
            for address in local.addresses.prefix(4) {
                guard let base = API.address("https://" + address),
                    let url = PushInfo.thumbnail(path, event: event, server: base)
                else { continue }
                list.append(Candidate(api: API(server: base, fingerprint: local.fingerprint), url: url, isLocal: true))
            }
        }
        if let remoteURL = PushInfo.thumbnail(path, event: event, server: session.server) {
            let api = API(server: session.server, fingerprint: session.fingerprint)
            list.append(Candidate(api: api, url: remoteURL, isLocal: session.fingerprint != nil))
        }
        return list
    }

    /// Streams the thumbnail with high task priority and aborts immediately if the response exceeds `limit`.
    static func defaultLoad(
        api: API, url: URL, timeout: TimeInterval, limit: Int = maxResponseBytes
    ) async throws -> (Data, URLResponse) {
        let req = try api.alertRequest(url, timeout: timeout)

        final class Transfer: @unchecked Sendable {
            private struct State {
                var response: HTTPURLResponse?
                var data = Data()
                var failed: (any Error)?
                var continuation: CheckedContinuation<(Data, URLResponse), any Error>?
                var task: URLSessionDataTask?
                var cancelled = false
                var finished = false
            }
            private let state = Mutex(State())
            private let limit: Int

            init(limit: Int) { self.limit = limit }

            func start(api: API, request: URLRequest, continuation: CheckedContinuation<(Data, URLResponse), any Error>) {
                let task = api.streamTask(
                    request,
                    priority: URLSessionTask.highPriority,
                    onResponse: { [self] response in
                        self.handleResponse(response)
                    },
                    onData: { [self] chunk in
                        self.handleData(chunk)
                    },
                    onComplete: { [self] error in
                        self.handleComplete(error)
                    }
                )
                let cancelled = state.withLock { s -> Bool in
                    if s.cancelled || s.finished {
                        s.finished = true
                        return true
                    }
                    s.continuation = continuation
                    s.task = task
                    return false
                }
                if cancelled {
                    (api.transport?.delegate ?? API.networkDelegate).unregister(task.taskIdentifier)
                    task.cancel()
                    continuation.resume(throwing: CancellationError())
                } else {
                    task.resume()
                }
            }

            func cancel() {
                let (task, cont) = state.withLock {
                    s -> (URLSessionDataTask?, CheckedContinuation<(Data, URLResponse), any Error>?) in
                    s.cancelled = true
                    guard !s.finished else { return (nil, nil) }
                    s.finished = true
                    let c = s.continuation
                    let t = s.task
                    s.continuation = nil
                    s.task = nil
                    s.data.removeAll(keepingCapacity: false)
                    return (t, c)
                }
                task?.cancel()
                cont?.resume(throwing: CancellationError())
            }

            private func handleResponse(_ response: URLResponse) -> URLSession.ResponseDisposition {
                guard let http = response as? HTTPURLResponse else {
                    state.withLock { $0.failed = APIError("response") }
                    return .cancel
                }
                guard (200..<300).contains(http.statusCode) else {
                    state.withLock { $0.failed = APIError("http", http.statusCode) }
                    return .cancel
                }
                if response.expectedContentLength > Int64(limit) {
                    state.withLock { $0.failed = APIError("too_large") }
                    return .cancel
                }
                state.withLock { s in
                    s.response = http
                    if response.expectedContentLength > 0 {
                        s.data.reserveCapacity(min(limit, Int(response.expectedContentLength)))
                    }
                }
                return .allow
            }

            private func handleData(_ chunk: Data) {
                let taskToCancel = state.withLock { s -> URLSessionDataTask? in
                    if s.failed != nil { return s.task }
                    if s.data.count + chunk.count > limit {
                        s.failed = APIError("too_large")
                        s.data.removeAll(keepingCapacity: false)
                        return s.task
                    }
                    s.data.append(chunk)
                    return nil
                }
                taskToCancel?.cancel()
            }

            private func handleComplete(_ error: (any Error)?) {
                let outcome = state.withLock {
                    s -> (CheckedContinuation<(Data, URLResponse), any Error>?, Result<(Data, URLResponse), any Error>)? in
                    guard !s.finished else { return nil }
                    s.finished = true
                    let cont = s.continuation
                    s.continuation = nil
                    s.task = nil
                    if let failure = s.failed {
                        return (cont, .failure(failure))
                    }
                    if let error {
                        return (cont, .failure(error))
                    }
                    guard let response = s.response else {
                        return (cont, .failure(APIError("response")))
                    }
                    let payload = s.data
                    s.data = Data()
                    return (cont, .success((payload, response)))
                }
                guard let (cont, result) = outcome, let cont else { return }
                cont.resume(with: result)
            }
        }

        let transfer = Transfer(limit: limit)
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { continuation in
                transfer.start(api: api, request: req, continuation: continuation)
            }
        } onCancel: {
            transfer.cancel()
        }
    }

    private enum RaceOutcome: Sendable {
        case hit(AlertThumbnailResponse)
        case miss
        case expired
    }

    static func fetch(
        session: Session,
        path: String,
        event: String,
        budget: Duration = defaultBudget,
        maxBytes: Int = maxResponseBytes,
        loader: (@Sendable (API, URL, TimeInterval) async throws -> (Data, URLResponse))? = nil
    ) async -> AlertThumbnailResponse? {
        retainWarmTransport(for: session)
        let targets = candidates(for: session, path: path, event: event)
        guard !targets.isEmpty else { return nil }
        let components = budget.components
        let timeoutSeconds = max(0.2, Double(components.seconds) + Double(components.attoseconds) / 1e18)
        let load: @Sendable (API, URL, TimeInterval) async throws -> (Data, URLResponse) = loader ?? { api, url, timeout in
            try await defaultLoad(api: api, url: url, timeout: timeout, limit: maxBytes)
        }

        return await withTaskGroup(of: RaceOutcome.self) { group in
            for target in targets {
                group.addTask(priority: .userInitiated) {
                    do {
                        let (data, response) = try await load(target.api, target.url, timeoutSeconds)
                        let http = try API.validate(response, data: data)
                        guard !data.isEmpty, data.count <= maxBytes else { return .miss }
                        return .hit(AlertThumbnailResponse(data: data, response: http, usedLocal: target.isLocal))
                    } catch {
                        return .miss
                    }
                }
            }
            group.addTask(priority: .userInitiated) {
                try? await Task.sleep(for: budget)
                return .expired
            }
            var remaining = targets.count
            defer { group.cancelAll() }
            for await outcome in group {
                switch outcome {
                case .hit(let result):
                    return result
                case .expired:
                    return nil
                case .miss:
                    remaining -= 1
                    if remaining == 0 { return nil }
                }
            }
            return nil
        }
    }
}

/// Both the timeout and the image task may finish an alert. Only the winner owns the content.
final class AlertDelivery: Sendable {
    // 960 px aligns with 1/2-scale DCT subsampling of 1920x1080 snapshots (and 1/4 of 4K),
    // cutting ImageIO decode+encode latency by ~2.5x while staying crisp in expanded previews.
    private static let maxPixels = 960
    private static let jpegQuality = 0.85

    private struct Pending: @unchecked Sendable {
        var quiet = false
        let content: UNMutableNotificationContent
        let send: (UNNotificationContent) -> Void
    }
    private let pending: Mutex<Pending?>

    init(content: UNMutableNotificationContent, send: @escaping (UNNotificationContent) -> Void) {
        pending = Mutex(Pending(content: content, send: send))
    }

    func checkHome(session: Session,
                   load: @escaping HomeNetwork.Load = { try await $0.data($1) }) async {
        let requested = pending.withLock { $0?.content.userInfo["quiet_if_home"] as? Bool == true }
        guard requested, await HomeNetwork.check(session, load: load) else { return }
        pending.withLock { $0?.quiet = true }
    }

    func finish(_ image: UNNotificationAttachment? = nil, expired: Bool = false) {
        let item = pending.withLock { value in
            defer { value = nil }
            return value
        }
        guard let item else {
            if let image { try? FileManager.default.removeItem(at: image.url) }
            return
        }
        if let image { item.content.attachments = [image] }
        if item.quiet && !expired {
            item.content.sound = nil
            item.content.interruptionLevel = .passive
        }
        item.send(item.content)
    }

    func deliver(data: Data, response: URLResponse, event: String, word: String?) {
        let output = URL.temporaryDirectory.appending(path: UUID().uuidString + ".jpg")
        do {
            guard data.count <= AlertThumbnailFetcher.maxResponseBytes else {
                throw APIError("too_large")
            }
            let http = try API.validate(response, data: data)
            let options = [kCGImageSourceShouldCache: false] as CFDictionary
            guard let source = CGImageSourceCreateWithData(data as CFData, options) else {
                throw APIError("response")
            }
            var attachmentOptions = try Self.prepare(
                source, output: output, response: http, word: word
            ) { destination in
                try data.write(to: destination)
            }
            attachmentOptions[UNNotificationAttachmentOptionsTypeHintKey] = UTType.jpeg.identifier
            let attachment = try UNNotificationAttachment(identifier: event, url: output, options: attachmentOptions)
            finish(attachment)
        } catch {
            try? FileManager.default.removeItem(at: output)
            finish()
        }
    }

    func deliver(file: URL, response: URLResponse, event: String, word: String?) {
        defer { try? FileManager.default.removeItem(at: file) }
        let output = URL.temporaryDirectory.appending(path: UUID().uuidString + ".jpg")
        do {
            let http = try API.validate(response)
            let options = [kCGImageSourceShouldCache: false] as CFDictionary
            guard let source = CGImageSourceCreateWithURL(file as CFURL, options) else {
                throw APIError("response")
            }
            var attachmentOptions = try Self.prepare(
                source, output: output, response: http, word: word
            ) { destination in
                try FileManager.default.moveItem(at: file, to: destination)
            }
            attachmentOptions[UNNotificationAttachmentOptionsTypeHintKey] = UTType.jpeg.identifier
            let attachment = try UNNotificationAttachment(identifier: event, url: output, options: attachmentOptions)
            finish(attachment)
        } catch {
            try? FileManager.default.removeItem(at: output)
            finish()
        }
    }

    private static func isValidJPEG(_ source: CGImageSource) -> Bool {
        guard CGImageSourceGetType(source) as String? == UTType.jpeg.identifier,
            let properties = CGImageSourceCopyPropertiesAtIndex(source, 0, nil) as? [CFString: Any],
            let width = properties[kCGImagePropertyPixelWidth] as? Int,
            let height = properties[kCGImagePropertyPixelHeight] as? Int
        else { return false }
        return width > 0 && height > 0
    }

    static func prepare(
        _ source: CGImageSource,
        output: URL,
        response: HTTPURLResponse,
        word: String?,
        writeOriginal: (URL) throws -> Void
    ) throws -> [AnyHashable: Any] {
        guard CGImageSourceGetType(source) as String? == UTType.jpeg.identifier else {
            throw APIError("response")
        }
        let needsMark = word != nil && word != "motion"
            && DetectionBox(response.value(forHTTPHeaderField: "Jiris-Box")) != nil
        if !needsMark {
            // Skip full bitmap decompression when no bounding box needs to be drawn.
            guard isValidJPEG(source) else { throw APIError("response") }
            try writeOriginal(output)
            return [:]
        }
        guard let picture = DetectionPicture.decode(
            source, response: response, word: word, maxPixels: Self.maxPixels, displayWidth: 350, style: .notification)
        else { throw APIError("response") }

        if let preview = picture.preview,
            let target = CGImageDestinationCreateWithURL(output as CFURL, UTType.jpeg.identifier as CFString, 1, nil)
        {
            CGImageDestinationAddImage(
                target, picture.image,
                [kCGImageDestinationLossyCompressionQuality: Self.jpegQuality] as CFDictionary)
            if CGImageDestinationFinalize(target) {
                return [UNNotificationAttachmentOptionsThumbnailClippingRectKey: preview.dictionaryRepresentation]
            }
            try? FileManager.default.removeItem(at: output)
        }
        // Older recorders, motion, bad geometry and rendering failures still get the original photo.
        try writeOriginal(output)
        return [:]
    }
}
