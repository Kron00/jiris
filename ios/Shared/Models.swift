import Foundation

enum Role: String, Codable, CaseIterable {
    case viewer, `operator`, admin
    var controls: Bool { self != .viewer }
    var manages: Bool { self == .admin }
}
struct User: Codable, Identifiable, Equatable {
    var id: String
    var username: String
    var role: Role
    var cameraIds: [String]?
}
struct Access: Decodable, Identifiable {
    let id, name: String
    let role: Role
    let userId: String
    let agent: Bool
    let createdAt: Date
    let lastUsedAt: Date?
}
struct Grant: Decodable { let token, id: String }
struct PushTarget: Encodable, Equatable {
    var kind = "apns"
    let token: String
    #if DEBUG
        var environment = "development"
    #else
        var environment = "production"
    #endif
}
struct SignIn: Encodable {
    var username: String?
    var password: String?
    var code: String?
    let deviceName: String
    var push: PushTarget?
}
struct Password: Encodable {
    var current: String?
    let password: String
}
struct Invitation: Decodable { let link: URL }
struct Invite: Encodable {
    let userId: String
    var invitation = true
}
struct Agent: Encodable {
    let password: String
    let name: String
    let role: Role
}
struct Account: Encodable {
    var username: String
    var role: Role
    var cameraIds: [String]?
    enum CodingKeys: CodingKey { case username, role, cameraIds }
    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(username, forKey: .username)
        try c.encode(role, forKey: .role)
        try c.encode(cameraIds, forKey: .cameraIds)
    }
}
struct Camera: Codable, Identifiable, Equatable {
    struct Status: Codable, Equatable {
        let state: String
        let recording: Bool?
        let problem: String?
        let width, height: Int?
    }
    struct Ability: Codable, Equatable {
        let audio: Bool?
    }
    let id: String
    let name: String?
    let status: Status
    let can: Ability?
    let enabled, audio: Bool?
    let main, sub: Source?
    let onvifUrl, username: String?
    let record: Recording?
    let motion: Motion?
    let detect: Detection?
    let zones: [Zone]?
    var title: String { name ?? id }
}
struct Source: Codable, Equatable {
    var url: String
    var transport: String?
    var basicLogin: Bool?
}
struct Recording: Codable, Equatable {
    var mode: String?
    var preSeconds, postSeconds, keepDays, maxGb: Int?
    enum CodingKeys: CodingKey { case mode, preSeconds, postSeconds, keepDays, maxGb }
    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encodeIfPresent(mode, forKey: .mode)
        try c.encodeIfPresent(preSeconds, forKey: .preSeconds)
        try c.encodeIfPresent(postSeconds, forKey: .postSeconds)
        try c.encode(keepDays, forKey: .keepDays)
        try c.encodeIfPresent(maxGb, forKey: .maxGb)
    }
}
struct Motion: Codable, Equatable {
    var enabled: Bool?
    var sensitivity: Int?
    var masks: [Polygon]?
}
struct Detection: Codable, Equatable {
    var enabled: Bool?
    var labels: [String]?
    var minScore, fps: Double?
}
typealias Polygon = [[Double]]
struct Zone: Codable, Equatable {
    var id: String?
    var name: String
    var area: Polygon
    var labels: [String]?
    var minSeconds: Double?
}
struct CameraInput: Encodable {
    var name, username, password, onvifUrl: String?
    var enabled, audio: Bool?
    var main, sub: Source?
    var record: Recording?
    var motion: Motion?
    var detect: Detection?
    var zones: [Zone]?
}
struct Found: Decodable {
    let address: String
    let maker, model: String?
    let added: Bool?
}
struct ProbeInput: Encodable { let address, username, password: String }
struct Probe: Decodable {
    struct Stream: Decodable {
        let url: String
        let suggested: String?
    }
    let onvifUrl, model: String?
    let streams: [Stream]?
}
struct Event: Codable, Identifiable, Equatable, Sendable {
    let id, cameraId, label: String
    let startedAt: Date
    let endedAt: Date?
    let zones: [String]?
    let starred, reviewed, hasRecording: Bool?
    let note: String?

    /// Merges a live SSE update into an existing row. When `preserveUserFlags` is true
    /// (ongoing live detector update, where older servers omit user-set fields),
    /// keeps local `starred`, `reviewed`, and `note` instead of clearing them.
    func mergingLiveUpdate(_ incoming: Event, preserveUserFlags: Bool) -> Event {
        guard preserveUserFlags else { return incoming }
        let mergedStarred: Bool? = (starred == true || incoming.starred == true) ? true : incoming.starred
        let mergedReviewed: Bool? = (reviewed == true || incoming.reviewed == true) ? true : incoming.reviewed
        let mergedNote: String? = (incoming.note?.isEmpty == false) ? incoming.note : note
        return Event(
            id: incoming.id,
            cameraId: incoming.cameraId,
            label: incoming.label,
            startedAt: incoming.startedAt,
            endedAt: incoming.endedAt,
            zones: incoming.zones,
            starred: mergedStarred,
            reviewed: mergedReviewed,
            hasRecording: incoming.hasRecording ?? hasRecording,
            note: mergedNote
        )
    }
}
struct EventEdit: Encodable {
    var starred, reviewed: Bool?
    var note: String?
}
struct EventPage: Codable, Equatable, Sendable {
    let events: [Event]
    let next: String?
}
struct Span: Codable, Equatable {
    let from, to: Date
    var duration: Double { max(0, to.timeIntervalSince(from)) }
    func fraction(_ time: Date) -> Double {
        duration == 0 ? 0 : min(1, max(0, time.timeIntervalSince(from) / duration))
    }
    func at(_ fraction: Double) -> Date { from.addingTimeInterval(duration * min(1, max(0, fraction))) }
    var query: [URLQueryItem] {
        [.init(name: "from", value: from.ISO8601Format()), .init(name: "to", value: to.ISO8601Format())]
    }
}
struct Timeline: Decodable {
    struct Mark: Decodable {
        let id, label: String
        let from: Date
        let to: Date?
    }
    let cameraId: String
    let recorded, motion: [Span]?
    let events: [Mark]?
    static func next(_ rows: [Self], after: Date) -> Date? {
        rows.flatMap { $0.events ?? [] }.map(\.from).filter { $0 > after }.min()
    }
}
struct ExportInput: Encodable {
    let cameraId: String
    let from, to: Date
}
struct Export: Decodable, Identifiable {
    let id, state: String
    let progress: Double?
    let cameraId: String?
    let from, createdAt: Date?
    let timelapse: Int?
    let userId, problem: String?
}
struct Detector: Decodable, Identifiable {
    let id, kind, name, state: String
    let model: String?
    let msPerFrame: Double?
}
struct Hardware: Codable {
    var order: [String]
    var model: String?
}
struct Schedule: Codable, Equatable {
    var days: [String]
    var from, to: String
}
struct Profile: Decodable, Identifiable, Equatable {
    let id, name: String
    let active: Bool?
    let schedule: [Schedule]?
}
struct Mode: Encodable {
    var name: String
    var schedule: [Schedule]?
}
struct Rule: Decodable, Identifiable {
    let id: String
    let name: String
    let enabled: Bool?
    let cameraIds, profileIds, labels, zoneNames: [String]?
    let minScore: Double?
    let cooldownSeconds: Int?
    let actions: [Delivery]
}
struct Delivery: Codable {
    var kind: String
    var userIds, to: [String]?
    var url, method, topic: String?
    var picture: Bool?
}
struct RuleInput: Encodable {
    var name: String
    var enabled: Bool
    var cameraIds, profileIds, labels: [String]?
    var minScore: Double
    var cooldownSeconds: Int
    var actions: [Delivery]
}
struct Outcome: Decodable {
    let action: String
    let ok: Bool
    let problem: String?
}
struct SystemInfo: Decodable {
    struct Disk: Decodable {
        let path: String
        let totalGb, usedGb: Double
    }
    struct Problem: Decodable {
        let code: String
        let cameraId: String?
    }
    let name, version: String?
    let cpuPercent, memoryPercent, daysOfRecording, temperature: Double?
    let disks: [Disk]?
    let problems: [Problem]?
}
struct Update: Decodable {
    let version, newest, notes, problem: String?
    let state: String
    let canRollBack: Bool?
}
struct ChangePage: Decodable {
    let changes: [Change]
    let next: String?
}
struct Change: Decodable, Identifiable {
    let id, by, operation: String
    let targetId: String?
    let at: Date
    let byAgent, canUndo: Bool?
}
struct UpdateAction: Encodable { let action: String }
struct Empty: Decodable {}
