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

enum Frames {
    // Scoped by login token so switching accounts never reveals another wall.
    private static let memory = Mutex<[String: [String: UIImage]]>([:])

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
        memory.withLock { map in
            if let token { map.removeValue(forKey: token) } else { map.removeAll() }
        }
    }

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
        guard let data = try? JSONEncoder().encode(cameras) else { return }
        let folder = directory(token)
        try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        try? data.write(to: folder.appending(path: ".cameras.json"), options: [.atomic, .completeFileProtection])
    }

    static func loadUserSync(_ token: String) -> User? {
        let file = directory(token).appending(path: ".user.json")
        guard let data = try? Data(contentsOf: file),
            let user = try? JSONDecoder().decode(User.self, from: data)
        else { return nil }
        return user
    }

    @concurrent static func saveUser(_ token: String, user: User) async {
        guard let data = try? JSONEncoder().encode(user) else { return }
        let folder = directory(token)
        try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        try? data.write(to: folder.appending(path: ".user.json"), options: [.atomic, .completeFileProtection])
    }

    @concurrent static func rememberFirst(_ api: API, id: String) async {
        guard let token = api.token, id.isIdentifier else { return }
        let folder = directory(token)
        try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        try? Data(id.utf8).write(
            to: folder.appending(path: ".first"), options: [.atomic, .completeFileProtection])
    }

    @concurrent static func first(_ api: API) async -> UIImage? {
        guard let token = api.token,
            let id = try? String(contentsOf: directory(token).appending(path: ".first"), encoding: .utf8)
        else { return nil }
        return await cached(api, id: id, width: 1120)
    }

    @concurrent static func clear(_ token: String) async {
        clearMemory(token)
        try? FileManager.default.removeItem(at: directory(token))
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
        var query = [URLQueryItem(name: "width", value: String(min(1920, max(64, width))))]
        if let at { query.append(.init(name: "at", value: at.ISO8601Format())) }
        let data = try await api.image("cameras/\(id)/snapshot", query: query)
        try Task.checkCancellation()
        guard let image = decode(data, width: width) else { return nil }
        if at == nil, let token = api.token, id.isIdentifier {
            rememberMemory(token, id: id, image: image)
            let folder = directory(token)
            try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
            try? data.write(to: folder.appending(path: id), options: [.atomic, .completeFileProtection])
        }
        return image
    }

    @concurrent static func event(
        _ api: API, id: String, label: String, points: CGFloat, scale: CGFloat, showTag: Bool = true,
        background: Bool = false
    ) async throws -> DetectionPicture? {
        guard id.isIdentifier else { return nil }
        var request = try api.request(api.url("events/\(id)/thumbnail"))
        if background { request.networkServiceType = .background }
        request.timeoutInterval = 5
        let (bytes, response) = try await api.data(request)
        try Task.checkCancellation()
        guard let source = CGImageSourceCreateWithData(bytes as CFData, nil) else { return nil }
        return DetectionPicture.decode(
            source, response: response, word: label, maxPixels: min(1600, Int(points * scale)), displayWidth: points,
            style: showTag ? .tagged : .outline)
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
