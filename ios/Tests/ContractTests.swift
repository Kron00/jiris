import CoreGraphics
import CoreLocation
import CoreMedia
import Foundation
import ImageIO
import SwiftUI
import Synchronization
import Testing
import UIKit
import UniformTypeIdentifiers
import UserNotifications

@testable import JIris

private func packTestRecord(kind: UInt8, flags: UInt8 = 0, timestampUs: Int64 = 0, payload: Data = Data()) -> Data {
    var out = Data(capacity: 16 + payload.count)
    out.append(kind)
    out.append(flags)
    out.append(0)
    out.append(0)
    var lenBE = UInt32(payload.count).bigEndian
    withUnsafeBytes(of: &lenBE) { out.append(contentsOf: $0) }
    var tsBE = timestampUs.bigEndian
    withUnsafeBytes(of: &tsBE) { out.append(contentsOf: $0) }
    out.append(payload)
    return out
}

private func makeTestImage(width: Int, height: Int, shade: UInt8) throws -> CGImage {
    let ctx = try #require(CGContext(
        data: nil, width: width, height: height, bitsPerComponent: 8, bytesPerRow: width * 4,
        space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue))
    let f = CGFloat(shade) / 255.0
    ctx.setFillColor(red: f, green: f, blue: f, alpha: 1)
    ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
    return try #require(ctx.makeImage())
}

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

@Test func eventJumpsDoNotRepeatTheCurrentClipDuringPreroll() {
    let origin = Date(timeIntervalSince1970: 86399)
    let events = [-8, 0, 12].map { offset in
        Timeline.Mark(id: String(offset), label: "car", from: origin.addingTimeInterval(Double(offset)), to: nil)
    }
    for offset in [-4, -3, 0, 4] {
        let time = origin.addingTimeInterval(Double(offset))
        #expect(events.adjacent(to: time, selected: events[1], forward: true)?.id == "12")
        #expect(events.adjacent(to: time, selected: events[1], forward: false)?.id == "-8")
    }
    #expect(events.adjacent(to: origin.addingTimeInterval(-2), selected: nil, forward: true)?.id == "0")
    #expect(events.adjacent(to: origin.addingTimeInterval(9), selected: events[1], forward: false)?.id == "0")
    #expect(events.adjacent(to: events[0].from, selected: nil, forward: false) == nil)
    #expect(events.adjacent(to: events[2].from, selected: nil, forward: true) == nil)
}

@Test func streamParserCopesWithEverySingleByteSplitAndZeroCopy() throws {
    let avcPayload = Data("avc1".utf8) + Data([0, 3, 0x67, 0x42, 0x00, 0, 2, 0x68, 0xCE])
    let hvcPayload = Data("hvc1".utf8) + Data([0, 2, 0x40, 0x01, 0, 2, 0x42, 0x01, 0, 2, 0x44, 0x01])
    let framePayload = Data([0, 0, 0, 3, 0x65, 0x88, 0x84, 0, 0, 0, 2, 0x06, 0x05])
    let audioCfg = Data("aac ".utf8) + Data([0x11, 0x90, 0x56, 0xE5, 0x00])
    let audioFrame = Data([0x21, 0x10, 0x04, 0x60])
    let jpeg = Data([0xFF, 0xD8, 0xFF, 0xD9])

    let wire =
        packTestRecord(kind: 1, flags: 0, timestampUs: 1_767_200_000_000_000, payload: avcPayload)
        + packTestRecord(kind: 1, flags: 0, timestampUs: 1_767_200_000_050_000, payload: hvcPayload)
        + packTestRecord(kind: 2, flags: 3, timestampUs: 1_767_200_000_100_000, payload: framePayload)
        + packTestRecord(kind: 3, flags: 0, timestampUs: -500_000, payload: audioCfg)
        + packTestRecord(kind: 4, flags: 0, timestampUs: 1_767_200_000_120_000, payload: audioFrame)
        + packTestRecord(kind: 6, flags: 0, timestampUs: 1_767_200_000_200_000, payload: jpeg)
        + packTestRecord(kind: 5, flags: 0, timestampUs: 1_767_200_000_300_000, payload: Data())

    for chunkSize in [wire.count, 1, 2, 3, 7, 16, 17, 31] {
        var parser = StreamParser()
        var decoded: [StreamRecord] = []
        var offset = 0
        while offset < wire.count {
            let end = min(wire.count, offset + chunkSize)
            try parser.feed(Data(wire[offset..<end])) { decoded.append($0) }
            offset = end
        }
        try parser.finish()
        #expect(decoded.count == 7)
        #expect(decoded.map(\.kind) == [1, 1, 2, 3, 4, 6, 5])
        #expect(decoded[2].flags == 3)
        #expect(decoded[3].timestampUs == -500_000)
        #expect(decoded[0].payload == avcPayload)
        #expect(decoded[1].payload == hvcPayload)
        #expect(decoded[2].payload == framePayload)
        #expect(decoded[3].payload == audioCfg)
        #expect(decoded[4].payload == audioFrame)
        #expect(decoded[5].payload == jpeg)
        #expect(decoded[6].payload.isEmpty)
    }
}

@Test func streamParserSkipsUnknownKindsWithoutAllocating() throws {
    let jpeg = Data([0xFF, 0xD8, 0xAA, 0xFF, 0xD9])
    let wire =
        packTestRecord(kind: 0, flags: 0, timestampUs: 1, payload: Data())
        + packTestRecord(kind: 99, flags: 0, timestampUs: 2, payload: Data(repeating: 0x5A, count: 128))
        + packTestRecord(kind: 6, flags: 0, timestampUs: 3, payload: jpeg)
        + packTestRecord(kind: 255, flags: 1, timestampUs: 4, payload: Data(repeating: 0xCC, count: 40))
        + packTestRecord(kind: 5, flags: 0, timestampUs: 5, payload: Data())

    for step in [wire.count, 1, 5, 19] {
        var parser = StreamParser()
        var kinds: [UInt8] = []
        var pos = 0
        while pos < wire.count {
            let end = min(wire.count, pos + step)
            try parser.feed(Data(wire[pos..<end])) { kinds.append($0.kind) }
            pos = end
        }
        try parser.finish()
        #expect(kinds == [6, 5])
    }

    // Unknown kind with a 4 GB length header must skip incoming bytes without allocating.
    var hugeUnknownHeader = Data([200, 0, 0, 0, 0xFF, 0xFF, 0xFF, 0xFF])
    hugeUnknownHeader.append(Data(repeating: 0, count: 8))
    var parser = StreamParser()
    var count = 0
    try parser.feed(hugeUnknownHeader) { _ in count += 1 }
    try parser.feed(Data(repeating: 0x42, count: 64)) { _ in count += 1 }
    #expect(count == 0)
    #expect(throws: StreamParseError.truncated) { try parser.finish() }
}

@Test func streamParserRejectsWrongAndHugeLengthsWithoutAllocating() throws {
    // Huge lengths on known kinds must reject on the 16-byte header alone without allocating.
    for kind: UInt8 in [1, 2, 3, 4, 6] {
        for huge: UInt32 in [0x7FFF_FFFF, 0xFFFF_FFFF] {
            var hdr = Data([kind, 0, 0, 0])
            var be = huge.bigEndian
            withUnsafeBytes(of: &be) { hdr.append(contentsOf: $0) }
            hdr.append(Data(repeating: 0, count: 8))
            var parser = StreamParser()
            #expect(throws: StreamParseError.payloadTooLarge(kind: kind, length: huge)) {
                try parser.feed(hdr) { _ in }
            }
        }
    }

    // Invalid lengths (e.g. non-empty end record or too-short known records).
    do {
        var parser = StreamParser()
        let badEnd = packTestRecord(kind: 5, payload: Data([1]))
        #expect(throws: StreamParseError.invalidLength(kind: 5, length: 1)) {
            try parser.feed(badEnd) { _ in }
        }
    }
    for (kind, len): (UInt8, Int) in [(1, 4), (2, 4), (3, 5), (4, 0), (6, 0)] {
        var parser = StreamParser()
        let bad = packTestRecord(kind: kind, payload: Data(repeating: 0, count: len))
        #expect(throws: StreamParseError.invalidLength(kind: kind, length: UInt32(len))) {
            try parser.feed(bad) { _ in }
        }
    }

    // Truncated stream detection.
    var truncatedHeader = StreamParser()
    try truncatedHeader.feed(Data(repeating: 1, count: 10)) { _ in }
    #expect(throws: StreamParseError.truncated) { try truncatedHeader.finish() }

    var truncatedPayload = StreamParser()
    let partial = packTestRecord(kind: 6, payload: Data(repeating: 0xAA, count: 10)).dropLast(3)
    try truncatedPayload.feed(Data(partial)) { _ in }
    #expect(throws: StreamParseError.truncated) { try truncatedPayload.finish() }

    // Payload structural validation.
    let validAVC = Data("avc1".utf8) + Data([0, 2, 0x67, 0x42, 0, 2, 0x68, 0xCE])
    #expect(try StreamParser.parseVideoConfig(validAVC).parameterSets.count == 2)
    let validHVC = Data("hvc1".utf8) + Data([0, 2, 0x40, 1, 0, 2, 0x42, 1, 0, 2, 0x44, 1])
    #expect(try StreamParser.parseVideoConfig(validHVC).parameterSets.count == 3)
    #expect(throws: StreamParseError.invalidPayload(kind: 1)) {
        _ = try StreamParser.parseVideoConfig(Data("avc1".utf8) + Data([0, 2, 0x67, 0x42]))
    }
    #expect(throws: StreamParseError.invalidPayload(kind: 1)) {
        _ = try StreamParser.parseVideoConfig(Data("vp09".utf8) + Data([0, 2, 1, 2, 0, 2, 3, 4]))
    }
    #expect(throws: StreamParseError.invalidPayload(kind: 1)) {
        _ = try StreamParser.parseVideoConfig(validAVC + Data([0]))
    }

    try StreamParser.validateVideoFrame(Data([0, 0, 0, 2, 0x65, 0x88]))
    #expect(throws: StreamParseError.invalidPayload(kind: 2)) {
        try StreamParser.validateVideoFrame(Data([0, 0, 0, 0, 0x65]))
    }
    #expect(throws: StreamParseError.invalidPayload(kind: 2)) {
        try StreamParser.validateVideoFrame(Data([0, 0, 0, 9, 0x65, 0x88]))
    }

    let asc2 = try StreamParser.parseAudioConfig(Data("aac ".utf8) + Data([0x11, 0x88]))
    let asc5 = try StreamParser.parseAudioConfig(Data("aac ".utf8) + Data([0x11, 0x90, 0x56, 0xE5, 0x00]))
    #expect(MediaFormatBuilder.audioFormatDescription(from: asc2)?.1 == 48_000)
    #expect(MediaFormatBuilder.audioFormatDescription(from: asc5)?.1 == 48_000)
    #expect(throws: StreamParseError.invalidPayload(kind: 3)) {
        _ = try StreamParser.parseAudioConfig(Data("opus".utf8) + Data([1, 2]))
    }
}

@Test func liveBurstSelectorHidesEarlierFramesAndShowsNewest() {
    // 1. Multi-frame burst arriving quickly: K0, P1, P2 decoded hidden, P3 displayed immediately after idle window.
    var burst = LiveBurstSelector<String>(idleWindow: 0.020, maxHoldWindow: 0.250)
    #expect(burst.push("K0", ptsUs: 1_000_000, isKey: true, at: 10.000).isEmpty)
    let a1 = burst.push("P1", ptsUs: 1_066_667, isKey: false, at: 10.002)
    let a2 = burst.push("P2", ptsUs: 1_133_333, isKey: false, at: 10.004)
    let a3 = burst.push("P3", ptsUs: 1_200_000, isKey: false, at: 10.006)
    #expect(a1.count == 1 && a2.count == 1 && a3.count == 1)
    if case .decodeHidden(let f0) = a1[0], case .decodeHidden(let f1) = a2[0], case .decodeHidden(let f2) = a3[0] {
        #expect([f0, f1, f2] == ["K0", "P1", "P2"])
    } else {
        Issue.record("Expected earlier burst frames to be decoded hidden")
    }
    #expect(burst.flushIfIdle(at: 10.015) == nil)
    if case .display(let shown, let immediate) = burst.flushIfIdle(at: 10.027) {
        #expect(shown == "P3" && immediate)
    } else {
        Issue.record("Expected newest burst frame P3 to display after idle window")
    }
    // Subsequent steady live frames display normally.
    let live = burst.push("P4", ptsUs: 1_266_667, isKey: false, at: 10.072)
    if case .display(let f4, let immediate) = live.first {
        #expect(f4 == "P4" && !immediate)
    } else {
        Issue.record("Expected steady live frame P4 to display")
    }

    // 2. Second keyframe mid-burst supersedes an earlier undisplayed frame.
    var multiKey = LiveBurstSelector<String>(idleWindow: 0.020, maxHoldWindow: 0.250)
    #expect(multiKey.push("K0", ptsUs: 0, isKey: true, at: 0.0).isEmpty)
    #expect(multiKey.push("P1", ptsUs: 66_000, isKey: false, at: 0.001).count == 1)
    #expect(multiKey.push("K1", ptsUs: 132_000, isKey: true, at: 0.002).isEmpty)
    if case .display(let newest, let immediate) = multiKey.flushIfIdle(at: 0.030) {
        #expect(newest == "K1" && immediate)
    } else {
        Issue.record("Expected fresh keyframe K1 to display")
    }

    // 3. Real-time live frame arriving ends burst immediately and emits both newest burst and live frame.
    var single = LiveBurstSelector<String>(idleWindow: 0.020, maxHoldWindow: 0.250)
    #expect(single.push("K0", ptsUs: 0, isKey: true, at: 1.000).isEmpty)
    let pair = single.push("P1", ptsUs: 66_667, isKey: false, at: 1.067)
    #expect(pair.count == 2)
    if case .display(let f0, let imm0) = pair[0], case .display(let f1, let imm1) = pair[1] {
        #expect(f0 == "K0" && imm0 && f1 == "P1" && !imm1)
    } else {
        Issue.record("Expected burst flush followed by live frame")
    }
}

@Test func retryPolicyBackoffAndLatencyMonitor() {
    var policy = RetryPolicy()
    #expect(policy.nextDelay() == 0.3)
    #expect(policy.nextDelay() == 1.0)
    #expect(policy.nextDelay() == 2.0)
    #expect(policy.nextDelay() == 5.0)
    #expect(policy.nextDelay() == 5.0)
    policy.recordSuccess()
    #expect(policy.nextDelay() == 0.3)
    // Stall / drift reconnect after healthy frames retries immediately at 0 s, then backs off if retry fails.
    #expect(policy.nextDelay(hadFrames: true) == 0.0)
    #expect(policy.nextDelay(hadFrames: false) == 0.3)
    #expect(policy.nextDelay(hadFrames: false) == 1.0)
    policy.reset()
    #expect(policy.nextDelay() == 0.3)

    // Clock-skew independent delay monitor (phone clock 100 s ahead of camera).
    var monitor = LiveLatencyMonitor(startedAt: 1000.0)
    #expect(!monitor.isStale(at: 1002.9))
    #expect(monitor.isStale(at: 1003.0))
    #expect(!monitor.isStalled(at: 1003.9))
    #expect(monitor.isStalled(at: 1004.0))

    let grew0 = monitor.recordFrame(ptsUs: 900_000_000, at: 1000.5)
    #expect(!grew0)
    #expect(!monitor.isStale(at: 1003.4))
    #expect(monitor.isStale(at: 1003.5))
    // Lower latency seen updates minimum baseline.
    let grew1 = monitor.recordFrame(ptsUs: 901_000_000, at: 1001.3)
    #expect(!grew1)
    // Growing by 1.9 s stays healthy; growing by > 2.0 s triggers reconnect.
    let grew2 = monitor.recordFrame(ptsUs: 902_000_000, at: 1004.2)
    #expect(!grew2)
    let grew3 = monitor.recordFrame(ptsUs: 903_000_000, at: 1005.4)
    #expect(grew3)
}

@MainActor @Test func stripsCacheAlignmentNearestLookupAndMemoryEviction() throws {
    // Clock-aligned blocks for every=60 align to 1-hour (3600 s) boundaries.
    let start = Date(timeIntervalSince1970: 1_700_001_234)
    let end = start.addingTimeInterval(4000)
    let blocks = StripBlock.alignedBlocks(camera: "cam0", from: start, to: end, every: 60)
    #expect(blocks.count == 2)
    #expect(blocks[0].startSec % 3600 == 0)
    #expect(blocks[0].endSec - blocks[0].startSec == 3600)
    #expect(blocks[1].startSec == blocks[0].endSec)
    // In-progress block is never treated as complete for disk caching.
    #expect(!blocks[0].isComplete(nowSec: blocks[0].endSec))
    #expect(!blocks[0].isComplete(nowSec: blocks[0].endSec + 4))
    #expect(blocks[0].isComplete(nowSec: blocks[0].endSec + 5))

    let tempDir = URL.temporaryDirectory.appending(path: "JIrisStripsTest-\(UUID().uuidString)")
    let strips = Strips(memoryLimitBytes: 12_000, diskLimitBytes: 100_000, cacheDirectory: tempDir)
    defer { strips.clear() }

    // 32x32 RGBA = 4,096 bytes each. Limit is 12,000 bytes (fits 2 images, 3rd triggers eviction).
    let imgA = try makeTestImage(width: 32, height: 32, shade: 50)
    let imgB = try makeTestImage(width: 32, height: 32, shade: 120)
    let imgC = try makeTestImage(width: 32, height: 32, shade: 200)
    let t0 = Date(timeIntervalSince1970: 1_700_000_000)
    let t0b = t0.addingTimeInterval(0.8)
    let t1 = t0.addingTimeInterval(60)
    let t2 = t0.addingTimeInterval(120)

    // Two pictures within the same 2-second step must both be kept (keyed by exact time, not step).
    let twoSameStep = Strips(memoryLimitBytes: 64_000, diskLimitBytes: 100_000, cacheDirectory: tempDir)
    twoSameStep.insertForTesting(camera: "0", time: t0, image: imgA)
    twoSameStep.insertForTesting(camera: "0", time: t0b, image: imgB)
    #expect(twoSameStep.nearest("0", t0.addingTimeInterval(0.1))?.time == t0)
    #expect(twoSameStep.nearest("0", t0.addingTimeInterval(0.7))?.time == t0b)
    twoSameStep.clear()

    strips.insertForTesting(camera: "0", time: t1, image: imgB)
    strips.insertForTesting(camera: "0", time: t0, image: imgA)
    #expect(strips.nearest("other", t0) == nil)
    // Touch t0 so it becomes more recently used than t1.
    let nearStart = try #require(strips.nearest("0", t0.addingTimeInterval(20)))
    #expect(nearStart.time == t0)
    let nearMid = try #require(strips.nearest("0", t0.addingTimeInterval(45)))
    #expect(nearMid.time == t1)
    // Touch t0 again so t1 is LRU before inserting t2.
    _ = strips.nearest("0", t0)
    strips.insertForTesting(camera: "0", time: t2, image: imgC)
    #expect(strips.cachedMemoryBytes <= 12_000)
    // t1 was evicted; querying near t1 now returns t0 or t2.
    let afterEvict = try #require(strips.nearest("0", t0))
    #expect(afterEvict.time == t0)
    let afterEvict2 = try #require(strips.nearest("0", t2))
    #expect(afterEvict2.time == t2)

    strips.clear()
    #expect(strips.nearest("0", t0) == nil)
    #expect(strips.cachedMemoryBytes == 0)
}

@MainActor @Test func streamPoolSharesOneStreamPerCameraAndSuspendsOnBackground() throws {
    let pool = StreamPool()
    let api = API(server: try #require(URL(string: "http://127.0.0.1:1")), token: "test")
    let leaseA = UUID()
    let leaseB = UUID()
    let leaseMain = UUID()
    let s1 = pool.acquire(api: api, camera: "0", main: false, lease: leaseA)
    let s2 = pool.acquire(api: api, camera: "0", main: false, lease: leaseB)
    #expect(s1 === s2)
    #expect(pool.activeCount == 1)

    let main = pool.acquire(api: api, camera: "0", main: true, lease: leaseMain)
    #expect(main !== s1)
    #expect(pool.activeCount == 2)

    pool.release(camera: "0", main: false, lease: leaseA, grace: .zero)
    #expect(pool.activeCount == 2)
    pool.suspendAll(except: StreamKey(camera: "0", main: true))
    #expect(pool.activeCount == 1)
    #expect(pool.existing(camera: "0", main: true) === main)
    #expect(pool.existing(camera: "0", main: false) == nil)
    pool.stopAll()
    #expect(pool.activeCount == 0)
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

@Test func detectionAlertsLeadWithTheCameraEvenWithoutAPicture() {
    for word in L.labels + ["other"] {
        let content = UNMutableNotificationContent()
        content.userInfo = [
            "camera_id": "porch", "event_id": "101",
            "aps": ["alert": [
                "title-loc-key": "push.\(word).title", "loc-key": "push.\(word).body", "loc-args": ["Porch"],
            ] as [String: Any]],
        ]
        #expect(PushInfo.prepare(content) == word)
        #expect(content.title == "Porch")
        #expect(content.body == L.boxLabel(word))
        #expect(content.threadIdentifier == "porch")
    }
}

@Test func notificationLayoutRespectsRecorderFallbacks() {
    let content = UNMutableNotificationContent()
    content.title = L.activity
    content.body = L.person
    content.threadIdentifier = "existing"
    content.userInfo = ["camera_id": "porch", "aps": ["alert": ["loc-key": "push.person.body"]]]
    #expect(PushInfo.prepare(content) == "person")
    #expect(content.threadIdentifier == "existing")
    #expect(content.title == L.activity && content.body == L.person)

    content.title = L.cameraOffline
    content.body = "Garden"
    content.userInfo = ["aps": ["alert": [
        "loc-key": "push.camera_offline.body", "loc-args": ["Garden"],
    ] as [String: Any]]]
    #expect(PushInfo.prepare(content) == nil)
    #expect(content.title == L.cameraOffline && content.body == "Garden")

    content.userInfo = ["aps": ["alert": ["loc-key": "push.person.body", "title-loc-key": "push.car.title"]]]
    #expect(PushInfo.prepare(content) == nil)
    #expect(content.title == L.activity && content.body == L.alertFallback)
}

@Test func thumbnailGeometryIsValidatedBeforeClipping() throws {
    let good = try #require(DetectionBox(" 0.4895, 0.0921,0.3062,0.9052 "))
    #expect(good.bounds == CGRect(x: 0.4895, y: 0.0921, width: 0.3062, height: 0.9052))
    #expect(DetectionBox("-0.3,0.75,2,0.8")?.bounds == CGRect(x: 0, y: 0.75, width: 1, height: 0.25))
    #expect(DetectionBox(nil) == nil)
    for header in [
        "", ",0,1,1", "0,0,0.5", "0,,1,1", "0,0,1,1,", "0,0,1,1,2", "0,0,-1,1", "0,0,1,0",
        "1.1,0,0.5,0.4", "0,1,1,1", "0,0,1,NaN", "-inf,0,1,1", "0,0,1e999,1", "0,a,1,1",
    ] {
        #expect(DetectionBox(header) == nil)
    }
}

@Test func thumbnailCropKeepsTheEntireHighlight() throws {
    for size in [CGSize(width: 1024, height: 576), CGSize(width: 360, height: 640), CGSize(width: 100, height: 100)] {
        for x in [0, 0.11, 0.48, 0.85, 0.999] {
            for y in [0, 0.55, 0.999] {
                for extent in [0.001, 0.2, 0.99, 1] {
                    let box = try #require(DetectionBox("\(x),\(y),\(extent),\(extent)"))
                    let crop = box.preview(in: size)
                    let tolerance = 0.000001
                    #expect(crop.insetBy(dx: -tolerance, dy: -tolerance).contains(box.bounds))
                    #expect(CGRect(x: 0, y: 0, width: 1, height: 1)
                        .insetBy(dx: -tolerance, dy: -tolerance).contains(crop))
                    #expect(crop.width * size.width >= min(size.width, 160) - tolerance)
                    #expect(crop.height * size.height >= min(size.height, 160) - tolerance)
                }
            }
        }
    }
    let box = try #require(DetectionBox("0.8,0.1,0.08,0.2"))
    let size = CGSize(width: 960, height: 540)
    let tag = CGRect(x: 768, y: 8, width: 140, height: 40)
    let crop = box.preview(in: size, including: tag)
    #expect(crop.applying(CGAffineTransform(scaleX: size.width, y: size.height)).contains(tag))
}

@Test func notificationCropFramesTheUpperBodyInASquare() throws {
    let frame = CGRect(x: 0, y: 0, width: 1, height: 1)
    for size in [CGSize(width: 1024, height: 576), CGSize(width: 360, height: 640), CGSize(width: 80, height: 80)] {
        for header in ["0,0,1,1", "0.95,0.97,0.05,0.03", "0.1,0,0.15,1", "0.3,0.3,0.5,0.2"] {
            let box = try #require(DetectionBox(header))
            for person in [true, false] {
                let crop = box.notificationPreview(in: size, person: person)
                #expect(frame.insetBy(dx: -1e-6, dy: -1e-6).contains(crop))
                #expect(abs(crop.width * size.width - crop.height * size.height) < 1e-6)
                #expect(crop.intersects(box.bounds))
            }
        }
    }
    let size = CGSize(width: 1000, height: 600)
    let box = try #require(DetectionBox("0.4,0.2,0.12,0.6"))
    let crop = box.notificationPreview(in: size, person: true)
    #expect(abs(crop.midX - box.bounds.midX) < 0.001)
    #expect(crop.minY < box.bounds.minY && crop.maxY > box.bounds.midY)
    #expect(crop.maxY < box.bounds.maxY)
    #expect(box.notificationPreview(in: size, person: false).contains(box.bounds))
}

@Test func damagedPhotoStillDeliversTheAlertExactlyOnce() throws {
    let original = UNMutableNotificationContent()
    original.title = L.person
    let file = URL.temporaryDirectory.appending(path: UUID().uuidString)
    try Data([0xff, 0xd8, 0x00, 0xff]).write(to: file)
    let url = try #require(URL(string: "https://jiris.example.com/api/v1/events/1/thumbnail"))
    let response = try #require(HTTPURLResponse(
        url: url, statusCode: 200, httpVersion: nil, headerFields: ["Jiris-Box": "0,0,1,1"]))
    var calls = 0
    let delivery = AlertDelivery(content: original) { result in
        calls += 1
        #expect(result.title == original.title)
        #expect(result.attachments.isEmpty)
    }
    delivery.deliver(file: file, response: response, event: "1", word: "person")
    delivery.finish()
    #expect(calls == 1)
    #expect(!FileManager.default.fileExists(atPath: file.path))
}

@Test func onlyMatchingResponseHeadersMarkTheDecodedPhoto() throws {
    let bitmap = try #require(CGContext(
        data: nil, width: 640, height: 360, bitsPerComponent: 8, bytesPerRow: 0,
        space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue))
    let bytes = NSMutableData()
    let encoder = try #require(CGImageDestinationCreateWithData(bytes, UTType.jpeg.identifier as CFString, 1, nil))
    let image = try #require(bitmap.makeImage())
    CGImageDestinationAddImage(encoder, image, nil)
    try #require(CGImageDestinationFinalize(encoder))
    let source = try #require(CGImageSourceCreateWithData(bytes, nil))
    let url = try #require(URL(string: "https://jiris.example.com/api/v1/events/1/thumbnail"))
    func decode(
        _ word: String, _ header: String?, width: CGFloat = 150, style: DetectionPicture.Style = .tagged
    ) throws -> DetectionPicture {
        let response = try #require(HTTPURLResponse(
            url: url, statusCode: 200, httpVersion: nil, headerFields: header.map { ["jiris-box": $0] }))
        return try #require(DetectionPicture.decode(
            source, response: response, word: word, maxPixels: 320, displayWidth: width, style: style))
    }
    let valid = "0.2,0.3,0.1,0.25"
    let marked = try decode("person", valid)
    #expect(marked.label == L.boxLabel("person"))
    #expect(marked.preview != nil)
    #expect(marked.image.width == 320)
    func pixels(_ picture: DetectionPicture) throws -> Data {
        try #require(picture.image.dataProvider?.data) as Data
    }
    // Compact photos keep the spoken description, but the pixels only contain a box.
    let other = try decode("car", valid)
    #expect(marked.label != other.label)
    #expect(try pixels(marked) == pixels(other))
    #expect(try pixels(marked) != pixels(decode("person", nil)))
    #expect(try pixels(decode("person", valid, width: 240)) != pixels(decode("car", valid, width: 240)))
    // The list already prints the event type below the picture, even at full phone width.
    let wide = try decode("person", valid, width: 370, style: .outline)
    #expect(wide.label == marked.label)
    #expect(wide.boxBounds == marked.boxBounds)
    #expect(try pixels(wide) == pixels(decode("car", valid, width: 370, style: .outline)))
    #expect(try pixels(wide) != pixels(decode("person", nil, width: 370)))
    #expect(try pixels(wide) != pixels(decode("person", valid, width: 370)))
    // The notification keeps the full still, with no class name baked into the JPEG.
    let alert = try decode("person", valid, width: 350, style: .notification)
    #expect(alert.label == marked.label && alert.boxBounds == marked.boxBounds)
    #expect(alert.image.width == 320 && alert.image.height == 180)
    #expect(try pixels(alert) == pixels(decode("car", valid, width: 350, style: .notification)))
    #expect(try pixels(alert) != pixels(decode("person", nil, width: 350, style: .notification)))
    #expect(try decode("unknown", valid).label == L.boxLabel("other"))
    for plain in [try decode("motion", valid), try decode("person", nil), try decode("person", "broken")] {
        #expect(plain.label == nil)
        #expect(plain.preview == nil)
        #expect(plain.image.width == 320)
    }
}

@Test func stripKeepsThePlayheadFixedWhileZoomingAndPanningAcrossMidnight() {
    let center = Date(timeIntervalSince1970: 86400)
    for width in [320.0, 402, 1024] {
        for window in [20.0, 300, 3600, 86400, 172800] {
            let scale = ScrubScale(window: window, width: width)
            #expect((300...86400).contains(scale.window))
            #expect(scale.date(width / 2, at: center) == center)
            #expect(scale.every >= 2 && Double(scale.every) >= 3 * scale.seconds)
            #expect(scale.major / scale.seconds >= 68)
            for x in [-12345.0, 0, width / 2, width] {
                let t = scale.date(x, at: center)
                #expect(abs(scale.x(t, at: center) - x) < 0.001)
            }
        }
    }
}

@Test func trimHandlesNeverCrossOrEnterTheFuture() {
    let scale = ScrubScale(window: 300, width: 400)
    let now = Date(timeIntervalSince1970: 1000)
    let span = Span(from: now.addingTimeInterval(-30), to: now.addingTimeInterval(-5))
    #expect(scale.trim(span, start: true, to: now, now: now).duration == 1)
    #expect(scale.trim(span, start: false, to: now.addingTimeInterval(-60), now: now).duration == 1)
    #expect(scale.trim(span, start: false, to: now.addingTimeInterval(100), now: now).to == now)
}

@Test func tailRefreshRetainsOlderEventsAndUpdatesAnOpenEventOnce() {
    let time = Date(timeIntervalSince1970: 400)
    let start = time.addingTimeInterval(-100)
    let end = time.addingTimeInterval(100)
    let first = Timeline.Mark(id: "1", label: "person", from: start, to: time)
    let open = Timeline.Mark(id: "2", label: "cat", from: time.addingTimeInterval(-5), to: nil)
    let closed = Timeline.Mark(id: "2", label: "cat", from: open.from, to: end)
    let old = Timeline(cameraId: "1", recorded: [Span(from: start, to: time)], motion: [], events: [first, open])
    let new = Timeline(cameraId: "1", recorded: [Span(from: time, to: end)], motion: [], events: [closed])
    let result = ReviewDays.merge(old, new, from: time)
    #expect(result.events?.map(\.id) == ["1", "2"])
    #expect(result.events?.last?.to == end)
    #expect(result.recorded == [Span(from: start, to: end)])
}

@Test func denseEventSearchFindsTheExactStartAndBothBoundaries() {
    let events = (0..<2000).map { index in
        Timeline.Mark(id: String(index), label: "car", from: Date(timeIntervalSince1970: Double(index * 43)), to: nil)
    }
    #expect(events.lowerBound(.distantPast) == 0)
    #expect(events.lowerBound(events[1011].from) == 1011)
    #expect(events.lowerBound(events[1011].from.addingTimeInterval(0.1)) == 1012)
    #expect(events.lowerBound(.distantFuture) == 2000)
}

@Test func timelineGroupsPreserveEveryEventAndKeepTheChosenPhotoVisible() {
    let events = [0, 1, 2, 60, 61, 61, 109, 120, 180, 182].enumerated().map { i, second in
        Timeline.Mark(id: String(i), label: "car", from: Date(timeIntervalSince1970: Double(second)), to: nil)
    }
    for event in events {
        let groups = events.grouped(spacing: 50, anchor: event)
        #expect(groups.counts.reduce(0, +) == events.count)
        #expect(groups.marks.contains { $0.id == event.id })
        #expect(groups.marks.count == groups.counts.count)
        #expect(zip(groups.marks, groups.marks.dropFirst()).allSatisfy {
            $1.from.timeIntervalSince($0.from) >= 50
        })
    }
    #expect(events.grouped(spacing: 86400, anchor: nil).counts == [events.count])
}

@Test func groupPhotoAndIconUseTheMostImportantDetectionUnlessExplicitlySelected() {
    let time = Date(timeIntervalSince1970: 200)
    let marks = ["motion", "dog", "car", "person"].enumerated().map { i, word in
        Timeline.Mark(id: String(i), label: word, from: time, to: time.addingTimeInterval(7))
    }
    for size in 1...4 {
        let photos = Array(marks.prefix(size)).representatives(counts: [size], anchor: nil)
        #expect(photos.first?.label == marks[size - 1].label)
    }
    #expect(marks.representatives(counts: [4], anchor: marks[1]).first?.label == "dog")
    #expect(!marks[3].contains(time.addingTimeInterval(-1)))
    #expect(marks[3].contains(time.addingTimeInterval(5)))
    #expect(!marks[3].contains(time.addingTimeInterval(8)))
}

@Test func pairingGatesAllTrafficIncludingPinnedProbes() throws {
    let known = try #require(URL(string: "https://box.example.com"))
    let pin = String(repeating: "a", count: 64)
    var requests: [URL] = []
    var pairing = Pairing()
    for host in ["other.example.com", "box.example.com:8443", "192.0.2.5:8481&fp=\(pin)", "box.example.com&fp=\(pin)"] {
        let url = try #require(URL(string: "jiris://pair?host=\(host)&code=DEMO"))
        let link = try #require(PairLink(url))
        pairing.receive(link, configured: known) { requests.append($0.server) }
        #expect(requests.isEmpty)
        #expect(pairing.pending == link)
        pairing.pending = nil
    }
    let url = try #require(URL(string: "jiris://pair?host=box.example.com&code=DEMO"))
    let link = try #require(PairLink(url))
    pairing.receive(link, configured: known) { requests.append($0.server) }
    #expect(requests == [known])
    #expect(pairing.pending == nil)
}

@Test func pendingSignOutKeepsOnlyThePinnedDestinationAndTokenUntilRevoked() async throws {
    let server = try #require(URL(string: "https://192.0.2.5:8481"))
    let pin = String(repeating: "b", count: 64)
    let item = PendingLogout(Session(server: server, token: "fixture", needsPassword: true, fingerprint: pin))
    let data = try JSONEncoder().encode(item)
    let fields = try #require(JSONSerialization.jsonObject(with: data) as? [String: String])
    #expect(fields == ["server": server.absoluteString, "fingerprint": pin, "token": "fixture"])
    let account = UUID().uuidString
    defer { try? Vault.savePending([], account: account) }
    try Vault.savePending([item], account: account)
    let saved = try #require(Vault.pending(account: account).first)
    #expect(saved == item)
    let offline = await saved.finish { _ in throw URLError(.notConnectedToInternet) }
    let failed = await saved.finish { _ in throw APIError("http", 503) }
    let expired = await saved.finish { _ in throw APIError("signed_out", 401) }
    let success = await saved.finish { client in
        #expect(client.server == server)
        #expect(client.transport?.fingerprint == pin)
        #expect(client.token == "fixture")
    }
    #expect(!offline && !failed && expired && success)
    try Vault.savePending([], account: account)
    #expect(Vault.pending(account: account).isEmpty)
}

@Test func agentPasswordIsSentAndWrongLoginDoesNotExpireTheSession() throws {
    let input = Agent(password: "demo", name: "Automation", role: .viewer)
    let route = try Route<Grant>("tokens", "POST", input)
    let body = try #require(route.body)
    let fields = try #require(JSONSerialization.jsonObject(with: body) as? [String: String])
    #expect(fields == ["password": "demo", "name": "Automation", "role": "viewer"])
    #expect(APIError("wrong_login", 401).isTokenPasswordError)
    #expect(APIError("password_needed", 422).isTokenPasswordError)
    #expect(!APIError("signed_out", 401).isTokenPasswordError)
}

@MainActor @Test func signOutForgetsBothScrubCachesAndTheVisibleFrame() throws {
    let overview = Strips()
    let detail = Strips()
    let deck = ReviewDeck(overview: overview, detail: detail)
    let time = Date(timeIntervalSince1970: 1_700_000_000)
    let image = try makeTestImage(width: 32, height: 32, shade: 100)
    overview.insertForTesting(camera: "0", time: time.addingTimeInterval(-10), image: image)
    detail.insertForTesting(camera: "0", time: time, image: image)
    #expect(deck.nearest("0", time, retain: true)?.time == time)
    deck.forget(token: nil)
    #expect(overview.cachedMemoryBytes == 0)
    #expect(detail.cachedMemoryBytes == 0)
    #expect(deck.nearest("0", time) == nil)
}

@MainActor @Test func wallSizeKeepsExplicitChoicesAndReplacesOnlyTheOldFallback() throws {
    let suite = "WallSize-\(UUID().uuidString)"
    let defaults = try #require(UserDefaults(suiteName: suite))
    defer { defaults.removePersistentDomain(forName: suite) }
    let key = "wall.size"
    let old = AppStorage(wrappedValue: 0, key, store: defaults)
    #expect(old.wrappedValue == 0)
    #expect(defaults.persistentDomain(forName: suite)?[key] == nil)
    func current() -> AppStorage<WallSize> {
        AppStorage(wrappedValue: WallSize.large, key, store: defaults)
    }
    #expect(current().wrappedValue == .large)
    for choice in [WallSize.featured, .large, .grid] {
        defaults.set(choice.rawValue, forKey: key)
        #expect(current().wrappedValue == choice)
    }
    current().wrappedValue = .featured
    #expect(defaults.integer(forKey: key) == 0)
}

@Test func viewerZoomStopsAtNativePixels() {
    let uhd = CGSize(width: 3840, height: 2160)
    let phone = CGSize(width: 400, height: 225)
    #expect(abs(ViewerZoom.limit(pixels: uhd, fit: phone, scale: 3) - 3.2) < 0.000001)
    #expect(ViewerZoom.limit(pixels: uhd, fit: CGSize(width: 960, height: 540), scale: 2) == 2)
    #expect(ViewerZoom.limit(pixels: CGSize(width: 640, height: 360), fit: phone, scale: 3) == 1)
    #expect(ViewerZoom.limit(pixels: uhd, fit: .zero, scale: 3) == 1)
}

@MainActor @Test func eventClipIncludesPrerollAndPlacesDetectionOnScrubber() {
    let start = Date(timeIntervalSince1970: 100)
    let event = Event(id: "1", cameraId: "0", label: "person", startedAt: start,
                      endedAt: start.addingTimeInterval(6), zones: nil, starred: nil,
                      reviewed: false, hasRecording: true, note: nil)
    let clip = EventView.span(event)
    #expect(clip.duration == 12)
    #expect(clip.fraction(start) == 0.25)
    #expect(clip.at(0.25) == start)
}

@Test func landscapeCropsAtMostOneThird() {
    let screen = CGSize(width: 874, height: 402)
    let wide = ViewerZoom.fill(viewport: screen, fit: CGSize(width: 402 * 16.0 / 9, height: 402))
    #expect(wide > 1.22 && wide < 1.23)
    #expect(ViewerZoom.fill(viewport: screen, fit: CGSize(width: 536, height: 402)) == 1)
    #expect(ViewerZoom.fill(viewport: screen, fit: CGSize(width: 226, height: 402)) == 1)
    #expect(ViewerZoom.fill(viewport: CGSize(width: 900, height: 400), fit: CGSize(width: 600, height: 400)) == 1.5)
}

@Test func launchBootstrapVisibleItemsRespectSizeAndOrderAndParallelPreload() throws {
    let suite = "LaunchBootstrap-\(UUID().uuidString)"
    let defaults = try #require(UserDefaults(suiteName: suite))
    defer { defaults.removePersistentDomain(forName: suite) }

    let cameras = (0..<8).map { idx in
        Camera(
            id: "\(idx)", name: "Cam \(idx)",
            status: Camera.Status(state: "online", recording: true, problem: nil, width: 1280, height: 720),
            can: Camera.Ability(audio: false), enabled: true, audio: false,
            main: nil, sub: nil, onvifUrl: nil, username: nil, record: nil, motion: nil, detect: nil, zones: nil)
    }

    // Default (unset) is Large: 4 tiles at 960 px.
    let large = LaunchBootstrap.initialVisibleItems(cameras: cameras, defaults: defaults)
    #expect(large.items.map(\.id) == ["0", "1", "2", "3"])
    #expect(large.items.allSatisfy { $0.width == 960 })

    // Custom order + Featured: hero 960 px, next 4 at 560 px.
    defaults.set(WallSize.featured.rawValue, forKey: "wall.size")
    defaults.set(try JSONEncoder().encode(["5", "2"]), forKey: "wall.order")
    let featured = LaunchBootstrap.initialVisibleItems(cameras: cameras, defaults: defaults)
    #expect(featured.items.map(\.id) == ["5", "2", "0", "1", "3"])
    #expect(featured.items.map(\.width) == [960, 560, 560, 560, 560])

    // Grid: 6 tiles at 560 px.
    defaults.set(WallSize.grid.rawValue, forKey: "wall.size")
    let grid = LaunchBootstrap.initialVisibleItems(cameras: cameras, defaults: defaults)
    #expect(grid.items.count == 6)
    #expect(grid.items.allSatisfy { $0.width == 560 })

    // Parallel preload decodes multiple protected JPEGs into memory.
    let token = "launch-test-\(UUID().uuidString)"
    let dir = Frames.directory(token)
    defer {
        Frames.clearMemory(token)
        try? FileManager.default.removeItem(at: dir)
    }
    try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    let jpeg = try #require(UIImage(cgImage: makeTestImage(width: 64, height: 36, shade: 140)).jpegData(compressionQuality: 0.8))
    for id in ["0", "1", "2"] {
        try jpeg.write(to: dir.appending(path: id))
    }
    Frames.preloadParallel(token, items: [("0", 64), ("1", 64), ("2", 64)])
    #expect(Frames.preloaded(token, id: "0") != nil)
    #expect(Frames.preloaded(token, id: "1") != nil)
    #expect(Frames.preloaded(token, id: "2") != nil)
}

@Test func linkQualityDetectsConstrainedLatencyThroughputAndMainCooldown() {
    let quality = LinkQuality(constrainedRTTThreshold: 0.080, constrainedMbpsThreshold: 7.5, mainCooldownSeconds: 45)
    let t0 = 1000.0
    #expect(!quality.isConstrained(now: t0))
    #expect(quality.canProbeMain(now: t0))

    // Fast home LAN stays unconstrained.
    quality.recordResponse(ttfb: 0.012, now: t0)
    quality.recordThroughput(bytes: 200_000, elapsed: 0.020, now: t0) // 80 Mbit/s
    #expect(!quality.isConstrained(now: t0))

    // Slow 100 ms / 5 Mbit/s link marks constrained immediately on RTT/throughput.
    let slow = LinkQuality(constrainedRTTThreshold: 0.080, constrainedMbpsThreshold: 7.5, mainCooldownSeconds: 45)
    slow.recordResponse(ttfb: 0.110, now: t0)
    #expect(slow.isConstrained(now: t0))
    slow.recordThroughput(bytes: 100_000, elapsed: 0.160, now: t0) // 5.0 Mbit/s
    #expect(slow.isConstrained(now: t0))
    #expect(slow.canProbeMain(now: t0))

    // Main-stream difficulty activates cooldown and pauses probes until it expires or resets.
    slow.recordMainDifficulty(now: t0)
    #expect(!slow.canProbeMain(now: t0 + 10))
    #expect(slow.canProbeMain(now: t0 + 50))
    slow.recordMainDifficulty(now: t0 + 50)
    slow.recordMainHealthy()
    #expect(slow.canProbeMain(now: t0 + 51))
    slow.reset()
    #expect(!slow.isConstrained(now: t0 + 51))
}

@MainActor @Test func streamPrioritySuspendsStripsAndCapsGlobalConcurrency() {
    let priority = StreamPriority.shared
    let savedQuality = LinkQuality.shared
    priority.resetForTesting()
    savedQuality.reset()
    defer {
        priority.resetForTesting()
        savedQuality.reset()
    }

    var observed: [Bool] = []
    let listener = UUID()
    priority.registerListener(id: listener) { urgent in observed.append(urgent) }
    defer { priority.removeListener(listener) }

    #expect(!priority.videoUrgent)
    #expect(priority.maxGlobalStripRequests == 3)

    // Starting an urgent video pauses strip slots immediately.
    let videoID = UUID()
    priority.beginUrgentVideo(videoID, timeout: .seconds(5))
    #expect(priority.videoUrgent)
    #expect(!priority.canStartStrip())
    #expect(!priority.acquireStripSlot())
    #expect(observed == [true])

    // Ending urgent video on an unconstrained link resumes immediately.
    priority.endUrgentVideo(videoID, settle: true)
    #expect(!priority.videoUrgent)
    #expect(priority.canStartStrip())
    #expect(observed == [true, false])

    // On a constrained link, global strip concurrency caps at 1.
    savedQuality.recordResponse(ttfb: 0.120)
    #expect(priority.maxGlobalStripRequests == 1)
    #expect(priority.acquireStripSlot())
    #expect(!priority.acquireStripSlot())
    priority.releaseStripSlot()
    #expect(priority.canStartStrip())
}

@MainActor @Test func reviewDeckFallsBackToDiskStillAndClearsOnSignOut() async throws {
    let token = "review-disk-\(UUID().uuidString)"
    let dir = Frames.directory(token)
    defer {
        Frames.clearMemory(token)
        try? FileManager.default.removeItem(at: dir)
    }
    try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    let jpeg = try #require(
        UIImage(cgImage: makeTestImage(width: 64, height: 36, shade: 180)).jpegData(compressionQuality: 0.8))
    try jpeg.write(to: dir.appending(path: "0"))
    // Memory cache is empty (wall never ran).
    #expect(Frames.preloaded(token, id: "0") == nil)

    let server = try #require(URL(string: "http://192.0.2.1:8799"))
    let api = API(server: server, token: token)
    let loaded = await Frames.cached(api, id: "0", width: 640)
    #expect(loaded != nil)

    let deck = ReviewDeck()
    deck.api = api
    #expect(deck.cachedStill("0") != nil)
    deck.forget(token: token)
    #expect(deck.cachedStill("0") == nil)
}

@MainActor @Test func reviewCameraSwitchRemovesOldLayerAndWaitsForDecodedNewFrame() throws {
    let api = API(server: try #require(URL(string: "http://192.0.2.1:8799")), token: "switch-test")
    let overview = Strips()
    let detail = Strips()
    let deck = ReviewDeck(overview: overview, detail: detail)
    deck.reduceMotion = true
    defer { deck.forget(token: nil) }

    // Distinct previews for camera 0 (old) and camera 1 (new).
    // Bind api before inserting test strips so activate() does not clear them as a login change.
    deck.api = api
    let cam0Img = try makeTestImage(width: 64, height: 36, shade: 40)
    let cam1Img = try makeTestImage(width: 64, height: 36, shade: 200)
    let past = Date.now.addingTimeInterval(-600)
    overview.insertForTesting(camera: "0", time: past, image: cam0Img)
    overview.insertForTesting(camera: "1", time: past, image: cam1Img)

    let surface = VideoSurface.Surface(frame: CGRect(x: 0, y: 0, width: 320, height: 180))
    surface.bind(deck.video)
    let cover = ReviewImage(frame: CGRect(x: 0, y: 0, width: 320, height: 180))
    deck.cover = cover

    // Control display readiness deterministically per AVSampleBufferDisplayLayer instance.
    var readyLayers = Set<ObjectIdentifier>()
    deck.video.displayReadinessOverride = { layer in readyLayers.contains(ObjectIdentifier(layer)) }

    // Start playing a recording on camera 0.
    deck.live = false
    deck.position = past
    deck.playing = true
    deck.activate(api, ids: ["0", "1"])

    let layer0 = deck.video.layer
    let token0 = deck.video.currentRequestTokenForTesting
    #expect(layer0.superlayer === surface.layer)
    #expect(cover.alpha == 1)
    #expect(cover.image === cam0Img)

    // Enqueueing camera 0's frame before VideoToolbox finishes decoding must NOT fade cover.
    deck.video.deliverWorkerEventForTesting(token: token0, state: .playing, hasPicture: true, time: past)
    deck.frame()
    #expect(!deck.video.hasPicture)
    #expect(cover.alpha == 1)

    // Once camera 0's layer actually reports readyForDisplay, cover fades cleanly.
    readyLayers.insert(ObjectIdentifier(layer0))
    deck.video.refreshDisplayReadiness()
    deck.frame()
    #expect(deck.video.hasPicture)
    #expect(cover.alpha == 0)

    // Switch to camera 1 while camera 0's recording is playing.
    deck.choose("1")
    let layer1 = deck.video.layer
    let token1 = deck.video.currentRequestTokenForTesting

    // Old camera 0 layer must be removed immediately and replaced synchronously on the surface.
    #expect(layer1 !== layer0)
    #expect(layer0.superlayer == nil)
    #expect(layer1.superlayer === surface.layer)
    #expect(!deck.video.hasPicture)
    #expect(deck.video.time == nil)
    #expect(cover.alpha == 1)
    #expect(cover.image === cam1Img)

    // Stale callbacks from camera 0's request must be ignored and must never fade cover.
    deck.video.deliverWorkerEventForTesting(token: token0, state: .playing, hasPicture: true, time: past.addingTimeInterval(1))
    deck.frame()
    #expect(!deck.video.hasPicture)
    #expect(deck.video.time == nil)
    #expect(cover.alpha == 1)

    // Camera 1's first frame arrives and is enqueued, but VideoToolbox has not decoded it yet:
    // cover MUST stay opaque so nothing underneath is revealed prematurely.
    deck.video.deliverWorkerEventForTesting(token: token1, state: .playing, hasPicture: true, time: past)
    deck.frame()
    #expect(!deck.video.hasPicture)
    #expect(cover.alpha == 1)

    // VideoToolbox finishes decoding camera 1's frame and the new layer becomes readyForDisplay:
    // only now may cover reveal.
    readyLayers.insert(ObjectIdentifier(layer1))
    deck.video.refreshDisplayReadiness()
    deck.frame()
    #expect(deck.video.hasPicture)
    #expect(cover.alpha == 0)
}

@MainActor @Test func reviewJumpsEventsLiveAndPausedTransitionsClearOldDisplayBeforeReveal() throws {
    let api = API(server: try #require(URL(string: "http://192.0.2.1:8799")), token: "transitions-test")
    let overview = Strips()
    let detail = Strips()
    let deck = ReviewDeck(overview: overview, detail: detail)
    deck.reduceMotion = true
    defer { deck.forget(token: nil) }

    deck.api = api
    let now = Date.now
    let past1 = now.addingTimeInterval(-3600)
    let past2 = now.addingTimeInterval(-7200)
    let eventTime = now.addingTimeInterval(-1800)
    let img0 = try makeTestImage(width: 64, height: 36, shade: 80)
    let img1 = try makeTestImage(width: 64, height: 36, shade: 180)
    overview.insertForTesting(camera: "0", time: past1, image: img0)
    overview.insertForTesting(camera: "1", time: past1, image: img1)

    let surface = VideoSurface.Surface(frame: CGRect(x: 0, y: 0, width: 320, height: 180))
    surface.bind(deck.video)
    let cover = ReviewImage(frame: CGRect(x: 0, y: 0, width: 320, height: 180))
    deck.cover = cover

    var readyLayers = Set<ObjectIdentifier>()
    deck.video.displayReadinessOverride = { layer in readyLayers.contains(ObjectIdentifier(layer)) }

    func finishDecode(state: VideoStream.State, at date: Date) {
        let token = deck.video.currentRequestTokenForTesting
        let layer = deck.video.layer
        deck.video.deliverWorkerEventForTesting(token: token, state: state, hasPicture: true, time: date)
        deck.frame()
        #expect(!deck.video.hasPicture)
        #expect(cover.alpha == 1)
        readyLayers.insert(ObjectIdentifier(layer))
        deck.video.refreshDisplayReadiness()
        deck.frame()
        #expect(deck.video.hasPicture)
        #expect(cover.alpha == 0)
    }

    // 1. Start playing a recording at past1.
    deck.live = false
    deck.position = past1
    deck.playing = true
    deck.activate(api, ids: ["0", "1"])
    finishDecode(state: .playing, at: past1)

    // 2. Jump far away on the same camera.
    let beforeJump = deck.video.layer
    deck.seek(past2, play: true)
    #expect(deck.video.layer !== beforeJump)
    #expect(beforeJump.superlayer == nil)
    #expect(!deck.video.hasPicture && cover.alpha == 1)
    finishDecode(state: .playing, at: past2)

    // 3. Jump to an event (next / previous event).
    let beforeEvent = deck.video.layer
    let mark = Timeline.Mark(id: "ev1", label: "person", from: eventTime, to: eventTime.addingTimeInterval(6))
    deck.jumpEvent(mark)
    #expect(deck.video.layer !== beforeEvent)
    #expect(beforeEvent.superlayer == nil)
    #expect(!deck.video.hasPicture && cover.alpha == 1)
    finishDecode(state: .playing, at: eventTime.addingTimeInterval(-3))

    // 4. Recording -> Live.
    let beforeLive = deck.video.layer
    deck.seek(.now)
    #expect(deck.live)
    #expect(deck.video.layer !== beforeLive)
    #expect(beforeLive.superlayer == nil)
    #expect(!deck.video.hasPicture && cover.alpha == 1)
    finishDecode(state: .playing, at: .now)

    // 5. Live -> Recording.
    let beforeRec = deck.video.layer
    deck.seek(past1, play: true)
    #expect(!deck.live)
    #expect(deck.video.layer !== beforeRec)
    #expect(beforeRec.superlayer == nil)
    #expect(!deck.video.hasPicture && cover.alpha == 1)
    finishDecode(state: .playing, at: past1)

    // 6. Paused camera switch (still mode).
    deck.toggle()
    #expect(!deck.playing)
    let beforeStill = deck.video.layer
    deck.choose("1")
    #expect(deck.video.layer !== beforeStill)
    #expect(beforeStill.superlayer == nil)
    #expect(!deck.video.hasPicture && cover.alpha == 1)
    finishDecode(state: .idle, at: past1)

    // 7. Rapid switch camera 1 -> camera 0 -> camera 1 drops intermediate callbacks.
    deck.seek(past1, play: true)
    finishDecode(state: .playing, at: past1)
    deck.choose("0")
    let midToken = deck.video.currentRequestTokenForTesting
    let midLayer = deck.video.layer
    deck.choose("1")
    let finalLayer = deck.video.layer
    #expect(midLayer.superlayer == nil && finalLayer.superlayer === surface.layer)
    readyLayers.insert(ObjectIdentifier(midLayer))
    deck.video.deliverWorkerEventForTesting(token: midToken, state: .playing, hasPicture: true, time: past1)
    deck.frame()
    #expect(!deck.video.hasPicture && cover.alpha == 1)
    finishDecode(state: .playing, at: past1)
}

@MainActor @Test func videoStreamAutoResetsOnCameraOrModeChangeAndKeepsSameCameraStillScrub() throws {
    let api = API(server: try #require(URL(string: "http://192.0.2.1:8799")), token: "vs-mode-test")
    let stream = VideoStream()
    defer { stream.stop() }
    var readyLayers = Set<ObjectIdentifier>()
    stream.displayReadinessOverride = { layer in readyLayers.contains(ObjectIdentifier(layer)) }

    let t0 = Date.now.addingTimeInterval(-300)
    stream.play(api, camera: "0", from: t0)
    let recLayer = stream.layer
    readyLayers.insert(ObjectIdentifier(recLayer))
    stream.deliverWorkerEventForTesting(
        token: stream.currentRequestTokenForTesting, state: .playing, hasPicture: true, time: t0)
    #expect(stream.hasPicture)

    // Same-camera scrub still (e.g. EventView slider) keeps the existing layer without black flash.
    stream.pause()
    stream.still(api, camera: "0", at: t0.addingTimeInterval(2))
    #expect(stream.layer === recLayer)

    // Switching camera automatically replaces the display layer even with default clearDisplayedImage=false.
    stream.play(api, camera: "1", from: t0)
    let cam1Layer = stream.layer
    #expect(cam1Layer !== recLayer)
    #expect(!stream.hasPicture)
    #expect(stream.time == nil)

    // Switching from recording to live on the same camera also automatically replaces the layer.
    stream.live(api, camera: "1", main: true)
    #expect(stream.layer !== cam1Layer)
    #expect(!stream.hasPicture)
}

@MainActor @Test func reviewActivateIsIdempotentSoTabReturnIssuesOnlyOneRequest() throws {
    let api = API(server: try #require(URL(string: "http://192.0.2.1:8799")), token: "tab-return-test")
    let deck = ReviewDeck()
    defer { deck.forget(token: nil) }

    let past = Date.now.addingTimeInterval(-300)
    deck.live = false
    deck.position = past
    deck.playing = true

    // Simulates onAppear followed immediately by onChange(of: Session) on tab return.
    deck.activate(api, ids: ["0", "1"])
    let firstToken = deck.video.currentRequestTokenForTesting
    let firstLayer = deck.video.layer

    deck.activate(api, ids: ["0", "1"])
    #expect(deck.video.currentRequestTokenForTesting == firstToken)
    #expect(deck.video.layer === firstLayer)

    // Leaving the tab and coming back starts exactly one new request.
    deck.stop()
    #expect(!deck.active)
    deck.activate(api, ids: ["0", "1"])
    let resumedToken = deck.video.currentRequestTokenForTesting
    #expect(resumedToken > firstToken)
    deck.activate(api, ids: ["0", "1"])
    #expect(deck.video.currentRequestTokenForTesting == resumedToken)
}

@Test func eventTargetPixelsAndCompactStripBlocksAdaptToSlowLinks() {
    // Event thumbnails step down cleanly on constrained links while keeping detail on fast links.
    #expect(Frames.eventTargetPixels(points: 72, scale: 3, constrained: true) == 320)
    #expect(Frames.eventTargetPixels(points: 132, scale: 3, constrained: true) == 320)
    #expect(Frames.eventTargetPixels(points: 132, scale: 3, constrained: false) == 480)
    #expect(Frames.eventTargetPixels(points: 370, scale: 3, constrained: true) == 640)
    #expect(Frames.eventTargetPixels(points: 370, scale: 3, constrained: false) == 960)
    #expect(Frames.eventTargetPixels(points: 800, scale: 3, constrained: true) == 960)
    #expect(Frames.eventTargetPixels(points: 800, scale: 3, constrained: false) == 1600)

    // 2-second detail strip blocks span 60 seconds (30 frames) instead of 120 seconds,
    // and width-tagged blocks keep distinct filenames from full-resolution blocks.
    let base = Date(timeIntervalSince1970: 1_700_000_000)
    let detailBlocks = StripBlock.alignedBlocks(
        camera: "cam0", from: base, to: base.addingTimeInterval(30), every: 2, width: 320)
    #expect(detailBlocks.count == 1)
    #expect(detailBlocks[0].endSec - detailBlocks[0].startSec == 60)
    #expect(detailBlocks[0].filename.hasSuffix("_w320.strip"))
    let fullBlock = StripBlock.alignedBlocks(
        camera: "cam0", from: base, to: base.addingTimeInterval(30), every: 2)
    #expect(fullBlock[0].filename != detailBlocks[0].filename)
}

@Test func eventPageCacheRoundTripsAndClearsOnLogout() async throws {
    let token = "event-cache-test-\(UUID().uuidString)"
    defer { Task { await Frames.clear(token) } }
    let now = Date(timeIntervalSince1970: 1_700_000_123)
    let page = EventPage(
        events: [
            Event(
                id: "ev1", cameraId: "cam0", label: "person", startedAt: now,
                endedAt: now.addingTimeInterval(6), zones: ["Path"], starred: true,
                reviewed: false, hasRecording: true, note: "Checked"),
        ],
        next: "1700000123000_ev1")
    await Frames.saveEventPage(token, page: page)
    #expect(Frames.preloadedEventPage(token) == page)
    Frames.clearMemory(token)
    #expect(Frames.preloadedEventPage(token) == nil)
    if !Frames.isMockSession {
        #expect(Frames.loadEventPageSync(token) == page)
        #expect(Frames.preloadedEventPage(token) == page)
    }
    await Frames.clear(token)
    #expect(Frames.preloadedEventPage(token) == nil)
    #expect(Frames.loadEventPageSync(token) == nil)
}

@Test func eventFetchPoolCoalescesConcurrentRequestsForSameThumbnail() async throws {
    let counter = Mutex<Int>(0)
    let key = EventFetchPool.Key(token: "coalesce-\(UUID().uuidString)", id: "ev42", width: 640)
    let sample = Data([0xFF, 0xD8, 0x01, 0xFF, 0xD9])
    async let first = EventFetchPool.shared.fetch(key: key, interactive: false) {
        counter.withLock { $0 += 1 }
        try await Task.sleep(for: .milliseconds(60))
        return EventFetchPool.Payload(bytes: sample, boxHeader: "0.1,0.2,0.3,0.4", width: 640, cacheable: true)
    }
    try await Task.sleep(for: .milliseconds(10))
    async let second = EventFetchPool.shared.fetch(key: key, interactive: true) {
        counter.withLock { $0 += 1 }
        return EventFetchPool.Payload(bytes: sample, boxHeader: "0.1,0.2,0.3,0.4", width: 640, cacheable: true)
    }
    let (a, b) = try await (first, second)
    #expect(a.bytes == sample && b.bytes == sample)
    #expect(a.boxHeader == "0.1,0.2,0.3,0.4" && b.boxHeader == "0.1,0.2,0.3,0.4")
    #expect(counter.withLock { $0 } == 1)
}

@MainActor @Test func coldStartScrubPreviewDoesNotCancelAndRestartOnRepeatedPrepareCalls() throws {
    let api = API(server: try #require(URL(string: "http://192.0.2.1:8799")), token: "scrub-start-test")
    let previews = ScrubPreviews()
    defer { previews.clear() }
    let now = Date.now.addingTimeInterval(-60)

    // Repeated frame() ticks while the cold-start strip request is still in flight
    // must keep the single in-flight request alive instead of cancelling and restarting it.
    for _ in 0..<5 {
        previews.prepare(api, camera: "cam0", primary: true, time: now, window: 300, direction: 0)
    }
    #expect(previews.first)
    #expect(previews.stripRequestsStarted == 1)

    // Jumping far outside the initial span starts a fresh request for the new range.
    previews.prepare(
        api, camera: "cam0", primary: true, time: now.addingTimeInterval(-3600), window: 300, direction: 0)
    #expect(previews.stripRequestsStarted == 2)
}

@Test func eventsPageStateDeduplicatesAndDropsStalePaginationOnConcurrentRefresh() {
    let base = Date(timeIntervalSince1970: 1_700_000_000)
    func makeEvent(_ id: String, offset: Double) -> Event {
        Event(
            id: id, cameraId: "cam0", label: "person", startedAt: base.addingTimeInterval(offset),
            endedAt: base.addingTimeInterval(offset + 5), zones: nil, starred: false,
            reviewed: false, hasRecording: true, note: nil)
    }

    var state = EventsPageState(
        page: EventPage(events: [makeEvent("e1", offset: 30), makeEvent("e2", offset: 20)], next: "c1"))

    // 1. Tapping "More" twice issues only one in-flight page load.
    let firstMore = state.beginMore()
    #expect(firstMore?.cursor == "c1")
    #expect(state.beginMore() == nil)

    // 2. Overlapping boundary event ("e2") is deduplicated safely on append.
    let applied = state.applyMore(
        generation: firstMore!.generation, cursor: firstMore!.cursor,
        page: EventPage(events: [makeEvent("e2", offset: 20), makeEvent("e3", offset: 10)], next: "c2"))
    #expect(applied)
    #expect(state.rows.map(\.id) == ["e1", "e2", "e3"])
    #expect(state.next == "c2")

    // 3. Page 1 refresh racing with in-flight "More" drops the stale page-2 response.
    let slowMore = state.beginMore()
    #expect(slowMore?.cursor == "c2")
    let refreshGen = state.beginFirst()
    #expect(state.beginMore() == nil)
    let freshApplied = state.applyFirst(
        generation: refreshGen,
        page: EventPage(events: [makeEvent("e0", offset: 40), makeEvent("e1", offset: 30)], next: "c1-new"))
    #expect(freshApplied)
    let staleApplied = state.applyMore(
        generation: slowMore!.generation, cursor: slowMore!.cursor,
        page: EventPage(events: [makeEvent("e4", offset: 0)], next: nil))
    #expect(!staleApplied)
    #expect(state.rows.map(\.id) == ["e0", "e1"])
    #expect(state.next == "c1-new")
}

@MainActor @Test func liveEventUpdatePreservesUserFlagsAndAppliesRapidUpdatesInOrder() {
    let now = Date(timeIntervalSince1970: 1_700_000_000)
    let existing = Event(
        id: "ev1", cameraId: "cam0", label: "motion", startedAt: now, endedAt: nil,
        zones: ["drive"], starred: true, reviewed: true, hasRecording: true, note: "delivery")

    // Older server sends live ongoing event.updated without user-set flags.
    let liveFromOldServer = Event(
        id: "ev1", cameraId: "cam0", label: "person", startedAt: now, endedAt: nil,
        zones: ["drive", "porch"], starred: false, reviewed: false, hasRecording: true, note: nil)
    let mergedLive = existing.mergingLiveUpdate(liveFromOldServer, preserveUserFlags: true)
    #expect(mergedLive.label == "person")
    #expect(mergedLive.zones == ["drive", "porch"])
    #expect(mergedLive.starred == true)
    #expect(mergedLive.reviewed == true)
    #expect(mergedLive.note == "delivery")

    // Explicit user PATCH can clear starred/reviewed/note.
    let userUnstar = Event(
        id: "ev1", cameraId: "cam0", label: "person", startedAt: now, endedAt: nil,
        zones: ["drive", "porch"], starred: false, reviewed: false, hasRecording: true, note: "")
    let mergedPatch = existing.mergingLiveUpdate(userUnstar, preserveUserFlags: false)
    #expect(mergedPatch.starred == false)
    #expect(mergedPatch.reviewed == false)
    #expect(mergedPatch.note == "")

    // Rapid updates for distinct events are all retained in sequence.
    let store = Store.shared
    let startSeq = store.eventUpdateRevision
    let evA = Event(
        id: "rapid-a", cameraId: "cam0", label: "person", startedAt: now, endedAt: nil,
        zones: nil, starred: true, reviewed: false, hasRecording: true, note: nil)
    let evB = Event(
        id: "rapid-b", cameraId: "cam0", label: "car", startedAt: now, endedAt: now.addingTimeInterval(5),
        zones: nil, starred: false, reviewed: true, hasRecording: true, note: nil)
    store.recordEventUpdate(evA, preserveUserFlags: true)
    store.recordEventUpdate(evB, preserveUserFlags: false)
    let delivered = store.recentEventUpdates.filter { $0.seq > startSeq }
    #expect(delivered.map(\.update.event.id) == ["rapid-a", "rapid-b"])
    #expect(delivered.map(\.update.preserveUserFlags) == [true, false])
}

@Test func nonCacheableThumbnailsExpireUseActualWidthAndDropStaleInvalidations() async throws {
    let token = "thumb-ttl-test-\(UUID().uuidString)"
    Frames.activateToken(token)
    defer { Task { await Frames.clear(token) } }

    let smallCG = try makeTestImage(width: 320, height: 180, shade: 90)
    let sharpCG = try makeTestImage(width: 640, height: 360, shade: 180)
    let smallPic = DetectionPicture(image: smallCG, label: "Person", preview: nil, boxBounds: nil)
    let sharpPic = DetectionPicture(image: sharpCG, label: "Person", preview: nil, boxBounds: nil)

    // 1. Early 320px non-cacheable still records real width (320) and expires after TTL.
    let t0 = 10_000.0
    let gen0 = Frames.currentEventGeneration(token: token, id: "ev1")
    #expect(Frames.rememberEventPicture(
        token: token, id: "ev1", style: .outline, picture: smallPic,
        pixelWidth: smallPic.image.width, cacheable: false,
        expectedGeneration: gen0, now: t0))
    #expect(Frames.cachedEventMemory(token: token, id: "ev1", style: .outline, minPixels: 540, now: t0 + 1) == nil)
    #expect(Frames.cachedEventMemory(token: token, id: "ev1", style: .outline, minPixels: 240, now: t0 + 1) != nil)
    #expect(Frames.cachedEventMemory(
        token: token, id: "ev1", style: .outline, minPixels: 240, now: t0 + Frames.ephemeralEventTTL + 0.5) == nil)

    // 2. Distinct DetectionPicture styles (.outline, .tagged, .notification) do not collide.
    #expect(Frames.rememberEventPicture(
        token: token, id: "ev2", style: .outline, picture: sharpPic,
        pixelWidth: sharpPic.image.width, cacheable: true, now: t0))
    #expect(Frames.cachedEventMemory(token: token, id: "ev2", style: .outline, minPixels: 540, now: t0 + 999) != nil)
    #expect(Frames.cachedEventMemory(token: token, id: "ev2", style: .tagged, minPixels: 540, now: t0 + 999) == nil)
    #expect(Frames.cachedEventMemory(token: token, id: "ev2", style: .notification, minPixels: 540, now: t0 + 999) == nil)

    // 3. Stale in-flight decode finishing after invalidateEvent is dropped instead of repopulating cache.
    let staleGen = Frames.currentEventGeneration(token: token, id: "ev3")
    Frames.invalidateEvent(token: token, id: "ev3")
    #expect(!Frames.rememberEventPicture(
        token: token, id: "ev3", style: .outline, picture: smallPic,
        pixelWidth: smallPic.image.width, cacheable: true, expectedGeneration: staleGen, now: t0))
    #expect(Frames.cachedEventMemory(token: token, id: "ev3", style: .outline, minPixels: 240, now: t0) == nil)

    // 4. Logout revocation blocks late disk/memory writes after Frames.clear without another clear.
    let tokenGenBeforeLogout = try #require(Frames.tokenGeneration(token))
    Frames.revokeToken(token)
    await Frames.clear(token)
    let page = EventPage(events: [], next: nil)
    await Frames.saveEventPage(token, page: page)
    Frames.writeEventDisk(
        token: token, id: "ev4", bytes: Data([0xFF, 0xD8, 0xFF, 0xD9]), boxHeader: nil, storedWidth: 640,
        expectedTokenGeneration: tokenGenBeforeLogout)
    await Frames.drainDiskQueue()
    #expect(Frames.preloadedEventPage(token) == nil)
    #expect(!FileManager.default.fileExists(atPath: Frames.directory(token).path))
}

@Test func invalidateEventDoesNotCancelInteractiveThumbnailFetch() async throws {
    let token = "inv-interactive-\(UUID().uuidString)"
    Frames.activateToken(token)
    defer { Task { await Frames.clear(token) } }

    let sample0 = Data([0xFF, 0xD8, 0x01, 0xFF, 0xD9])
    let sample1 = Data([0xFF, 0xD8, 0x02, 0xFF, 0xD9])

    let gen0 = Frames.currentEventGeneration(token: token, id: "ev1")
    let interactiveKey = EventFetchPool.Key(token: token, id: "ev1", width: 640, generation: gen0)
    let bgKey = EventFetchPool.Key(token: token, id: "ev2", width: 640, generation: 0)

    let interactiveTask = Task {
        try await EventFetchPool.shared.fetch(key: interactiveKey, interactive: true) {
            try await Task.sleep(for: .milliseconds(80))
            return EventFetchPool.Payload(bytes: sample0, boxHeader: nil, width: 640, cacheable: false)
        }
    }
    let backgroundTask = Task {
        try await EventFetchPool.shared.fetch(key: bgKey, interactive: false) {
            try await Task.sleep(for: .milliseconds(400))
            return EventFetchPool.Payload(bytes: sample0, boxHeader: nil, width: 640, cacheable: false)
        }
    }

    try await Task.sleep(for: .milliseconds(20))
    // Invalidate both events while downloads are in flight.
    Frames.invalidateEvent(token: token, id: "ev1")
    Frames.invalidateEvent(token: token, id: "ev2")
    let gen1 = Frames.currentEventGeneration(token: token, id: "ev1")
    #expect(gen1 != gen0)

    // New fetch for ev1 at gen1 starts independently while interactive gen0 finishes cleanly.
    let gen1Key = EventFetchPool.Key(token: token, id: "ev1", width: 640, generation: gen1)
    let refreshed = try await EventFetchPool.shared.fetch(key: gen1Key, interactive: true) {
        EventFetchPool.Payload(bytes: sample1, boxHeader: nil, width: 640, cacheable: true)
    }
    let interactiveResult = try await interactiveTask.value
    #expect(interactiveResult.bytes == sample0)
    #expect(refreshed.bytes == sample1)

    // Background-only fetch for ev2 was cancelled by invalidateEvent.
    let bgCancelled: Bool
    do {
        _ = try await backgroundTask.value
        bgCancelled = false
    } catch {
        bgCancelled = true
    }
    #expect(bgCancelled)
}

@MainActor @Test func eventPreviewAppliesUpdatesRecordedBetweenPrefetchAndFirstEventsOpen() throws {
    let now = Date(timeIntervalSince1970: 1_700_000_000)
    let api = API(server: try #require(URL(string: "http://192.0.2.1:8799")), token: "preview-seq-test")
    let store = Store.shared

    // 1. Wall prefetch starts at seqBeforePrefetch with event ev1 unreviewed.
    let seqBeforePrefetch = store.eventUpdateRevision
    let unreviewed = Event(
        id: "ev-viewed-early", cameraId: "cam0", label: "person", startedAt: now,
        endedAt: now.addingTimeInterval(4), zones: nil, starred: false, reviewed: false,
        hasRecording: true, note: nil)
    let preview = EventPreview(
        key: EventPreview.Key(api: api, revision: store.eventsRevision),
        page: EventPage(events: [unreviewed], next: nil),
        updateSeq: seqBeforePrefetch)

    // 2. Before Events tab ever opens, user views the event from a camera/notification.
    let reviewed = Event(
        id: unreviewed.id, cameraId: unreviewed.cameraId, label: unreviewed.label,
        startedAt: unreviewed.startedAt, endedAt: unreviewed.endedAt, zones: nil,
        starred: true, reviewed: true, hasRecording: true, note: "seen")
    store.recordEventUpdate(reviewed, preserveUserFlags: false)

    // 3. EventsView initializes from preview.updateSeq and drains updates since prefetch.
    var state = EventsPageState(page: preview.page)
    var appliedSeq = preview.updateSeq
    let outcome = state.applyUpdates(
        store.recentEventUpdates, after: &appliedSeq, filter: EventFilter())
    #expect(outcome.changed)
    #expect(state.rows.first?.reviewed == true)
    #expect(state.rows.first?.starred == true)
    #expect(state.rows.first?.note == "seen")
    #expect(appliedSeq == store.eventUpdateRevision)

    // 4. An update arriving during loadFirst is also reapplied onto the fresh server page.
    let seqBeforeFirst = store.eventUpdateRevision
    let loadGen = state.beginFirst()
    let starredOff = Event(
        id: unreviewed.id, cameraId: unreviewed.cameraId, label: unreviewed.label,
        startedAt: unreviewed.startedAt, endedAt: unreviewed.endedAt, zones: nil,
        starred: false, reviewed: true, hasRecording: true, note: "seen")
    store.recordEventUpdate(starredOff, preserveUserFlags: false)
    let appliedFirst = state.applyFirst(generation: loadGen, page: EventPage(events: [unreviewed], next: nil))
    #expect(appliedFirst)
    var postFetchSeq = seqBeforeFirst
    let reapplied = state.applyUpdates(
        store.recentEventUpdates, after: &postFetchSeq, filter: EventFilter())
    #expect(reapplied.changed)
    #expect(state.rows.first?.reviewed == true)
    #expect(state.rows.first?.starred == false)
}

@Test func alertThumbnailFetcherRacesLocalAndRemoteAndEnforcesBudget() async throws {
    let pin = String(repeating: "a", count: 64)
    let remoteServer = try #require(URL(string: "https://jiris.example.com"))
    let localAddr = "192.0.2.42:8481"
    let path = "/api/v1/events/evt1/thumbnail?access_token=scopedtok"
    let session = Session(
        server: remoteServer, token: "session-tok", needsPassword: false, fingerprint: nil,
        local: LocalAccess(addresses: [localAddr], fingerprint: pin, remote: "jiris.example.com"))

    // Candidates include pinned local endpoint (no H3) + public remote endpoint (H3 capable).
    let list = AlertThumbnailFetcher.candidates(for: session, path: path, event: "evt1")
    #expect(list.count == 2)
    #expect(list[0].isLocal && list[0].api.transport?.fingerprint == pin)
    #expect(!list[1].isLocal && list[1].api.transport == nil)
    let localReq = try list[0].api.alertRequest(list[0].url, timeout: 3.5)
    let remoteReq = try list[1].api.alertRequest(list[1].url, timeout: 3.5)
    #expect(!localReq.assumesHTTP3Capable)
    #expect(remoteReq.assumesHTTP3Capable)
    #expect(localReq.networkServiceType == .responsiveData)
    #expect(remoteReq.networkServiceType == .responsiveData)

    // Invalid pin produces no local candidates (remote still included).
    let badPinSession = Session(
        server: remoteServer, token: "session-tok", needsPassword: false, fingerprint: nil,
        local: LocalAccess(addresses: [localAddr], fingerprint: "not-a-pin", remote: nil))
    #expect(AlertThumbnailFetcher.candidates(for: badPinSession, path: path, event: "evt1").count == 1)

    let jpegPayload = Data([0xff, 0xd8, 0xff, 0xd9])
    @Sendable func okResponse(_ url: URL) throws -> HTTPURLResponse {
        try #require(HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil))
    }

    // 1. Home Wi-Fi: fast local wins before slow remote finishes.
    let home = await AlertThumbnailFetcher.fetch(session: session, path: path, event: "evt1", budget: .seconds(2)) {
        api, url, _ in
        if api.transport == nil {
            try await Task.sleep(for: .milliseconds(300))
        }
        return (jpegPayload, try okResponse(url))
    }
    #expect(home?.usedLocal == true)
    #expect(home?.data == jpegPayload)

    // 2. Cellular: local fails fast, remote still wins cleanly.
    let cellular = await AlertThumbnailFetcher.fetch(session: session, path: path, event: "evt1", budget: .seconds(2)) {
        api, url, _ in
        if api.transport != nil { throw URLError(.cannotConnectToHost) }
        try await Task.sleep(for: .milliseconds(25))
        return (jpegPayload, try okResponse(url))
    }
    #expect(cellular?.usedLocal == false)
    #expect(cellular?.data == jpegPayload)

    // 3. Stalled cellular: hard budget cancels hung requests promptly.
    let stalledStart = ContinuousClock.now
    let stalled = await AlertThumbnailFetcher.fetch(
        session: session, path: path, event: "evt1", budget: .milliseconds(120)
    ) { _, _, _ in
        try await Task.sleep(for: .seconds(10))
        throw URLError(.timedOut)
    }
    let stalledElapsed = ContinuousClock.now - stalledStart
    #expect(stalled == nil)
    #expect(stalledElapsed < .milliseconds(600))

    // 4. Offline: all candidates fail immediately without waiting for budget.
    let offlineStart = ContinuousClock.now
    let offline = await AlertThumbnailFetcher.fetch(
        session: session, path: path, event: "evt1", budget: .seconds(5)
    ) { _, _, _ in
        throw URLError(.notConnectedToInternet)
    }
    let offlineElapsed = ContinuousClock.now - offlineStart
    #expect(offline == nil)
    #expect(offlineElapsed < .milliseconds(400))

    // 5. Oversized payload exceeding NSE memory cap is rejected.
    let huge = Data(repeating: 0xAA, count: 1024)
    let oversized = await AlertThumbnailFetcher.fetch(
        session: session, path: path, event: "evt1", budget: .seconds(2), maxBytes: 512
    ) { _, url, _ in
        (huge, try okResponse(url))
    }
    #expect(oversized == nil)

    AlertThumbnailFetcher.clearWarmTransport()
}

@Test func alertDeliveryDataPathMarksBoxSkipsMotionDecodeAndRejectsCorruptJPEG() throws {
    let image = try makeTestImage(width: 640, height: 360, shade: 140)
    let bytes = NSMutableData()
    let encoder = try #require(CGImageDestinationCreateWithData(bytes, UTType.jpeg.identifier as CFString, 1, nil))
    CGImageDestinationAddImage(encoder, image, nil)
    try #require(CGImageDestinationFinalize(encoder))
    let validJPEG = bytes as Data
    let url = try #require(URL(string: "https://jiris.example.com/api/v1/events/1/thumbnail"))

    // 1. Person with Jiris-Box -> produces marked JPEG attachment using PR #24 .notification style
    //    (tight upper-body square crop, thin outline, NO orange text pill baked into the JPEG).
    let header = "0.4,0.2,0.12,0.6"
    let boxResponse = try #require(HTTPURLResponse(
        url: url, statusCode: 200, httpVersion: nil, headerFields: ["Jiris-Box": header]))
    let personOut = URL.temporaryDirectory.appending(path: UUID().uuidString + ".jpg")
    let smallBoxOutA = URL.temporaryDirectory.appending(path: UUID().uuidString + ".jpg")
    let smallBoxOutB = URL.temporaryDirectory.appending(path: UUID().uuidString + ".jpg")
    defer {
        try? FileManager.default.removeItem(at: personOut)
        try? FileManager.default.removeItem(at: smallBoxOutA)
        try? FileManager.default.removeItem(at: smallBoxOutB)
    }
    let personSrc = try #require(CGImageSourceCreateWithData(validJPEG as CFData, nil))
    let personOpts = try AlertDelivery.prepare(personSrc, output: personOut, response: boxResponse, word: "person") {
        try validJPEG.write(to: $0)
    }
    let clipDict = try #require(personOpts[UNNotificationAttachmentOptionsThumbnailClippingRectKey] as? NSDictionary)
    let clipRect = try #require(CGRect(dictionaryRepresentation: clipDict))
    let expectedCrop = try #require(DetectionBox(header)).notificationPreview(in: CGSize(width: 640, height: 360), person: true)
    #expect(abs(clipRect.minX - expectedCrop.minX) < 0.001)
    #expect(abs(clipRect.minY - expectedCrop.minY) < 0.001)
    #expect(abs(clipRect.width - expectedCrop.width) < 0.001)
    #expect(abs(clipRect.height - expectedCrop.height) < 0.001)
    // Verify no text pill is baked in: for a small box where person/car crop sides match, both render identical JPEGs.
    let smallBoxResp = try #require(HTTPURLResponse(
        url: url, statusCode: 200, httpVersion: nil, headerFields: ["Jiris-Box": "0.2,0.3,0.1,0.25"]))
    let smallSrcA = try #require(CGImageSourceCreateWithData(validJPEG as CFData, nil))
    let smallSrcB = try #require(CGImageSourceCreateWithData(validJPEG as CFData, nil))
    _ = try AlertDelivery.prepare(smallSrcA, output: smallBoxOutA, response: smallBoxResp, word: "person") {
        try validJPEG.write(to: $0)
    }
    _ = try AlertDelivery.prepare(smallSrcB, output: smallBoxOutB, response: smallBoxResp, word: "car") {
        try validJPEG.write(to: $0)
    }
    #expect(try Data(contentsOf: smallBoxOutA) == Data(contentsOf: smallBoxOutB))

    var boxAttachment: UNNotificationAttachment?
    let boxDelivery = AlertDelivery(content: UNMutableNotificationContent()) { result in
        boxAttachment = result.attachments.first
    }
    boxDelivery.deliver(data: validJPEG, response: boxResponse, event: "1", word: "person")
    #expect(boxAttachment != nil)
    if let boxAttachment { try? FileManager.default.removeItem(at: boxAttachment.url) }

    // 2. Motion without box -> fast no-decode path preserves valid JPEG attachment.
    let plainResponse = try #require(HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil, headerFields: nil))
    var motionAttachment: UNNotificationAttachment?
    let motionDelivery = AlertDelivery(content: UNMutableNotificationContent()) { result in
        motionAttachment = result.attachments.first
    }
    motionDelivery.deliver(data: validJPEG, response: plainResponse, event: "2", word: "motion")
    #expect(motionAttachment != nil)
    if let motionAttachment { try? FileManager.default.removeItem(at: motionAttachment.url) }

    // 3. Corrupt JPEG on no-box path -> rejected cleanly, alert delivered once with no attachment.
    var corruptCalls = 0
    let corruptDelivery = AlertDelivery(content: UNMutableNotificationContent()) { result in
        corruptCalls += 1
        #expect(result.attachments.isEmpty)
    }
    corruptDelivery.deliver(data: Data([0xff, 0xd8, 0x00, 0xff]), response: plainResponse, event: "3", word: "motion")
    corruptDelivery.finish()
    #expect(corruptCalls == 1)

    // 4. Oversized payload rejected cleanly without writing an attachment.
    var oversizedCalls = 0
    let oversizedDelivery = AlertDelivery(content: UNMutableNotificationContent()) { result in
        oversizedCalls += 1
        #expect(result.attachments.isEmpty)
    }
    oversizedDelivery.deliver(
        data: Data(repeating: 0, count: AlertThumbnailFetcher.maxResponseBytes + 1),
        response: plainResponse, event: "4", word: "motion")
    #expect(oversizedCalls == 1)
}

@Test func notificationContractAndPartialUpdates() throws {
    let raw = Data("""
        {"quiet_when_home":true,"night":{"from":"23:00","to":"06:00"},
         "home":{"latitude":0,"longitude":0,"radius_m":350},"phone_state":"unknown",
         "somebody_home":null,"mutes":[{"camera_id":"cam-1","until":"2027-01-01T18:30:00.234Z"}]}
        """.utf8)
    let settings = try API.decoder.decode(NotificationSettings.self, from: raw)
    #expect(settings.home?.radiusM == 350)
    #expect(settings.night == .standard)
    #expect(settings.phoneState == .unknown)
    #expect(settings.somebodyHome == nil)
    #expect(settings.mutes.first?.cameraId == "cam-1")
    let minimal = Data(#"{"quiet_when_home":false,"night":null,"home":null,"phone_state":"away","mutes":[]}"#.utf8)
    let disabled = try API.decoder.decode(NotificationSettings.self, from: minimal)
    #expect(disabled.night == nil && disabled.home == nil && disabled.mutes.isEmpty)
    let home = try API.decoder.decode(HomeLocation.self, from: Data(#"{"latitude":0,"longitude":0}"#.utf8))
    #expect(home.radiusM == 200)
    func patch(_ change: NotificationSettings.Change) throws -> [String: Any] {
        let route = try Route<NotificationSettings>("me/notifications", "PATCH", change)
        let data = try #require(route.body)
        return try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
    }
    let off = try patch(.night(nil))
    #expect(off.count == 1 && off["night"] is NSNull)
    let quiet = try patch(.quiet(true))
    #expect(quiet.count == 1 && quiet["quiet_when_home"] as? Bool == true)
    let night = try patch(.night(.standard))
    #expect(night["night"] as? [String: String] == ["from": "23:00", "to": "06:00"])
}

@Test @MainActor func lockScreenMuteRetryAndNavigation() async throws {
    #expect(EventActions.categories(supported: false).isEmpty)
    let category = try #require(EventActions.categories(supported: true).first)
    #expect(category.identifier == "EVENT")
    #expect(category.actions.map(\.identifier) == ["mute30", "mute120"])
    #expect(category.actions.allSatisfy { $0.options.isEmpty })
    #expect(EventActions.presentation(.passive) == [.list])
    #expect(EventActions.presentation(.timeSensitive).contains(.sound))
    var opened: String?
    var attempts = 0
    var failures = [UNNotificationRequest]()
    await EventActions.handle(action: "mute30", event: "e", camera: "cam-1", name: "Example",
        open: { opened = $0 }, mute: { route, _ in
            attempts += 1
            #expect(route.path == "me/mutes/cam-1" && route.method == "PUT")
            #expect(route.body == Data(#"{"minutes":30}"#.utf8))
            throw URLError(.timedOut)
        }, failed: { failures.append($0) })
    #expect(attempts == 3 && failures.count == 1 && opened == nil)
    #expect(failures.first?.content.title == "Example")
    #expect(failures.first?.content.body == L.muteFailedBody)
    await EventActions.handle(action: "mute120", event: "e", camera: "cam-1", name: nil,
        open: { opened = $0 }, mute: { route, _ in
            #expect(route.body == Data(#"{"minutes":120}"#.utf8))
        }, failed: { failures.append($0) })
    #expect(opened == nil && failures.count == 1)
    await EventActions.handle(action: UNNotificationDefaultActionIdentifier, event: "e", camera: nil,
                              name: nil, open: { opened = $0 })
    #expect(opened == "e")
}

@Test func lanProofRequiresPinnedAuthenticatedHome() async throws {
    let pin = String(repeating: "a", count: 64)
    let remote = Session(server: URL(string: "https://example.com")!, token: "fixture", needsPassword: false)
    var local = remote
    local.local = LocalAccess(addresses: ["192.0.2.10"], fingerprint: pin)
    let home = #"{"state":"home","at":"2027-01-01T00:00:00Z","seen_at":"2027-01-01T00:00:00Z"}"#
    for (status, body) in [(200, home), (201, home), (200, "{}"), (200, home.replacing("home", with: "away")),
                           (401, home), (403, home), (409, #"{"code":"stale"}"#),
                           (409, #"{"code":"other_phone"}"#), (500, home)] {
        let content = UNMutableNotificationContent()
        content.userInfo = ["quiet_if_home": true]
        content.interruptionLevel = .timeSensitive
        content.sound = .default
        let delivery = AlertDelivery(content: content) { result in
            let quiet = status == 200 && body == home
            #expect(result.interruptionLevel == (quiet ? .passive : .timeSensitive))
            #expect((result.sound == nil) == quiet)
        }
        await delivery.checkHome(session: local) { api, request in
            #expect(api.transport?.fingerprint == pin)
            #expect(request.url?.absoluteString == "https://192.0.2.10/api/v1/me/presence")
            #expect(request.httpMethod == "PUT" && !request.allowsCellularAccess)
            #expect(request.value(forHTTPHeaderField: "Authorization") == "Bearer fixture")
            let report = try API.decoder.decode(PresenceReport.self, from: #require(request.httpBody))
            #expect(report.source == .lan && report.state == .home)
            return (Data(body.utf8), HTTPURLResponse(url: request.url!, statusCode: status,
                                                      httpVersion: nil, headerFields: nil)!)
        }
        delivery.finish()
    }
    for (session, requested) in [(remote, true), (local, false), (local, nil), (local, true)] {
        let content = UNMutableNotificationContent()
        if let requested { content.userInfo = ["quiet_if_home": requested] }
        content.sound = .default
        content.interruptionLevel = .timeSensitive
        let delivery = AlertDelivery(content: content) { result in
            #expect(result.interruptionLevel == .timeSensitive && result.sound != nil)
        }
        let start = ContinuousClock.now
        await delivery.checkHome(session: session) { _, _ in
            #expect(session.local != nil && requested == true)
            try await Task.sleep(for: .seconds(4))
            throw URLError(.timedOut)
        }
        delivery.finish()
        #expect(start.duration(to: .now) < .seconds(1))
    }
}

@Test func launchGuardOnlyCancelsWithoutScene() async throws {
    let stopped = Mutex(0)
    let background = LaunchBootstrap()
    let foreground = LaunchBootstrap()
    background.guardLaunch { stopped.withLock { $0 += 1 } }
    foreground.guardLaunch { stopped.withLock { $0 += 10 } }
    foreground.sceneConnected()
    try await Task.sleep(for: .seconds(2))
    #expect(stopped.withLock { $0 } == 0)
    try await Task.sleep(for: .milliseconds(1250))
    #expect(stopped.withLock { $0 } == 1)
}

@Test @MainActor func simulatedFenceAndHomeAccuracy() {
    #expect(PhonePresence.state(.satisfied) == .home)
    #expect(PhonePresence.state(.unsatisfied) == .away)
    #expect(PhonePresence.state(.unknown) == .unknown)
    func fix(_ accuracy: Double, age: Double = 0) -> CLLocation {
        CLLocation(coordinate: .init(latitude: 0, longitude: 0), altitude: 0,
                   horizontalAccuracy: accuracy, verticalAccuracy: 1, timestamp: .now.addingTimeInterval(-age))
    }
    #expect(PhonePresence.usable(fix(50)))
    #expect(!PhonePresence.usable(fix(51)))
    #expect(!PhonePresence.usable(fix(0)))
    #expect(!PhonePresence.usable(fix(-1)))
    #expect(!PhonePresence.usable(fix(10, age: 120)))
}

@Test func expiryKeepsCameraFirstAlertLoudEvenIfProofFinished() async {
    let content = UNMutableNotificationContent()
    content.interruptionLevel = .timeSensitive
    content.sound = .default
    content.userInfo = [
        "quiet_if_home": true, "camera_id": "cam-1",
        "aps": ["alert": ["title-loc-key": "push.person.title", "loc-key": "push.person.body",
                          "loc-args": ["Example"]]],
    ]
    _ = PushInfo.prepare(content)
    var count = 0
    let delivery = AlertDelivery(content: content) { result in
        count += 1
        #expect(result.title == "Example")
        #expect(result.interruptionLevel == .timeSensitive && result.sound != nil)
    }
    let session = Session(server: URL(string: "https://192.0.2.10")!, token: "fixture", needsPassword: false,
                          fingerprint: String(repeating: "a", count: 64))
    await delivery.checkHome(session: session) { _, request in
        let body = #"{"state":"home","at":"2027-01-01T00:00:00Z","seen_at":"2027-01-01T00:00:00Z"}"#
        return (Data(body.utf8), HTTPURLResponse(url: request.url!, statusCode: 200,
                                                 httpVersion: nil, headerFields: nil)!)
    }
    delivery.finish(expired: true)
    delivery.finish()
    #expect(count == 1)
}

@Test @MainActor func fenceExitUsesRecorderBeforeDeadHomeRoute() async throws {
    let session = Session(server: URL(string: "https://example.com")!, token: "fixture", needsPassword: false)
    let dead = API(server: URL(string: "https://192.0.2.1")!, token: session.token,
                   fingerprint: String(repeating: "a", count: 64), publicServer: session.server)
    let suite = UUID().uuidString
    let defaults = try #require(UserDefaults(suiteName: suite))
    defer { defaults.removePersistentDomain(forName: suite) }
    var attempts: [URL] = []
    var received: [PresenceReport] = []
    let phone = PhonePresence(defaults: defaults, makeManager: { nil }, send: { api, report in
        attempts.append(api.server)
        if api == dead { throw URLError(.notConnectedToInternet) }
        #expect(api.token == session.token)
        if let report { received.append(report) }
    }, direct: { _, _ in dead })
    defer { phone.clear() }
    let settings = NotificationSettings(quietWhenHome: true, night: nil, mutes: [], home: nil,
                                        phoneState: .unknown, somebodyHome: nil)
    phone.configure(settings, session: session)
    await phone.sending?.value
    #expect(received.first?.source == .app)
    attempts.removeAll()
    phone.report(.away, source: .fence)
    #expect(phone.pending?.state == .away)
    await phone.sending?.value
    #expect(attempts == [session.server])
    #expect(received.last?.state == .away && received.last?.source == .fence)
    #expect(phone.pending == nil)
}

@Test @MainActor func presenceKeepsOwnershipAndFallsBackForUpdatesAndDeletion() async throws {
    let session = Session(server: URL(string: "https://example.com")!, token: "fixture", needsPassword: false)
    let local = API(server: URL(string: "https://192.0.2.1")!, token: session.token,
                    fingerprint: String(repeating: "a", count: 64), publicServer: session.server)
    let suite = UUID().uuidString
    let defaults = try #require(UserDefaults(suiteName: suite))
    defer { defaults.removePersistentDomain(forName: suite) }
    var attempts: [URL] = []
    var delivered: [PresenceReport?] = []
    let online = Mutex(false)
    let phone = PhonePresence(defaults: defaults, makeManager: { nil }, send: { api, report in
        attempts.append(api.server)
        guard online.withLock({ $0 }) && api == local else { throw URLError(.timedOut) }
        delivered.append(report)
    }, direct: { _, _ in local })
    defer { phone.clear() }
    phone.configure(NotificationSettings(quietWhenHome: true, night: nil, mutes: [], home: nil,
                                         phoneState: .unknown, somebodyHome: nil), session: session)
    await phone.sending?.value
    phone.report(.away, source: .fence)
    await phone.sending?.value
    #expect(phone.pending?.source == .app && phone.pending?.state == .away)
    attempts.removeAll()
    online.withLock { $0 = true }
    phone.retry()
    await phone.sending?.value
    #expect(attempts == [session.server, local.server])
    #expect(phone.pending == nil)
    #expect(delivered.count == 1 && delivered[0]?.source == .app && delivered[0]?.state == .away)
    attempts.removeAll()
    phone.configure(NotificationSettings(quietWhenHome: false, night: nil, mutes: [], home: nil,
                                         phoneState: .unknown, somebodyHome: nil), session: session)
    await phone.sending?.value
    #expect(attempts == [session.server, local.server])
    #expect(delivered.count == 2 && delivered[1] == nil)
}

@Test func legacyRecorderOmitsDisplay() throws {
    let settings = try API.decoder.decode(Settings.self, from: Data(#"{"name":"Cedar","timezone":"UTC"}"#.utf8))
    #expect(settings.display == nil)
}

@Test(arguments: ["off", "wake", "always"])
func recorderDisplayPatchOnlyChangesMode(_ value: String) throws {
    let raw = Data(#"{"name":"Cedar","display":{"mode":"\#(value)"}}"#.utf8)
    let settings = try API.decoder.decode(Settings.self, from: raw)
    let display = try #require(settings.display)
    #expect(display.mode.rawValue == value)
    let route = try Route<Settings>.display(display.mode)
    #expect(route.path == "settings")
    #expect(route.method == "PATCH")
    let body = try #require(route.body)
    let patch = try JSONSerialization.jsonObject(with: body) as? [String: [String: String]]
    #expect(patch == ["display": ["mode": value]])
}
