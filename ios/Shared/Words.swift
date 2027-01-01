import Foundation
import UserNotifications

extension L {
    static func failure(_ error: APIError) -> String {
        switch error.code {
        case "pin": L.pinError
        case "photo_permission": L.photoAccess
        case "signed_out": L.expired
        case "password_short": L.minimum
        case "name_taken": L.invalid
        case "invalid", "range_too_long": L.invalid
        case "too_large": L.tooLarge
        case "not_found": L.missingItem
        case "changed_since": L.conflict
        case "forbidden": L.forbidden
        case "wrong_login", "password_needed": L.credentials
        case "too_many_tries": L.limit
        case "camera_offline": L.cameraOffline
        case "disk": L.diskProblem
        case "archive": L.archiveProblem
        case "too_many_viewers": L.tooManyViewers
        case "exports_full": L.exportsFull
        case "no_detector": L.noDetector
        case "too_many_exports": L.tooManyExports
        case "failed": L.failed
        case "last_admin": L.lastAdmin
        case "no_recording": L.noRecording
        case "cannot_undo": L.cannotUndo
        case "internal": L.failed
        case "camera_login_failed", "login_failed": L.cameraLogin
        case "no_route": L.noRoute
        case "bad_stream": L.badStream
        case "keychain": L.storage
        case "invalid_credentials", "invalid_code": L.credentials
        default:
            switch error.status {
            case 401: L.credentials
            case 403: L.forbidden
            case 409: L.conflict
            case 422: L.invalid
            case 429: L.limit
            default: L.failed
            }
        }
    }
}
extension L {
    static let detectionLabels = [
        "person", "car", "truck", "bus", "bicycle", "motorcycle", "dog", "cat", "bird",
        "horse", "sheep", "cow", "bear", "package",
    ]
    static let labels = detectionLabels + ["motion"]

    static func label(_ name: String) -> String {
        switch name {
        case "person": L.person
        case "car": L.car
        case "truck": L.truck
        case "bus": L.bus
        case "bicycle": L.bicycle
        case "motorcycle": L.motorcycle
        case "dog": L.dog
        case "cat": L.cat
        case "bird": L.bird
        case "horse": L.horse
        case "sheep": L.sheep
        case "cow": L.cow
        case "bear": L.bear
        case "package": L.package
        case "motion": L.motion
        case "archive": L.archive
        case "camera_offline": L.cameraOffline
        case "disk": L.diskProblem
        default: L.other
        }
    }
}
extension L {
    static func term(_ term: String) -> String {
        switch term {
        case "online": L.online
        case "connecting": L.connecting
        case "offline": L.offline
        case "disabled": L.disabled
        case "continuous": L.continuous
        case "events": L.events
        case "off": L.off
        case "active": L.active
        case "ready": L.ready
        case "failed": L.statusFailed
        case "coral_usb": L.coralusb
        case "coral_pcie": L.coralpcie
        case "openvino_gpu": L.openvinoGPU
        case "openvino_npu": L.openvinoNPU
        case "nvidia": L.nvidia
        case "cpu": L.cpu
        case "mon": L.mon
        case "tue": L.tue
        case "wed": L.wed
        case "thu": L.thu
        case "fri": L.fri
        case "sat": L.sat
        case "sun": L.sun
        case "push": L.push
        case "email": L.email
        case "webhook": L.webhook
        case "mqtt": L.mqtt
        case "viewer": L.viewer
        case "operator": L.operatorRole
        case "admin": L.admin
        case "unknown": L.unknown
        case "idle": L.idle
        case "checking": L.checking
        case "installing": L.installing
        case "install": L.install
        case "rollback": L.rollback
        case "signOutUser": L.signOutUser
        case "updateCamera": L.updateCamera
        case "createCamera": L.createCamera
        case "deleteCamera": L.deleteCamera
        case "orderCameras": L.orderCameras
        case "updateProfile": L.updateProfile
        case "createProfile": L.createProfile
        case "deleteProfile": L.deleteProfile
        case "activateProfile": L.activateProfile
        case "updateDetectionSettings": L.updateDetectionSettings
        case "createAlertRule": L.createAlertRule
        case "updateAlertRule": L.updateAlertRule
        case "deleteAlertRule": L.deleteAlertRule
        case "createUser": L.createUser
        case "updateUser": L.updateUser
        case "deleteUser": L.deleteUser
        case "createToken": L.createToken
        case "deleteToken": L.deleteToken
        case "updateSettings": L.updateSettings
        case "startUpdate": L.startUpdate
        case "undoChange": L.undoChange
        default: L.unknown
        }
    }
}

enum PushInfo {
    /// Apply the camera-first layout even if the picture is unavailable. APNs still has
    /// a complete, localized alert of its own if iOS skips the service extension.
    static func prepare(_ content: UNMutableNotificationContent) -> String? {
        guard let aps = content.userInfo["aps"] as? [String: Any],
            let alert = aps["alert"] as? [String: Any], let key = alert["loc-key"] as? String
        else { return nil }
        guard known(key, title: alert["title-loc-key"] as? String) else {
            content.title = L.activity
            content.body = L.alertFallback
            return nil
        }
        guard let word = (L.labels + ["other"]).first(where: { key == "push.\($0).body" }) else { return nil }
        if content.threadIdentifier.isEmpty, let camera = content.userInfo["camera_id"] as? String, camera.isIdentifier {
            content.threadIdentifier = camera
        }
        if let arguments = alert["loc-args"] as? [String], let name = arguments.first,
            !name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            content.title = name
            content.body = String(localized: String.LocalizationValue("push." + word + ".title"))
        }
        return word
    }

    static func known(_ key: String, title: String?) -> Bool {
        if key == "push.camera_offline" || key == "push.disk" || key == "push.archive" { return title == nil }
        return (L.labels + ["other", "camera_offline", "disk", "archive"]).contains { label in
            key == "push.\(label).body" && (title == nil || title == "push.\(label).title")
        }
    }

    static func thumbnail(_ path: String, event: String, server: URL) -> URL? {
        guard event.isIdentifier, let url = URL(string: path, relativeTo: server)?.absoluteURL,
            url.sameOrigin(server), url.path == "/api/v1/events/\(event)/thumbnail",
            let query = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems,
            query.count == 1, query.first?.name == "access_token",
            let token = query.first?.value, !token.isEmpty
        else { return nil }
        return url
    }
}
