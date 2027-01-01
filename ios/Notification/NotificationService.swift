import Foundation
import Synchronization
import UserNotifications

final class NotificationService: UNNotificationServiceExtension, @unchecked Sendable {
    private struct Active: Sendable {
        var delivery: AlertDelivery?
        var task: Task<Void, Never>?
        var expired = false
    }
    private let active = Mutex(Active())

    override func didReceive(
        _ request: UNNotificationRequest, withContentHandler handler: @escaping (UNNotificationContent) -> Void
    ) {
        guard let content = request.content.mutableCopy() as? UNMutableNotificationContent else {
            handler(request.content)
            return
        }
        let word = PushInfo.prepare(content)
        let delivery = AlertDelivery(content: content, send: handler)
        active.withLock {
            $0.delivery = delivery
            $0.task = nil
            $0.expired = false
        }
        guard let id = content.userInfo["event_id"] as? String, id.isIdentifier,
            let path = content.userInfo["picture"] as? String
        else {
            delivery.finish()
            return
        }
        guard let session = Vault.read() else {
            AlertThumbnailFetcher.clearWarmTransport()
            delivery.finish()
            return
        }
        guard PushInfo.thumbnail(path, event: id, server: session.server) != nil else {
            delivery.finish()
            return
        }
        let task = Task(priority: .userInitiated) {
            if let result = await AlertThumbnailFetcher.fetch(session: session, path: path, event: id) {
                delivery.deliver(data: result.data, response: result.response, event: id, word: word)
            } else {
                delivery.finish()
            }
        }
        let alreadyExpired = active.withLock { state -> Bool in
            if state.expired { return true }
            state.task = task
            return false
        }
        if alreadyExpired {
            task.cancel()
        }
    }

    override func serviceExtensionTimeWillExpire() {
        let current = active.withLock { state -> Active in
            let copy = state
            state.delivery = nil
            state.task = nil
            state.expired = true
            return copy
        }
        current.task?.cancel()
        current.delivery?.finish()
    }
}
