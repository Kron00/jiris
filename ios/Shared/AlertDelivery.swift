import Foundation
import ImageIO
import Synchronization
import UniformTypeIdentifiers
import UserNotifications

/// Both the timeout and the image task may finish an alert. Only the winner owns the content.
final class AlertDelivery: Sendable {
    private struct Pending: @unchecked Sendable {
        let content: UNMutableNotificationContent
        let send: (UNNotificationContent) -> Void
    }
    private let pending: Mutex<Pending?>

    init(content: UNMutableNotificationContent, send: @escaping (UNNotificationContent) -> Void) {
        pending = Mutex(Pending(content: content, send: send))
    }

    func finish(_ image: UNNotificationAttachment? = nil) {
        let item = pending.withLock { value in
            defer { value = nil }
            return value
        }
        guard let item else {
            if let image { try? FileManager.default.removeItem(at: image.url) }
            return
        }
        if let image { item.content.attachments = [image] }
        item.send(item.content)
    }

    func deliver(file: URL, response: URLResponse, event: String, word: String?) {
        defer { try? FileManager.default.removeItem(at: file) }
        let output = URL.temporaryDirectory.appending(path: UUID().uuidString + ".jpg")
        do {
            let http = try API.validate(response)
            var options = try Self.prepare(file, output: output, response: http, word: word)
            options[UNNotificationAttachmentOptionsTypeHintKey] = UTType.jpeg.identifier
            let attachment = try UNNotificationAttachment(identifier: event, url: output, options: options)
            finish(attachment)
        } catch {
            try? FileManager.default.removeItem(at: output)
            finish()
        }
    }

    private static func prepare(
        _ input: URL, output: URL, response: HTTPURLResponse, word: String?
    ) throws -> [AnyHashable: Any] {
        // Keep compressed input on disk and never decompress a camera's full-resolution frame.
        let options = [kCGImageSourceShouldCache: false] as CFDictionary
        guard let source = CGImageSourceCreateWithURL(input as CFURL, options),
            CGImageSourceGetType(source) as String? == UTType.jpeg.identifier,
            let picture = DetectionPicture.decode(
                source, response: response, word: word, maxPixels: 1024, displayWidth: 350, style: .notification)
        else { throw APIError("response") }

        if let preview = picture.preview,
            let target = CGImageDestinationCreateWithURL(output as CFURL, UTType.jpeg.identifier as CFString, 1, nil)
        {
            CGImageDestinationAddImage(
                target, picture.image, [kCGImageDestinationLossyCompressionQuality: 0.9] as CFDictionary)
            if CGImageDestinationFinalize(target) {
                return [UNNotificationAttachmentOptionsThumbnailClippingRectKey: preview.dictionaryRepresentation]
            }
            try? FileManager.default.removeItem(at: output)
        }
        // Older recorders, motion, bad geometry and rendering failures still get the original photo.
        try FileManager.default.moveItem(at: input, to: output)
        return [:]
    }
}
