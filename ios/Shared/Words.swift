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
        case "wrong_login": L.credentials
        case "too_many_tries": L.limit
        case "camera_offline": L.notLive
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
    static let labels = [
        "person", "car", "truck", "bus", "bicycle", "motorcycle", "dog", "cat", "bird", "package", "motion",
    ]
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
        case "package": L.package
        case "motion": L.motion
        default: L.activity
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
        case "missing": L.missing
        case "failed": L.statusFailed
        case "coral_usb": L.coralusb
        case "coral_pcie": L.coralpcie
        case "openvino": L.openvino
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
        case "ptz_preset": L.ptzpreset
        case "siren": L.siren
        case "viewer": L.viewer
        case "operator": L.operatorRole
        case "admin": L.admin
        case "good": L.good
        case "warning": L.warning
        case "failing": L.failing
        case "unknown": L.unknown
        case "idle": L.idle
        case "checking": L.checking
        case "installing": L.installing
        case "install": L.install
        case "rollback": L.rollback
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
