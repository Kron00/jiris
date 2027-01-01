import CryptoKit
import Foundation
import Security
import Synchronization

struct LocalAccess: Codable, Equatable {
    let addresses: [String]
    let fingerprint: String
    var remote: String?

    // Only a response received over the paired, pinned connection may
    // promote that session to the recorder's public HTTPS origin.
    func publicSession(for paired: Session) -> Session? {
        guard let pin = paired.fingerprint, Self.valid(pin),
            pin.lowercased() == fingerprint.lowercased(),
            let name = remote, name.utf8.count <= 253, name.contains("."),
            name.split(separator: ".", omittingEmptySubsequences: false).allSatisfy({ label in
                (1...63).contains(label.utf8.count) && label.first != "-" && label.last != "-"
                    && label.allSatisfy { $0.isASCII && ($0.isLetter || $0.isNumber || $0 == "-") }
            }), let server = API.address("https://" + name)
        else { return nil }
        return Session(server: server, token: paired.token, needsPassword: paired.needsPassword, local: self, tokenID: paired.tokenID)
    }

    static func valid(_ value: String) -> Bool {
        value.utf8.count == 64 && value.allSatisfy { $0.isASCII && $0.isHexDigit }
    }

    private enum ProbeResult {
        case timeout
        case tested(API?)
    }
    // No authorization on discovery probes. The winning session continues to
    // validate the leaf on every new TLS connection, even after a network change.
    func direct(for remote: API) async -> API? {
        guard Self.valid(fingerprint) else { return nil }
        return await withTaskGroup(of: ProbeResult.self) { group in
            for address in addresses.prefix(16) {
                guard let url = API.address("https://" + address) else { continue }
                group.addTask {
                    let client = API(
                        server: url, token: remote.token, fingerprint: fingerprint, publicServer: remote.server)
                    return .tested(await client.probe() ? client : nil)
                }
            }
            guard !addresses.isEmpty else { return nil }
            group.addTask {
                try? await Task.sleep(for: .seconds(1))
                return .timeout
            }
            defer { group.cancelAll() }
            for await result in group {
                switch result {
                case .timeout: return nil
                case .tested(let client): if let client { return client }
                }
            }
            return nil
        }
    }
}

struct StreamTaskHandler: Sendable {
    let onResponse: @Sendable (URLResponse) -> URLSession.ResponseDisposition
    let onData: @Sendable (Data) -> Void
    let onComplete: @Sendable ((any Error)?) -> Void
}

final class PinnedTransport: Sendable {
    private final class WeakBox: @unchecked Sendable { weak var value: PinnedTransport? }
    private static let pool = Mutex<[String: WeakBox]>([:])

    let session: URLSession
    let delegate: NoRedirect
    let fingerprint: String

    static func shared(_ fingerprint: String) -> PinnedTransport {
        let key = fingerprint.lowercased()
        return pool.withLock { map in
            if let existing = map[key]?.value { return existing }
            let created = PinnedTransport(key)
            let box = WeakBox()
            box.value = created
            map[key] = box
            return created
        }
    }

    init(_ fingerprint: String) {
        self.fingerprint = fingerprint.lowercased()
        let config = URLSessionConfiguration.ephemeral
        config.urlCache = nil
        config.requestCachePolicy = .reloadIgnoringLocalCacheData
        config.httpShouldSetCookies = false
        config.httpMaximumConnectionsPerHost = 24
        config.waitsForConnectivity = false
        let delegate = NoRedirect(pin: self.fingerprint)
        self.delegate = delegate
        session = URLSession(
            configuration: config, delegate: delegate,
            delegateQueue: NoRedirect.makeQueue("JIris.pinned"))
    }
    deinit { session.finishTasksAndInvalidate() }
}

final class NoRedirect: NSObject, URLSessionDataDelegate, Sendable {
    let pin: String?
    private let handlers = Mutex<[Int: StreamTaskHandler]>([:])

    init(pin: String? = nil) { self.pin = pin }

    static func makeQueue(_ name: String) -> OperationQueue {
        let queue = OperationQueue()
        queue.name = name
        queue.maxConcurrentOperationCount = 1
        queue.qualityOfService = .userInitiated
        return queue
    }

    func register(_ task: URLSessionDataTask, handler: StreamTaskHandler) {
        handlers.withLock { $0[task.taskIdentifier] = handler }
    }

    func unregister(_ taskIdentifier: Int) {
        _ = handlers.withLock { $0.removeValue(forKey: taskIdentifier) }
    }

    func urlSession(
        _ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest, completionHandler: @escaping @Sendable (URLRequest?) -> Void
    ) { completionHandler(nil) }

    func urlSession(
        _ session: URLSession, didReceive challenge: URLAuthenticationChallenge,
        completionHandler: @escaping @Sendable (URLSession.AuthChallengeDisposition, URLCredential?) -> Void
    ) {
        guard let pin else {
            completionHandler(.performDefaultHandling, nil)
            return
        }
        guard challenge.protectionSpace.authenticationMethod == NSURLAuthenticationMethodServerTrust,
            let trust = challenge.protectionSpace.serverTrust,
            let leaf = (SecTrustCopyCertificateChain(trust) as? [SecCertificate])?.first,
            Self.matches(SecCertificateCopyData(leaf) as Data, pin: pin)
        else {
            completionHandler(.cancelAuthenticationChallenge, nil)
            return
        }
        completionHandler(.useCredential, URLCredential(trust: trust))
    }

    func urlSession(
        _ session: URLSession, dataTask: URLSessionDataTask, didReceive response: URLResponse,
        completionHandler: @escaping @Sendable (URLSession.ResponseDisposition) -> Void
    ) {
        let handler = handlers.withLock { $0[dataTask.taskIdentifier] }
        completionHandler(handler?.onResponse(response) ?? .allow)
    }

    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive data: Data) {
        let handler = handlers.withLock { $0[dataTask.taskIdentifier] }
        handler?.onData(data)
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: (any Error)?) {
        let handler = handlers.withLock { $0.removeValue(forKey: task.taskIdentifier) }
        handler?.onComplete(error)
    }

    static func matches(_ data: Data, pin: String) -> Bool {
        let pinBytes = Array(pin.utf8)
        guard pinBytes.count == 64 else { return false }
        let digest = SHA256.hash(data: data)
        func hexValue(_ ascii: UInt8) -> UInt8? {
            switch ascii {
            case 48...57: ascii - 48 // '0'...'9'
            case 65...70: ascii - 55 // 'A'...'F'
            case 97...102: ascii - 87 // 'a'...'f'
            default: nil
            }
        }
        var idx = 0
        for byte in digest {
            guard let hi = hexValue(pinBytes[idx]), let lo = hexValue(pinBytes[idx + 1]),
                ((hi << 4) | lo) == byte
            else { return false }
            idx += 2
        }
        return true
    }
}

/// Never send a LAN assertion via the public origin, even if the public route is faster.
enum HomeNetwork {
    typealias Load = @Sendable (API, URLRequest) async throws -> (Data, HTTPURLResponse)

    static func check(_ session: Session, load: @escaping Load = { try await $0.data($1) }) async -> Bool {
        let deadline = ContinuousClock.now + .milliseconds(850)
        let servers: [URL]
        let pin: String
        if let paired = session.fingerprint {
            servers = [session.server]
            pin = paired
        } else if let local = session.local {
            servers = local.addresses.prefix(4).compactMap { API.address("https://" + $0) }
            pin = local.fingerprint
        } else { return false }
        guard !servers.isEmpty, LocalAccess.valid(pin), session.server.scheme == "https" else { return false }

        // The extension cannot wait for a cancelled DNS or TLS operation to unwind.
        let (results, continuation) = AsyncStream<Bool>.makeStream()
        let timeout = Task {
            try? await Task.sleep(until: deadline, tolerance: .zero, clock: .continuous)
            continuation.finish()
        }
        let report = PresenceReport(state: .home, source: .lan)
        let requests = servers.map { server in
            Task {
                do {
                    let api = API(server: server, token: session.token, fingerprint: pin)
                    let route = try Route<Presence>("me/presence", "PUT", report)
                    var request = try api.request(api.url(route.path), route.method)
                    request.httpBody = route.body
                    request.setValue("application/json", forHTTPHeaderField: "Content-Type")
                    request.allowsCellularAccess = false
                    request.timeoutInterval = 1
                    let (data, response) = try await load(api, request)
                    continuation.yield(response.statusCode == 200 &&
                        (try? API.decoder.decode(Presence.self, from: data))?.state == .home)
                } catch { continuation.yield(false) }
            }
        }
        defer {
            timeout.cancel()
            continuation.finish()
            for request in requests { request.cancel() }
        }
        for await success in results.prefix(servers.count) where success {
            return !Task.isCancelled && ContinuousClock.now < deadline
        }
        return false
    }
}
