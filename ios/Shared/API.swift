import Foundation
import Synchronization

/// Tracks measured network latency, downlink throughput, and 4K main-stream health
/// so video streams and background scrub fetches adapt automatically on slow links.
final class LinkQuality: @unchecked Sendable {
    static let shared = LinkQuality()

    private struct State: Sendable {
        var smoothedRTT: Double?
        var estimatedMbps: Double?
        var mainDifficultyUntil: Double = 0
        var lastSampleWall: Double = 0
    }

    private let state = Mutex(State())
    let constrainedRTTThreshold: Double
    let constrainedMbpsThreshold: Double
    let mainCooldownSeconds: Double

    init(
        constrainedRTTThreshold: Double = 0.080,
        constrainedMbpsThreshold: Double = 7.5,
        mainCooldownSeconds: Double = 45.0
    ) {
        self.constrainedRTTThreshold = constrainedRTTThreshold
        self.constrainedMbpsThreshold = constrainedMbpsThreshold
        self.mainCooldownSeconds = mainCooldownSeconds
    }

    func reset() {
        state.withLock { $0 = State() }
    }

    func recordResponse(ttfb: Double, now: Double = CFAbsoluteTimeGetCurrent()) {
        guard ttfb > 0, ttfb < 15.0 else { return }
        state.withLock { s in
            if let prev = s.smoothedRTT {
                let alpha = ttfb > prev ? 0.55 : 0.30
                s.smoothedRTT = prev * (1 - alpha) + ttfb * alpha
            } else {
                s.smoothedRTT = ttfb
            }
            s.lastSampleWall = now
        }
    }

    func recordThroughput(bytes: Int, elapsed: Double, now: Double = CFAbsoluteTimeGetCurrent()) {
        guard bytes >= 24_000, elapsed >= 0.012 else { return }
        let mbps = (Double(bytes) * 8.0) / (elapsed * 1_000_000.0)
        guard mbps > 0.05, mbps < 10_000 else { return }
        state.withLock { s in
            if let prev = s.estimatedMbps {
                let alpha = mbps < prev ? 0.55 : 0.30
                s.estimatedMbps = prev * (1 - alpha) + mbps * alpha
            } else {
                s.estimatedMbps = mbps
            }
            s.lastSampleWall = now
        }
    }

    func recordMainDifficulty(now: Double = CFAbsoluteTimeGetCurrent()) {
        state.withLock { s in
            s.mainDifficultyUntil = max(s.mainDifficultyUntil, now + mainCooldownSeconds)
            s.lastSampleWall = now
        }
    }

    func recordMainHealthy() {
        state.withLock { s in
            s.mainDifficultyUntil = 0
        }
    }

    func isConstrained(now: Double = CFAbsoluteTimeGetCurrent()) -> Bool {
        state.withLock { s in
            if s.mainDifficultyUntil > now { return true }
            if let mbps = s.estimatedMbps, mbps < constrainedMbpsThreshold { return true }
            if let rtt = s.smoothedRTT, rtt >= constrainedRTTThreshold { return true }
            return false
        }
    }

    var isConstrained: Bool { isConstrained(now: CFAbsoluteTimeGetCurrent()) }

    func canProbeMain(now: Double = CFAbsoluteTimeGetCurrent()) -> Bool {
        state.withLock { s in
            guard s.mainDifficultyUntil <= now else { return false }
            if let mbps = s.estimatedMbps, mbps < 3.0 { return false }
            return true
        }
    }

    var estimatedMbps: Double? { state.withLock { $0.estimatedMbps } }
    var smoothedRTT: Double? { state.withLock { $0.smoothedRTT } }
}

struct APIError: Error, Decodable {
    let code: String
    var status: Int?
    init(_ code: String, _ status: Int? = nil) {
        self.code = code
        self.status = status
    }
}

struct Session: Codable, Equatable {
    let server: URL
    let token: String
    var needsPassword: Bool
    var fingerprint: String?
    var local: LocalAccess?
    var tokenID: String?
}
struct PairLink: Equatable {
    var server: URL
    let code: String
    let fingerprint: String?
    init?(_ url: URL) {
        guard let components = URLComponents(url: url, resolvingAgainstBaseURL: false),
            components.scheme == "jiris", components.host == "pair",
            let host = components.queryItems?.first(where: { $0.name == "host" })?.value,
            !host.isEmpty, host.allSatisfy({ $0.isLetter || $0.isNumber || ".-:".contains($0) }),
            let server = URL(string: "https://" + host), server.host != nil,
            let code = components.queryItems?.first(where: { $0.name == "code" })?.value, !code.isEmpty
        else { return nil }
        let pins = (components.queryItems ?? []).filter { $0.name == "fp" }
        guard pins.isEmpty || (pins.count == 1 && LocalAccess.valid(pins[0].value ?? "")) else { return nil }
        fingerprint = pins.first?.value
        self.server = server
        self.code = code
    }
}

struct Route<Result: Decodable> {
    let path, method: String
    var query: [URLQueryItem]
    var body: Data?
    init(_ path: String, method: String = "GET", query: [URLQueryItem] = []) {
        self.path = path
        self.method = method
        self.query = query
    }
    init(_ path: String, _ method: String, _ input: some Encodable) throws {
        self.init(path, method: method)
        let encoder = JSONEncoder()
        encoder.keyEncodingStrategy = .convertToSnakeCase
        encoder.dateEncodingStrategy = .iso8601
        body = try encoder.encode(input)
    }
}
extension Route where Result == Grant {
    static func signIn(_ input: SignIn) throws -> Self {
        try .init(input.code == nil ? "login" : "pair", "POST", input)
    }
}
extension Route where Result == Empty {
    static func password(_ value: Password) throws -> Self { try .init("me/password", "PUT", value) }
    static func delete(_ path: String) -> Self { .init(path, method: "DELETE") }
    static func post(_ path: String) -> Self { .init(path, method: "POST") }
}
extension URL {
    var recorderName: String {
        (host ?? "") + (port.map { ":\($0)" } ?? "")
    }
    func sameOrigin(_ other: URL) -> Bool {
        scheme == other.scheme && host == other.host && port == other.port && user == nil && password == nil
    }
}
struct API: Equatable, Sendable {
    let server: URL
    let token: String?
    let publicServer: URL?
    let transport: PinnedTransport?
    var connection: URLSession { transport?.session ?? Self.network }
    init(server: URL, token: String? = nil, fingerprint: String? = nil, publicServer: URL? = nil) {
        self.server = server
        self.token = token
        self.publicServer = publicServer ?? (fingerprint == nil ? server : nil)
        transport = fingerprint.map(PinnedTransport.shared)
    }
    static func == (lhs: API, rhs: API) -> Bool {
        lhs.server == rhs.server && lhs.token == rhs.token
            && lhs.transport?.fingerprint == rhs.transport?.fingerprint && lhs.publicServer == rhs.publicServer
    }
    func probe() async -> Bool {
        guard transport != nil, server.scheme == "https" else { return false }
        var req = URLRequest(url: url("health"))
        req.timeoutInterval = 1
        return (try? await data(req)) != nil
    }
    static let networkDelegate = NoRedirect()
    static let network: URLSession = {
        let config = URLSessionConfiguration.ephemeral
        config.urlCache = nil
        config.requestCachePolicy = .reloadIgnoringLocalCacheData
        config.httpMaximumConnectionsPerHost = 24
        config.httpShouldSetCookies = false
        config.waitsForConnectivity = false
        return URLSession(
            configuration: config, delegate: networkDelegate,
            delegateQueue: NoRedirect.makeQueue("JIris.network"))
    }()
    static var decoder: JSONDecoder {
        let d = JSONDecoder()
        d.keyDecodingStrategy = .convertFromSnakeCase
        d.dateDecodingStrategy = .custom { decoder in
            let text = try decoder.singleValueContainer().decode(String.self)
            if let date = try? Date(text, strategy: .iso8601) { return date }
            return try Date(text, strategy: .iso8601.time(includingFractionalSeconds: true))
        }
        return d
    }
    func url(_ path: String, _ query: [URLQueryItem] = []) -> URL {
        let base = server.appending(path: "api/v1").appending(path: path)
        return query.isEmpty ? base : base.appending(queryItems: query)
    }
    func request(_ url: URL, _ method: String = "GET") throws -> URLRequest {
        guard url.sameOrigin(server) else { throw APIError("origin") }
        var req = URLRequest(url: url)
        req.httpMethod = method
        if let token { req.setValue("Bearer " + token, forHTTPHeaderField: "Authorization") }
        return req
    }
    func alertRequest(_ url: URL, timeout: TimeInterval) throws -> URLRequest {
        var req = try request(url)
        req.cachePolicy = .reloadIgnoringLocalCacheData
        req.timeoutInterval = timeout
        req.networkServiceType = .responsiveData
        // Public HTTPS origins (e.g. Cloudflare Tunnel) support HTTP/3 (QUIC), saving a cold
        // handshake RTT on cellular wakeups; local pinned LAN listeners speak TCP HTTP/2 only.
        req.assumesHTTP3Capable = (transport == nil && server.scheme == "https")
        return req
    }
    static func validate(_ response: URLResponse, data: Data = Data()) throws -> HTTPURLResponse {
        guard let http = response as? HTTPURLResponse else { throw APIError("response") }
        guard (200..<300).contains(http.statusCode) else {
            let error = try? decoder.decode(APIError.self, from: data)
            throw APIError(error?.code ?? "http", http.statusCode)
        }
        return http
    }
    func streamTask(
        _ req: URLRequest,
        priority: Float = URLSessionTask.defaultPriority,
        onResponse: @escaping @Sendable (URLResponse) -> URLSession.ResponseDisposition,
        onData: @escaping @Sendable (Data) -> Void,
        onComplete: @escaping @Sendable ((any Error)?) -> Void
    ) -> URLSessionDataTask {
        var request = req
        request.cachePolicy = .reloadIgnoringLocalCacheData
        let task = connection.dataTask(with: request)
        task.priority = priority
        let delegate = transport?.delegate ?? Self.networkDelegate
        delegate.register(
            task,
            handler: StreamTaskHandler(onResponse: onResponse, onData: onData, onComplete: onComplete))
        return task
    }

    @concurrent func data(_ req: URLRequest) async throws -> (Data, HTTPURLResponse) {
        let started = CFAbsoluteTimeGetCurrent()
        let (data, response) = try await connection.data(for: req)
        let elapsed = CFAbsoluteTimeGetCurrent() - started
        let http = try Self.validate(response, data: data)
        if data.count < 8_192 {
            LinkQuality.shared.recordResponse(ttfb: elapsed)
        } else if data.count >= 24_000, elapsed >= 0.05 {
            LinkQuality.shared.recordThroughput(bytes: data.count, elapsed: elapsed)
        }
        return (data, http)
    }
    @concurrent func send<T: Decodable & Sendable>(
        _ route: Route<T>, background: Bool = false, timeout: TimeInterval? = nil
    ) async throws -> T {
        var built = try request(url(route.path, route.query), route.method)
        if let timeout { built.timeoutInterval = timeout }
        if background { built.networkServiceType = .background }
        if let body = route.body {
            built.httpBody = body
            built.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        let (data, _) = try await data(built)
        return try Self.decoder.decode(T.self, from: T.self == Empty.self ? Data("{}".utf8) : data)
    }
    func image(_ path: String, query: [URLQueryItem] = []) async throws -> Data {
        try await data(request(url(path, query))).0
    }
    func export(_ id: String) async throws -> URL {
        let (file, response) = try await connection.download(for: request(url("exports/\(id)/file")))
        _ = try Self.validate(response)
        let destination = URL.temporaryDirectory.appending(path: UUID().uuidString + ".mp4")
        try FileManager.default.moveItem(at: file, to: destination)
        return destination
    }
}

extension API {
    static func address(_ value: String) -> URL? {
        let input = value.contains("://") ? value : "https://" + value
        guard let url = URL(string: input), url.scheme == "https", let host = url.host, !host.isEmpty,
            url.user == nil, url.password == nil, url.query == nil, url.fragment == nil,
            url.path.isEmpty || url.path == "/"
        else { return nil }
        return url
    }
}

struct Pairing {
    var pending: PairLink?

    mutating func receive(_ link: PairLink, configured: URL?, send: (PairLink) -> Void) {
        guard pending == nil else { return }
        guard link.fingerprint == nil, let configured, link.server.sameOrigin(configured) else {
            pending = link
            return
        }
        send(link)
    }
}
