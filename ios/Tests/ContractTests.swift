import Foundation
import Testing

@testable import JIris

@Test func timelineClampsAndRoundTripsAcrossMidnight() {
    let date = Date(timeIntervalSince1970: 86300)
    let range = Span(from: date, to: date.addingTimeInterval(200))
    #expect(range.at(-1) == date)
    #expect(range.fraction(range.at(0.65)) == 0.65)
    #expect(range.at(2) == range.to)
    #expect(Span(from: date, to: date).fraction(.now) == 0)
    let a = Timeline.Mark(id: "1", label: "cat", from: range.at(0.8), to: nil)
    let b = Timeline.Mark(id: "2", label: "car", from: range.at(0.3), to: nil)
    let rows = [
        Timeline(cameraId: "b", recorded: nil, motion: nil, events: [a]),
        Timeline(cameraId: "a", recorded: nil, motion: nil, events: [b]),
    ]
    #expect(Timeline.next(rows, after: date) == b.from)
    #expect(Timeline.next(rows, after: b.from) == a.from)
    #expect(Timeline.next(rows, after: a.from) == nil)
}
@Test func webRTCFailureFallsBackAndHLSStallReconnects() {
    var rtc = Watchdog(whep: true, now: 0)
    #expect(rtc.check(at: 1, stamp: nil) == .connecting)
    #expect(rtc.check(at: 3, stamp: nil) == .fallback)
    #expect(rtc.check(at: 4, stamp: 1, failed: true) == .fallback)
    var hls = Watchdog(whep: false, now: 0)
    #expect(hls.check(at: 3, stamp: nil) == .connecting)
    #expect(hls.check(at: 10, stamp: nil) == .reconnect)
}
@Test func repeatedFramesDoNotExtendLiveness() {
    var monitor = Watchdog(whep: false, now: 2)
    #expect(monitor.check(at: 3, stamp: 17) == .live)
    #expect(monitor.check(at: 4, stamp: 18) == .live)
    #expect(monitor.check(at: 6.9, stamp: 18) == .live)
    #expect(monitor.check(at: 7, stamp: 18) == .reconnect)
}
@Test func signInRoutesAndInvitationValidation() throws {
    let url = try #require(URL(string: "jiris://pair?host=box.example.com&code=ABCD-1234"))
    let pair = try #require(PairLink(url))
    #expect(pair.server.absoluteString == "https://box.example.com")
    let request = try Route.signIn(SignIn(code: pair.code, deviceName: "Phone"))
    #expect(request.path == "pair")
    let body = try #require(request.body)
    #expect(String(decoding: body, as: UTF8.self).contains("device_name"))
    let login = try Route.signIn(SignIn(username: "tester", password: "sample", deviceName: "Phone"))
    #expect(login.path == "login")
    #expect(API.address("example.com")?.scheme == "https")
    #expect(API.address("http://example.com") == nil)
    #expect(API.address("https://demo@example.com") == nil)
    let invalid = try #require(URL(string: "jiris://pair?host=box.example.com%2Fevil&code=abc"))
    #expect(PairLink(invalid) == nil)
    let api = API(server: pair.server, token: "example")
    let other = try #require(URL(string: "https://other.example.com"))
    #expect(throws: APIError.self) { try api.request(other) }
    let auth = try api.request(api.url("me"))
    #expect(auth.value(forHTTPHeaderField: "Authorization") == "Bearer example")
    #expect(auth.url?.path == "/api/v1/me")
}
@Test func rolesSeparateAdministrationAndOperation() {
    #expect(!Role.viewer.controls && !Role.viewer.manages)
    #expect(Role.operator.controls && !Role.operator.manages)
    #expect(Role.admin.controls && Role.admin.manages)
}
@Test func timestampsAndOptionalCameraFields() throws {
    let sample = Data(#"{"id":"1","camera_id":"a","label":"cat","started_at":"2026-01-01T00:00:00.123456Z"}"#.utf8)
    let event = try API.decoder.decode(Event.self, from: sample)
    #expect(event.cameraId == "a")
    #expect(event.starred == nil)
    let camera = try API.decoder.decode(Camera.self, from: Data(#"{"id":"a","status":{"state":"offline"}}"#.utf8))
    #expect(camera.title == "a")
}

@Test func pinnedInvitationRejectsMalformedOrChangedCertificate() throws {
    let pin = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
    let link = "jiris://pair?host=192.0.2.5:8481&code=demo&fp="
    let valid = try #require(URL(string: link + pin))
    #expect(PairLink(valid)?.fingerprint == pin)
    for suffix in ["", "123", String(repeating: "z", count: 64), pin + "&fp=" + pin] {
        let url = try #require(URL(string: link + suffix))
        #expect(PairLink(url) == nil)
    }
    #expect(NoRedirect.matches(Data("abc".utf8), pin: pin.uppercased()))
    #expect(!NoRedirect.matches(Data("abd".utf8), pin: pin))
}

@Test func aacOrRejectedAudioRequiresHLS() {
    #expect(!Peer.hasIncomingAudio("m=video 9 RTP\r\na=sendonly\r\nm=audio 0 RTP\r\na=inactive"))
    #expect(!Peer.hasIncomingAudio("m=audio 9 RTP\na=recvonly"))
    #expect(Peer.hasIncomingAudio("m=audio 9 RTP\r\na=sendonly"))
}

@Test func notificationsAreBoundToOneEventAndKnownCopy() throws {
    let server = try #require(URL(string: "https://jiris.example.com"))
    let path = "/api/v1/events/one/thumbnail?access_token=watch"
    #expect(PushInfo.thumbnail(path, event: "one", server: server)?.host == server.host)
    #expect(PushInfo.thumbnail(path, event: "two", server: server) == nil)
    #expect(PushInfo.thumbnail("https://other.example.com" + path, event: "one", server: server) == nil)
    #expect(PushInfo.known("push.motion.body", title: "push.motion.title"))
    #expect(PushInfo.known("push.disk.body", title: "push.disk.title"))
    #expect(!PushInfo.known("push.new.body", title: "push.new.title"))
}

@Test func latestRecorderPayloads() throws {
    let health = Data(
        #"{"disks":[{"path":"/video","total_gb":400,"used_gb":120}],"problems":[{"code":"no_detector"}]}"#.utf8)
    let system = try API.decoder.decode(SystemInfo.self, from: health)
    #expect(system.disks?.first?.usedGb == 120)
    #expect(system.problems?.first?.code == "no_detector")
    let failed = Data(
        #"{"id":"test","state":"failed","user_id":"viewer","timelapse":2,"created_at":"2026-03-22T12:00:00Z","problem":"no_recording"}"#
            .utf8)
    let job = try API.decoder.decode(Export.self, from: failed)
    #expect(job.problem == "no_recording" && job.userId == "viewer" && job.timelapse == 2)
}

@Test func aPinnedSessionLearnsOnlyAValidatedHTTPSOrigin() throws {
    let pin = String(repeating: "a", count: 64)
    let paired = Session(
        server: try #require(URL(string: "https://192.0.2.42:8481")),
        token: "test", needsPassword: false, fingerprint: pin)
    var answer = LocalAccess(addresses: ["192.0.2.42:8481"], fingerprint: pin, remote: "jiris.example.com")
    let promoted = try #require(answer.publicSession(for: paired))
    #expect(promoted.server.absoluteString == "https://jiris.example.com")
    #expect(promoted.fingerprint == nil && promoted.local == answer && promoted.token == paired.token)
    let saved = try JSONEncoder().encode(promoted)
    #expect(try JSONDecoder().decode(Session.self, from: saved) == promoted)
    #expect(answer.publicSession(for: promoted) == nil)
    for invalid in ["a.example.com:443", "a.example.com/path", "a@x.example.com", "a..example.com", ""] {
        answer.remote = invalid
        #expect(answer.publicSession(for: paired) == nil)
    }
    answer.remote = nil
    #expect(answer.publicSession(for: paired) == nil)
    let changed = LocalAccess(
        addresses: [], fingerprint: String(repeating: "b", count: 64), remote: "jiris.example.com")
    #expect(changed.publicSession(for: paired) == nil)
}

@Test func archiveAndUnknownAlertsUseCatalogEntries() {
    #expect(PushInfo.known("push.archive.body", title: "push.archive.title"))
    #expect(PushInfo.known("push.archive", title: nil))
    #expect(!PushInfo.known("push.future.body", title: "push.future.title"))
    #expect(L.failure(APIError("archive")) == L.archiveProblem)
    #expect(L.label("archive") == L.archive)
    #expect(L.failure(APIError("future")) == L.failed)
    #expect(L.failure(APIError("exports_full", 409)) == L.exportsFull)
    #expect(L.failure(APIError("too_many_viewers", 429)) == L.tooManyViewers)
    #expect(L.failure(APIError("signed_out", 401)) == L.expired)
}

@Test func animalLabelsAndNotificationFallback() throws {
    let animals = ["horse", "sheep", "cow", "bear"]
    let bird = try #require(L.labels.firstIndex(of: "bird"))
    #expect(Array(L.labels.dropFirst(bird + 1).prefix(animals.count)) == animals)
    #expect(L.detectionLabels == L.labels.filter { $0 != "motion" })
    #expect(animals.map(L.label) == [L.horse, L.sheep, L.cow, L.bear])
    #expect(!L.labels.contains("other"))
    #expect(L.label("future") == L.other)
    for name in animals + ["other"] {
        #expect(PushInfo.known("push.\(name).body", title: "push.\(name).title"))
    }
    #expect(!PushInfo.known("push.horse.body", title: "push.other.title"))
    #expect(EventFilter(label: "horse").query.contains(URLQueryItem(name: "label", value: "horse")))
}
