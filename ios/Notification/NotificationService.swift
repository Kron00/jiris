import Foundation
import Synchronization
import UserNotifications

final class NotificationService: UNNotificationServiceExtension, @unchecked Sendable {
    private let pending = Mutex<AlertDelivery?>(nil)

    override func didReceive(
        _ request: UNNotificationRequest, withContentHandler handler: @escaping (UNNotificationContent) -> Void
    ) {
        guard let content = request.content.mutableCopy() as? UNMutableNotificationContent else {
            handler(request.content)
            return
        }
        let aps = content.userInfo["aps"] as? [String: Any]
        let alert = aps?["alert"] as? [String: Any]
        let key = alert?["loc-key"] as? String
        if let key, !PushInfo.known(key, title: alert?["title-loc-key"] as? String) {
            content.title = L.activity
            content.body = L.alertFallback
        }
        let word = (L.labels + ["other"]).first { key == "push.\($0).body" }
        let delivery = AlertDelivery(content: content, send: handler)
        pending.withLock { $0 = delivery }
        guard let id = content.userInfo["event_id"] as? String, id.isIdentifier,
            let path = content.userInfo["picture"] as? String, let session = Vault.read(),
            let url = PushInfo.thumbnail(path, event: id, server: session.server)
        else {
            delivery.finish()
            return
        }
        Task {
            do {
                let api = API(server: session.server, fingerprint: session.fingerprint)
                var req = try api.request(url)
                req.timeoutInterval = 12
                let (file, response) = try await api.connection.download(for: req)
                delivery.deliver(file: file, response: response, event: id, word: word)
            } catch { delivery.finish() }
        }
    }

    override func serviceExtensionTimeWillExpire() {
        let delivery = pending.withLock { $0 }
        delivery?.finish()
    }
}
