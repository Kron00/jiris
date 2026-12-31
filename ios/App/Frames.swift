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
    // Scope previews to a login so switching accounts cannot reveal another wall.
    static func directory(_ token: String) -> URL {
        let name = SHA256.hash(data: Data(token.utf8)).map { String(format: "%02x", $0) }.joined()
        return URL.cachesDirectory.appending(path: "JIris").appending(path: name)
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
        try? FileManager.default.removeItem(at: directory(token))
    }

    @concurrent static func cached(_ api: API, id: String, width: Int) async -> UIImage? {
        guard let token = api.token, id.isIdentifier else { return nil }
        let file = directory(token).appending(path: id)
        guard let data = try? Data(contentsOf: file) else { return nil }
        return decode(data, width: width)
    }

    @concurrent static func snapshot(_ api: API, id: String, width: Int, at: Date? = nil) async throws -> UIImage?
    {
        var query = [URLQueryItem(name: "width", value: String(min(1920, max(64, width))))]
        if let at { query.append(.init(name: "at", value: at.ISO8601Format())) }
        let data = try await api.image("cameras/\(id)/snapshot", query: query)
        try Task.checkCancellation()
        guard let image = decode(data, width: width) else { return nil }
        if at == nil, let token = api.token, id.isIdentifier {
            let folder = directory(token)
            try? FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
            try? data.write(to: folder.appending(path: id), options: [.atomic, .completeFileProtection])
        }
        return image
    }

    @concurrent static func event(
        _ api: API, id: String, label: String, points: CGFloat, scale: CGFloat
    ) async throws -> DetectionPicture? {
        guard id.isIdentifier else { return nil }
        var request = try api.request(api.url("events/\(id)/thumbnail"))
        request.timeoutInterval = 5
        let (bytes, response) = try await api.data(request)
        try Task.checkCancellation()
        guard let source = CGImageSourceCreateWithData(bytes as CFData, nil) else { return nil }
        return DetectionPicture.decode(
            source, response: response, word: label, maxPixels: min(1600, Int(points * scale)), displayWidth: points)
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
