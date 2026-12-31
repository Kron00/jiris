import Foundation
import UserNotifications
import Synchronization

final class NotificationService: UNNotificationServiceExtension, @unchecked Sendable {
    private struct Pending: @unchecked Sendable {
        let content: UNMutableNotificationContent
        let send: (UNNotificationContent) -> Void
    }
    private let pending = Mutex<Pending?>(nil)

    override func didReceive(_ request: UNNotificationRequest, withContentHandler handler: @escaping (UNNotificationContent) -> Void) {
        guard let content = request.content.mutableCopy() as? UNMutableNotificationContent else { handler(request.content); return }
        content.title = L.pushTitle
        content.body = L.pushBody
        pending.withLock { $0 = Pending(content:content,send:handler) }
        guard let id = content.userInfo["event_id"] as? String, id.isIdentifier,
              content.userInfo["picture"] as? Bool != false, let session = Vault.read() else { finish(); return }
        Task {
            do {
                let api = API(server:session.server,token:session.token)
                let data = try await api.image("events/\(id)/thumbnail")
                let url = URL.temporaryDirectory.appending(path:UUID().uuidString + ".jpg")
                try data.write(to:url)
                finish(try UNNotificationAttachment(identifier:id,url:url))
            } catch { finish() }
        }
    }
    override func serviceExtensionTimeWillExpire() { finish() }
    private func finish(_ image: UNNotificationAttachment? = nil) {
        pending.withLock { value in
            guard let item = value else { return }
            if let image { item.content.attachments = [image] }
            item.send(item.content)
            value = nil
        }
    }
}
