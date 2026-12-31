import Foundation

struct MediaGrant: Decodable {
    let token: String
    let expiresAt: Date
}
struct MediaURL {
    let url: URL
    let refresh: Date
}
actor MediaTokens {
    static let shared = MediaTokens()
    private var owner: API?
    private var pending: Task<MediaGrant, Error>?
    private var expiry: Date?
    func reset() {
        owner = nil
        pending?.cancel()
        pending = nil
        expiry = nil
    }
    func url(api: API, path: String, query: [URLQueryItem]) async throws -> MediaURL {
        guard path.hasPrefix("cameras/"),
            path.hasSuffix("/live/index.m3u8") || path.hasSuffix("/recording/index.m3u8")
        else { throw APIError("media") }
        guard let server = api.publicServer else { throw APIError("pin") }
        if owner != api || (expiry.map { $0 <= .now } ?? false) { reset() }
        owner = api
        let task = pending ?? Task { try await api.send(Route<MediaGrant>("media-token", method: "POST")) }
        pending = task
        do {
            let grant = try await task.value
            guard owner == api, grant.expiresAt > .now else { throw APIError("media") }
            let refresh = grant.expiresAt.addingTimeInterval(-min(120, grant.expiresAt.timeIntervalSinceNow / 2))
            expiry = refresh
            return MediaURL(
                url: API(server: server).url(path, query + [.init(name: "access_token", value: grant.token)]),
                refresh: refresh)
        } catch {
            if owner == api { reset() }
            throw error
        }
    }
}
