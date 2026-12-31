import Foundation
import Synchronization
import UserNotifications

final class NotificationService: UNNotificationServiceExtension, @unchecked Sendable {
    private struct Pending: @unchecked Sendable {
        let content: UNMutableNotificationContent
        let send: (UNNotificationContent) -> Void
    }
    private let pending = Mutex<Pending?>(nil)

    override func didReceive(
        _ request: UNNotificationRequest, withContentHandler handler: @escaping (UNNotificationContent) -> Void
    ) {
        guard let content = request.content.mutableCopy() as? UNMutableNotificationContent else {
            handler(request.content)
            return
        }
        if let aps = content.userInfo["aps"] as? [String: Any],
            let alert = aps["alert"] as? [String: Any],
            let key = alert["loc-key"] as? String,
            !PushInfo.known(key, title: alert["title-loc-key"] as? String)
        {
            content.title = L.activity
            content.body = L.alertFallback
        }
        pending.withLock { $0 = Pending(content: content, send: handler) }
        guard let id = content.userInfo["event_id"] as? String, id.isIdentifier,
            let path = content.userInfo["picture"] as? String, let session = Vault.read(),
            let url = PushInfo.thumbnail(path, event: id, server: session.server)
        else {
            finish()
            return
        }
        Task {
            do {
                let api = API(server: session.server, fingerprint: session.fingerprint)
                let data = try await api.data(api.request(url)).0
                let url = URL.temporaryDirectory.appending(path: UUID().uuidString + ".jpg")
                try data.write(to: url)
                finish(try UNNotificationAttachment(identifier: id, url: url))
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
