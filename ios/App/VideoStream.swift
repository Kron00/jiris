import AVFoundation
import AVKit
import AudioToolbox
import CoreGraphics
import CoreMedia
import CryptoKit
import Foundation
import ImageIO
import Observation
import QuartzCore
import SwiftUI
import Synchronization
import UIKit

// MARK: - Wire Protocol Parser (docs/stream.md)

enum StreamRecordKind: UInt8, Sendable {
    case videoConfig = 1
    case videoFrame = 2
    case audioConfig = 3
    case audioFrame = 4
    case endOfRecording = 5
    case jpeg = 6
}

struct StreamRecord: Sendable {
    let kind: UInt8
    let flags: UInt8
    let timestampUs: Int64
    let payload: Data
}

enum StreamParseError: Error, Equatable, Sendable {
    case payloadTooLarge(kind: UInt8, length: UInt32)
    case invalidLength(kind: UInt8, length: UInt32)
    case truncated
    case invalidPayload(kind: UInt8)
}

struct VideoConfig: Equatable, Sendable {
    enum Codec: String, Equatable, Sendable {
        case avc1
        case hvc1
    }
    let codec: Codec
    let parameterSets: [Data]
    let raw: Data
}

/// Streaming parser for `application/x-jiris-stream`.
/// Handles arbitrary chunk boundaries, skips unknown kinds without allocating,
/// enforces strict per-kind payload limits before allocating, and emits zero-copy
/// slices whenever a complete record fits inside the current chunk.
struct StreamParser: Sendable {
    static let headerSize = 16
    static let maxVideoConfigLength: UInt32 = 65_536
    static let maxVideoFrameLength: UInt32 = 8 * 1024 * 1024
    static let maxAudioConfigLength: UInt32 = 4_096
    static let maxAudioFrameLength: UInt32 = 65_536
    static let maxJpegLength: UInt32 = 4 * 1024 * 1024

    private enum State: Sendable {
        case header
        case skipping(remaining: UInt32)
        case reading(kind: UInt8, flags: UInt8, timestampUs: Int64, expected: Int)
    }

    private var header = [UInt8](repeating: 0, count: 16)
    private var headerFilled = 0
    private var state = State.header
    private var buffer = Data()

    mutating func reset() {
        headerFilled = 0
        state = .header
        buffer.removeAll(keepingCapacity: false)
    }

    private static func validateLength(kind: UInt8, length: UInt32) throws -> Bool {
        switch StreamRecordKind(rawValue: kind) {
        case .videoConfig:
            if length > maxVideoConfigLength { throw StreamParseError.payloadTooLarge(kind: kind, length: length) }
            if length < 6 { throw StreamParseError.invalidLength(kind: kind, length: length) }
            return true
        case .videoFrame:
            if length > maxVideoFrameLength { throw StreamParseError.payloadTooLarge(kind: kind, length: length) }
            if length < 5 { throw StreamParseError.invalidLength(kind: kind, length: length) }
            return true
        case .audioConfig:
            if length > maxAudioConfigLength { throw StreamParseError.payloadTooLarge(kind: kind, length: length) }
            if length < 6 { throw StreamParseError.invalidLength(kind: kind, length: length) }
            return true
        case .audioFrame:
            if length > maxAudioFrameLength { throw StreamParseError.payloadTooLarge(kind: kind, length: length) }
            if length == 0 { throw StreamParseError.invalidLength(kind: kind, length: length) }
            return true
        case .endOfRecording:
            if length != 0 { throw StreamParseError.invalidLength(kind: kind, length: length) }
            return true
        case .jpeg:
            if length > maxJpegLength { throw StreamParseError.payloadTooLarge(kind: kind, length: length) }
            if length == 0 { throw StreamParseError.invalidLength(kind: kind, length: length) }
            return true
        case nil:
            // Unknown kind: skip without ever allocating payload memory.
            return false
        }
    }

    private static func decodeHeader(_ bytes: UnsafeRawBufferPointer, offset: Int) -> (UInt8, UInt8, UInt32, Int64) {
        let kind = bytes[offset]
        let flags = bytes[offset + 1]
        let length =
            (UInt32(bytes[offset + 4]) << 24)
            | (UInt32(bytes[offset + 5]) << 16)
            | (UInt32(bytes[offset + 6]) << 8)
            | UInt32(bytes[offset + 7])
        var rawTs: UInt64 = 0
        for i in 0..<8 {
            rawTs = (rawTs << 8) | UInt64(bytes[offset + 8 + i])
        }
        return (kind, flags, length, Int64(bitPattern: rawTs))
    }

    mutating func feed(_ chunk: Data, onRecord: (StreamRecord) throws -> Void) throws {
        guard !chunk.isEmpty else { return }
        let total = chunk.count
        var offset = 0

        while offset < total {
            switch state {
            case .header:
                let available = total - offset
                if headerFilled == 0 && available >= Self.headerSize {
                    let (kind, flags, length, timestampUs) = chunk.withUnsafeBytes { raw in
                        Self.decodeHeader(raw, offset: offset)
                    }
                    offset += Self.headerSize
                    let known = try Self.validateLength(kind: kind, length: length)
                    if !known {
                        if length > 0 {
                            let step = min(UInt32(total - offset), length)
                            offset += Int(step)
                            if step < length { state = .skipping(remaining: length - step) }
                        }
                        continue
                    }
                    if length == 0 {
                        try onRecord(StreamRecord(kind: kind, flags: flags, timestampUs: timestampUs, payload: Data()))
                        continue
                    }
                    let needed = Int(length)
                    if total - offset >= needed {
                        let start = chunk.startIndex + offset
                        let slice = chunk[start ..< start + needed]
                        offset += needed
                        try onRecord(StreamRecord(kind: kind, flags: flags, timestampUs: timestampUs, payload: slice))
                    } else {
                        buffer.removeAll(keepingCapacity: buffer.count <= 262_144)
                        let start = chunk.startIndex + offset
                        buffer.append(chunk[start ..< chunk.endIndex])
                        offset = total
                        state = .reading(kind: kind, flags: flags, timestampUs: timestampUs, expected: needed)
                    }
                } else {
                    let take = min(Self.headerSize - headerFilled, available)
                    chunk.withUnsafeBytes { raw in
                        for i in 0..<take {
                            header[headerFilled + i] = raw[offset + i]
                        }
                    }
                    headerFilled += take
                    offset += take
                    if headerFilled == Self.headerSize {
                        headerFilled = 0
                        let (kind, flags, length, timestampUs) = header.withUnsafeBytes { raw in
                            Self.decodeHeader(raw, offset: 0)
                        }
                        let known = try Self.validateLength(kind: kind, length: length)
                        if !known {
                            if length > 0 { state = .skipping(remaining: length) }
                        } else if length == 0 {
                            try onRecord(
                                StreamRecord(kind: kind, flags: flags, timestampUs: timestampUs, payload: Data()))
                        } else {
                            buffer.removeAll(keepingCapacity: buffer.count <= 262_144)
                            state = .reading(
                                kind: kind, flags: flags, timestampUs: timestampUs, expected: Int(length))
                        }
                    }
                }

            case .skipping(let remaining):
                let step = min(UInt32(total - offset), remaining)
                offset += Int(step)
                if step == remaining {
                    state = .header
                } else {
                    state = .skipping(remaining: remaining - step)
                }

            case .reading(let kind, let flags, let timestampUs, let expected):
                let need = expected - buffer.count
                let take = min(need, total - offset)
                let start = chunk.startIndex + offset
                buffer.append(chunk[start ..< start + take])
                offset += take
                if buffer.count == expected {
                    let payload = buffer
                    buffer = Data()
                    state = .header
                    try onRecord(StreamRecord(kind: kind, flags: flags, timestampUs: timestampUs, payload: payload))
                }
            }
        }
    }

    func finish() throws {
        if headerFilled != 0 { throw StreamParseError.truncated }
        if case .header = state { return }
        throw StreamParseError.truncated
    }

    static func parseVideoConfig(_ payload: Data) throws -> VideoConfig {
        guard payload.count >= 6 else { throw StreamParseError.invalidPayload(kind: 1) }
        let base = payload.startIndex
        let tag = String(decoding: payload[base ..< base + 4], as: UTF8.self)
        guard let codec = VideoConfig.Codec(rawValue: tag) else {
            throw StreamParseError.invalidPayload(kind: 1)
        }
        var sets: [Data] = []
        var pos = base + 4
        let end = payload.endIndex
        while pos < end {
            guard pos + 2 <= end else { throw StreamParseError.invalidPayload(kind: 1) }
            let length = (Int(payload[pos]) << 8) | Int(payload[pos + 1])
            pos += 2
            guard length > 0, pos + length <= end else {
                throw StreamParseError.invalidPayload(kind: 1)
            }
            sets.append(Data(payload[pos ..< pos + length]))
            pos += length
        }
        let minimumSets = codec == .avc1 ? 2 : 3
        guard sets.count >= minimumSets else { throw StreamParseError.invalidPayload(kind: 1) }
        return VideoConfig(codec: codec, parameterSets: sets, raw: Data(payload))
    }

    static func validateVideoFrame(_ payload: Data) throws {
        guard payload.count >= 5 else { throw StreamParseError.invalidPayload(kind: 2) }
        var pos = payload.startIndex
        let end = payload.endIndex
        var nalCount = 0
        while pos < end {
            guard pos + 4 <= end else { throw StreamParseError.invalidPayload(kind: 2) }
            let nalLength =
                (Int(payload[pos]) << 24)
                | (Int(payload[pos + 1]) << 16)
                | (Int(payload[pos + 2]) << 8)
                | Int(payload[pos + 3])
            pos += 4
            guard nalLength > 0, pos + nalLength <= end else {
                throw StreamParseError.invalidPayload(kind: 2)
            }
            pos += nalLength
            nalCount += 1
        }
        guard nalCount > 0 else { throw StreamParseError.invalidPayload(kind: 2) }
    }

    static func parseAudioConfig(_ payload: Data) throws -> Data {
        guard payload.count >= 6 else { throw StreamParseError.invalidPayload(kind: 3) }
        let base = payload.startIndex
        let tag = String(decoding: payload[base ..< base + 4], as: UTF8.self)
        guard tag == "aac " else { throw StreamParseError.invalidPayload(kind: 3) }
        return Data(payload[(base + 4) ..< payload.endIndex])
    }
}

// MARK: - Burst Selection, Latency Monitor, and Retry Rules

/// Decides which pictures in an initial live burst are decoded hidden (DoNotDisplay)
/// so only the newest burst picture is shown, before switching to steady live cadence.
struct LiveBurstSelector<Frame: Sendable>: Sendable {
    enum Action: Sendable {
        case decodeHidden(Frame)
        case display(Frame, immediate: Bool)
    }

    let idleWindow: Double
    let maxHoldWindow: Double
    private(set) var finishedBurst = false
    private var pending: (frame: Frame, ptsUs: Int64, arrivedAt: Double, isKey: Bool)?
    private var burstStartWall: Double?

    init(idleWindow: Double = 0.020, maxHoldWindow: Double = 0.250) {
        self.idleWindow = idleWindow
        self.maxHoldWindow = maxHoldWindow
    }

    mutating func push(_ frame: Frame, ptsUs: Int64, isKey: Bool, at now: Double) -> [Action] {
        if finishedBurst {
            return [.display(frame, immediate: false)]
        }
        if burstStartWall == nil { burstStartWall = now }
        guard let prev = pending else {
            pending = (frame, ptsUs, now, isKey)
            return []
        }
        let mediaDelta = Double(ptsUs - prev.ptsUs) / 1_000_000.0
        let wallDelta = now - prev.arrivedAt
        let heldTotal = now - (burstStartWall ?? now)
        if (mediaDelta > 0 && wallDelta >= max(idleWindow, mediaDelta * 0.75)) || heldTotal >= maxHoldWindow {
            pending = nil
            finishedBurst = true
            return [.display(prev.frame, immediate: true), .display(frame, immediate: false)]
        }
        if isKey {
            // A fresh keyframe supersedes any undisplayed pending frame.
            pending = (frame, ptsUs, now, true)
            return []
        }
        pending = (frame, ptsUs, now, false)
        return [.decodeHidden(prev.frame)]
    }

    mutating func flushIfIdle(at now: Double) -> Action? {
        guard !finishedBurst, let prev = pending else { return nil }
        let idle = now - prev.arrivedAt
        let heldTotal = now - (burstStartWall ?? now)
        guard idle >= idleWindow || heldTotal >= maxHoldWindow else { return nil }
        pending = nil
        finishedBurst = true
        return .display(prev.frame, immediate: true)
    }

    mutating func flushNow() -> Action? {
        guard let prev = pending else { return nil }
        pending = nil
        finishedBurst = true
        return .display(prev.frame, immediate: true)
    }
}

/// Tracks live delay growth (clock-skew independent) and 3 s stale / 4 s stall windows.
struct LiveLatencyMonitor: Sendable {
    let maxDelayGrowth: Double
    let staleAfter: Double
    let stallAfter: Double
    private(set) var minOffset: Double?
    private(set) var lastFrameWall: Double?
    private(set) var startedAt: Double

    init(startedAt: Double, maxDelayGrowth: Double = 2.0, staleAfter: Double = 3.0, stallAfter: Double = 4.0) {
        self.startedAt = startedAt
        self.maxDelayGrowth = maxDelayGrowth
        self.staleAfter = staleAfter
        self.stallAfter = stallAfter
    }

    mutating func recordFrame(ptsUs: Int64, at now: Double) -> Bool {
        lastFrameWall = now
        let offset = now - Double(ptsUs) / 1_000_000.0
        if let existing = minOffset {
            if offset < existing {
                minOffset = offset
                return false
            }
            return (offset - existing) > maxDelayGrowth
        } else {
            minOffset = offset
            return false
        }
    }

    func currentDrift(ptsUs: Int64, at now: Double) -> Double {
        guard let existing = minOffset else { return 0 }
        let offset = now - Double(ptsUs) / 1_000_000.0
        return max(0, offset - existing)
    }

    func isStale(at now: Double) -> Bool {
        (now - (lastFrameWall ?? startedAt)) >= staleAfter
    }

    func isStalled(at now: Double) -> Bool {
        (now - (lastFrameWall ?? startedAt)) >= stallAfter
    }
}

struct RetryPolicy: Sendable {
    static let schedule: [Double] = [0.3, 1.0, 2.0, 5.0]
    private(set) var failures = 0

    mutating func recordSuccess() { failures = 0 }
    mutating func reset() { failures = 0 }

    mutating func nextDelay(hadFrames: Bool = false) -> Double {
        if hadFrames {
            failures = 0
            return 0
        }
        let index = min(failures, Self.schedule.count - 1)
        failures += 1
        return Self.schedule[index]
    }
}

// MARK: - CoreMedia Format & SampleBuffer Builders

enum MediaFormatBuilder {
    static func videoFormatDescription(from config: VideoConfig) -> CMVideoFormatDescription? {
        var flat: [UInt8] = []
        flat.reserveCapacity(config.raw.count)
        var ranges: [(Int, Int)] = []
        for ps in config.parameterSets {
            let start = flat.count
            flat.append(contentsOf: ps)
            ranges.append((start, ps.count))
        }
        return flat.withUnsafeBufferPointer { buf -> CMVideoFormatDescription? in
            guard let base = buf.baseAddress else { return nil }
            let pointers = ranges.map { base.advanced(by: $0.0) }
            let sizes = ranges.map { $0.1 }
            var format: CMVideoFormatDescription?
            let status: OSStatus
            switch config.codec {
            case .avc1:
                status = CMVideoFormatDescriptionCreateFromH264ParameterSets(
                    allocator: kCFAllocatorDefault,
                    parameterSetCount: pointers.count,
                    parameterSetPointers: pointers,
                    parameterSetSizes: sizes,
                    nalUnitHeaderLength: 4,
                    formatDescriptionOut: &format
                )
            case .hvc1:
                status = CMVideoFormatDescriptionCreateFromHEVCParameterSets(
                    allocator: kCFAllocatorDefault,
                    parameterSetCount: pointers.count,
                    parameterSetPointers: pointers,
                    parameterSetSizes: sizes,
                    nalUnitHeaderLength: 4,
                    extensions: nil,
                    formatDescriptionOut: &format
                )
            }
            return status == noErr ? format : nil
        }
    }

    static func audioFormatDescription(from asc: Data) -> (CMAudioFormatDescription, Double)? {
        guard asc.count >= 2 else { return nil }
        let base = asc.startIndex
        let b0 = asc[base]
        let b1 = asc[base + 1]
        let objectType = Int((b0 >> 3) & 0x1F)
        let freqIndex = Int(((b0 & 0x07) << 1) | ((b1 >> 7) & 0x01))
        let freqs = [96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350]
        let sampleRate: Double
        let channels: Int
        if freqIndex < freqs.count {
            sampleRate = Double(freqs[freqIndex])
            let ch = Int((b1 >> 3) & 0x0F)
            channels = ch == 7 ? 8 : max(1, ch)
        } else if freqIndex == 15 && asc.count >= 5 {
            let explicit =
                (Int(asc[base + 1] & 0x7F) << 17)
                | (Int(asc[base + 2]) << 9)
                | (Int(asc[base + 3]) << 1)
                | Int((asc[base + 4] >> 7) & 0x01)
            guard explicit > 0 else { return nil }
            sampleRate = Double(explicit)
            let ch = Int((asc[base + 4] >> 3) & 0x0F)
            channels = ch == 7 ? 8 : max(1, ch)
        } else {
            return nil
        }
        guard asc.count < 110 else { return nil }

        var asbd = AudioStreamBasicDescription(
            mSampleRate: sampleRate,
            mFormatID: kAudioFormatMPEG4AAC,
            mFormatFlags: UInt32(objectType),
            mBytesPerPacket: 0,
            mFramesPerPacket: 1024,
            mBytesPerFrame: 0,
            mChannelsPerFrame: UInt32(channels),
            mBitsPerChannel: 0,
            mReserved: 0
        )

        var esds = Data()
        let dsiLen = asc.count
        let dcdLen = 13 + 2 + dsiLen
        let esdLen = 3 + 2 + dcdLen + 3
        esds.append(contentsOf: [0x03, UInt8(esdLen), 0x00, 0x01, 0x00])
        esds.append(contentsOf: [
            0x04, UInt8(dcdLen), 0x40, 0x15, 0x00, 0x00, 0x00,
            0x00, 0x01, 0xF4, 0x00, 0x00, 0x00, 0xFA, 0x00,
        ])
        esds.append(contentsOf: [0x05, UInt8(dsiLen)])
        esds.append(asc)
        esds.append(contentsOf: [0x06, 0x01, 0x02])

        var format: CMAudioFormatDescription?
        let status = esds.withUnsafeBytes { raw in
            CMAudioFormatDescriptionCreate(
                allocator: kCFAllocatorDefault,
                asbd: &asbd,
                layoutSize: 0,
                layout: nil,
                magicCookieSize: raw.count,
                magicCookie: raw.baseAddress,
                extensions: nil,
                formatDescriptionOut: &format
            )
        }
        guard status == noErr, let format else { return nil }
        return (format, sampleRate)
    }

    static func videoSampleBuffer(
        payload: Data,
        format: CMVideoFormatDescription,
        pts: CMTime,
        isKey: Bool,
        doNotDisplay: Bool,
        displayImmediately: Bool
    ) -> CMSampleBuffer? {
        guard !payload.isEmpty else { return nil }
        var blockBuffer: CMBlockBuffer?
        let allocStatus = CMBlockBufferCreateWithMemoryBlock(
            allocator: kCFAllocatorDefault,
            memoryBlock: nil,
            blockLength: payload.count,
            blockAllocator: kCFAllocatorDefault,
            customBlockSource: nil,
            offsetToData: 0,
            dataLength: payload.count,
            flags: 0,
            blockBufferOut: &blockBuffer
        )
        guard allocStatus == kCMBlockBufferNoErr, let blockBuffer else { return nil }
        let copyStatus = payload.withUnsafeBytes { raw -> OSStatus in
            guard let ptr = raw.baseAddress else { return kCMBlockBufferBadLengthParameterErr }
            return CMBlockBufferReplaceDataBytes(
                with: ptr,
                blockBuffer: blockBuffer,
                offsetIntoDestination: 0,
                dataLength: payload.count
            )
        }
        guard copyStatus == kCMBlockBufferNoErr else { return nil }

        var timing = CMSampleTimingInfo(duration: .invalid, presentationTimeStamp: pts, decodeTimeStamp: .invalid)
        var size = payload.count
        var sample: CMSampleBuffer?
        let sbStatus = CMSampleBufferCreateReady(
            allocator: kCFAllocatorDefault,
            dataBuffer: blockBuffer,
            formatDescription: format,
            sampleCount: 1,
            sampleTimingEntryCount: 1,
            sampleTimingArray: &timing,
            sampleSizeEntryCount: 1,
            sampleSizeArray: &size,
            sampleBufferOut: &sample
        )
        guard sbStatus == noErr, let sample else { return nil }

        if let attachments = CMSampleBufferGetSampleAttachmentsArray(sample, createIfNecessary: true) {
            let dict = unsafeBitCast(CFArrayGetValueAtIndex(attachments, 0), to: CFMutableDictionary.self)
            if !isKey {
                CFDictionarySetValue(
                    dict,
                    Unmanaged.passUnretained(kCMSampleAttachmentKey_NotSync).toOpaque(),
                    Unmanaged.passUnretained(kCFBooleanTrue).toOpaque()
                )
            }
            if doNotDisplay {
                CFDictionarySetValue(
                    dict,
                    Unmanaged.passUnretained(kCMSampleAttachmentKey_DoNotDisplay).toOpaque(),
                    Unmanaged.passUnretained(kCFBooleanTrue).toOpaque()
                )
            }
            if displayImmediately {
                CFDictionarySetValue(
                    dict,
                    Unmanaged.passUnretained(kCMSampleAttachmentKey_DisplayImmediately).toOpaque(),
                    Unmanaged.passUnretained(kCFBooleanTrue).toOpaque()
                )
            }
        }
        return sample
    }

    static func audioSampleBuffer(
        payload: Data,
        format: CMAudioFormatDescription,
        pts: CMTime,
        sampleRate: Double
    ) -> CMSampleBuffer? {
        guard !payload.isEmpty, sampleRate > 0 else { return nil }
        var blockBuffer: CMBlockBuffer?
        let allocStatus = CMBlockBufferCreateWithMemoryBlock(
            allocator: kCFAllocatorDefault,
            memoryBlock: nil,
            blockLength: payload.count,
            blockAllocator: kCFAllocatorDefault,
            customBlockSource: nil,
            offsetToData: 0,
            dataLength: payload.count,
            flags: 0,
            blockBufferOut: &blockBuffer
        )
        guard allocStatus == kCMBlockBufferNoErr, let blockBuffer else { return nil }
        let copyStatus = payload.withUnsafeBytes { raw -> OSStatus in
            guard let ptr = raw.baseAddress else { return kCMBlockBufferBadLengthParameterErr }
            return CMBlockBufferReplaceDataBytes(
                with: ptr,
                blockBuffer: blockBuffer,
                offsetIntoDestination: 0,
                dataLength: payload.count
            )
        }
        guard copyStatus == kCMBlockBufferNoErr else { return nil }

        let duration = CMTime(value: 1024, timescale: CMTimeScale(sampleRate.rounded()))
        var timing = CMSampleTimingInfo(duration: duration, presentationTimeStamp: pts, decodeTimeStamp: .invalid)
        var size = payload.count
        var sample: CMSampleBuffer?
        let sbStatus = CMSampleBufferCreateReady(
            allocator: kCFAllocatorDefault,
            dataBuffer: blockBuffer,
            formatDescription: format,
            sampleCount: 1,
            sampleTimingEntryCount: 1,
            sampleTimingArray: &timing,
            sampleSizeEntryCount: 1,
            sampleSizeArray: &size,
            sampleBufferOut: &sample
        )
        return sbStatus == noErr ? sample : nil
    }
}

// MARK: - Picture in Picture Proxy

private final class PiPProxy: NSObject, AVPictureInPictureControllerDelegate,
    AVPictureInPictureSampleBufferPlaybackDelegate, @unchecked Sendable
{
    private let playingState = Mutex<Bool>(true)
    private let onActiveChange: @MainActor (Bool) -> Void

    init(onActiveChange: @escaping @MainActor (Bool) -> Void) {
        self.onActiveChange = onActiveChange
    }

    func setIsPlaying(_ playing: Bool) {
        playingState.withLock { $0 = playing }
    }

    func pictureInPictureController(
        _ pictureInPictureController: AVPictureInPictureController,
        setPlaying playing: Bool
    ) {}

    func pictureInPictureControllerTimeRangeForPlayback(
        _ pictureInPictureController: AVPictureInPictureController
    ) -> CMTimeRange {
        CMTimeRange(start: .negativeInfinity, duration: .positiveInfinity)
    }

    func pictureInPictureControllerIsPlaybackPaused(
        _ pictureInPictureController: AVPictureInPictureController
    ) -> Bool {
        !playingState.withLock { $0 }
    }

    func pictureInPictureController(
        _ pictureInPictureController: AVPictureInPictureController,
        didTransitionToRenderSize newRenderSize: CMVideoDimensions
    ) {}

    func pictureInPictureController(
        _ pictureInPictureController: AVPictureInPictureController,
        skipByInterval skipInterval: CMTime,
        completion completionHandler: @escaping () -> Void
    ) {
        completionHandler()
    }

    func pictureInPictureControllerDidStartPictureInPicture(
        _ pictureInPictureController: AVPictureInPictureController
    ) {
        let cb = onActiveChange
        Task { @MainActor in cb(true) }
    }

    func pictureInPictureControllerDidStopPictureInPicture(
        _ pictureInPictureController: AVPictureInPictureController
    ) {
        let cb = onActiveChange
        Task { @MainActor in cb(false) }
    }

    func pictureInPictureController(
        _ pictureInPictureController: AVPictureInPictureController,
        failedToStartPictureInPictureWithError error: any Error
    ) {
        let cb = onActiveChange
        Task { @MainActor in cb(false) }
    }

    func pictureInPictureController(
        _ pictureInPictureController: AVPictureInPictureController,
        restoreUserInterfaceForPictureInPictureStopWithCompletionHandler completionHandler: @escaping (Bool) -> Void
    ) {
        completionHandler(true)
    }
}

// MARK: - Video-First Stream Priority Coordinator

/// Coordinates network priority between interactive VideoStream requests and
/// background film-strip / preview loads across all Strips and ScrubPreviews instances.
@MainActor final class StreamPriority {
    static let shared = StreamPriority()

    private struct Listener {
        let onChange: @MainActor (Bool) -> Void
    }

    private var urgentVideos: [UUID: Task<Void, Never>] = [:]
    private var listeners: [UUID: Listener] = [:]
    private(set) var globalStripInFlight = 0
    private var settleTask: Task<Void, Never>?
    private var settling = false

    /// True while any VideoStream is connecting, awaiting its first frame, or pre-rolling a recording.
    var videoUrgent: Bool { !urgentVideos.isEmpty || settling }

    /// Maximum concurrent background strip fetches across all Strips and ScrubPreviews instances.
    var maxGlobalStripRequests: Int {
        LinkQuality.shared.isConstrained ? 1 : 3
    }

    func registerListener(id: UUID, _ onChange: @escaping @MainActor (Bool) -> Void) {
        listeners[id] = Listener(onChange: onChange)
    }

    func removeListener(_ id: UUID) {
        listeners.removeValue(forKey: id)
    }

    func beginUrgentVideo(_ id: UUID, timeout: Duration = .seconds(2.5)) {
        let wasUrgent = videoUrgent
        settleTask?.cancel()
        settleTask = nil
        settling = false
        urgentVideos[id]?.cancel()
        urgentVideos[id] = Task { @MainActor [weak self] in
            try? await Task.sleep(for: timeout)
            guard !Task.isCancelled, let self else { return }
            self.endUrgentVideo(id, settle: false)
        }
        if !wasUrgent { notify(true) }
    }

    func endUrgentVideo(_ id: UUID, settle: Bool = true) {
        guard let timer = urgentVideos.removeValue(forKey: id) else { return }
        timer.cancel()
        guard urgentVideos.isEmpty else { return }
        if settle && LinkQuality.shared.isConstrained {
            // Brief runway after video reaches its first frame / target time so playback
            // buffers smoothly before background strips share the constrained downlink.
            settling = true
            settleTask?.cancel()
            settleTask = Task { @MainActor [weak self] in
                try? await Task.sleep(for: .milliseconds(250))
                guard !Task.isCancelled, let self else { return }
                self.settling = false
                if !self.videoUrgent { self.notify(false) }
            }
        } else {
            settling = false
            settleTask?.cancel()
            settleTask = nil
            notify(false)
        }
    }

    func canStartStrip() -> Bool {
        !videoUrgent && globalStripInFlight < maxGlobalStripRequests
    }

    func acquireStripSlot() -> Bool {
        guard canStartStrip() else { return false }
        globalStripInFlight += 1
        return true
    }

    func releaseStripSlot() {
        globalStripInFlight = max(0, globalStripInFlight - 1)
        if !videoUrgent { notify(false) }
    }

    func resetForTesting() {
        for task in urgentVideos.values { task.cancel() }
        urgentVideos.removeAll()
        settleTask?.cancel()
        settleTask = nil
        settling = false
        globalStripInFlight = 0
    }

    private func notify(_ urgent: Bool) {
        for listener in listeners.values {
            listener.onChange(urgent)
        }
    }
}

// MARK: - Background Decoding & Rendering Pipeline

private struct ParsedVideoFrame: Sendable {
    let payload: Data
    let ptsUs: Int64
    let isKey: Bool
    let isJump: Bool
}

fileprivate final class StreamWorker: @unchecked Sendable {
    enum Mode: Sendable {
        case live(api: API, camera: String, main: Bool, audio: Bool, adaptive: Bool)
        case recording(api: API, camera: String, from: Date, speed: Double, audio: Bool)
        case still(api: API, camera: String, at: Date)
    }

    struct Callbacks: Sendable {
        let onState: @Sendable (UInt64, VideoStream.State, Bool, Bool, Bool) -> Void
        let onTime: @Sendable (UInt64, Date) -> Void
        let onReady: @Sendable (UInt64) -> Void
    }

    private final class Attempt: @unchecked Sendable {
        let id = UUID()
        let api: API
        let audioRequested: Bool
        let requestedMain: Bool
        let isMainUpgrade: Bool
        let sentAt: Double
        var responseAt: Double?
        var burstBytes = 0
        var recordedBurstThroughput = false
        var task: URLSessionDataTask?
        var statusCode: Int?
        var errorBody = Data()
        var parser = StreamParser()
        var videoConfig: VideoConfig?
        var videoFormat: CMVideoFormatDescription?
        var audioConfigRaw: Data?
        var audioFormat: CMAudioFormatDescription?
        var audioSampleRate: Double = 0
        var sawKeyframe = false
        var hadFrames = false
        var burst = LiveBurstSelector<ParsedVideoFrame>()
        var burstTimer: DispatchSourceTimer?
        // When overlapping (seamless route/audio/quality switch), stage frames until ready to swap.
        var staged = false
        var stagedFrames: [ParsedVideoFrame] = []
        // For speculative sub->main upgrades, verify real-time stability before promoting.
        var upgradeProbeStartWall: Double?
        var upgradeProbeStartPtsUs: Int64?
        var upgradeProbeFrames = 0

        init(
            api: API, audioRequested: Bool, staged: Bool,
            requestedMain: Bool = false, isMainUpgrade: Bool = false,
            sentAt: Double = CFAbsoluteTimeGetCurrent()
        ) {
            self.api = api
            self.audioRequested = audioRequested
            self.staged = staged
            self.requestedMain = requestedMain
            self.isMainUpgrade = isMainUpgrade
            self.sentAt = sentAt
        }

        func cancel() {
            burstTimer?.cancel()
            burstTimer = nil
            task?.cancel()
            task = nil
        }
    }

    private let queue = DispatchQueue(label: "JIris.stream.worker", qos: .userInitiated)
    private var videoRenderer: AVSampleBufferVideoRenderer?
    private var pendingGOP: [ParsedVideoFrame] = []
    private var _synchronizer: AVSampleBufferRenderSynchronizer?
    private var audioRenderer: AVSampleBufferAudioRenderer?
    private var audioAttached = false
    private let callbacks: Callbacks

    private var generation = UUID()
    private var requestToken: UInt64 = 0
    private var mode: Mode?
    private var active: Attempt?
    private var standby: Attempt?
    private var retry = RetryPolicy()
    private var retryTimer: DispatchSourceTimer?
    private var healthTimer: DispatchSourceTimer?
    private var mainFallbackTimer: DispatchSourceTimer?
    private var mainProbeTimer: DispatchSourceTimer?
    private var upgradeDeadlineTimer: DispatchSourceTimer?
    private var mainHealthyTimer: DispatchSourceTimer?
    private var timeObserver: Any?
    private var latency: LiveLatencyMonitor?
    private var lastLiveFrameWall: Double?
    private var servingSub = false
    private var readyNotified = false

    // Timeline state (relative to baseUs to avoid 64-bit CMTime overflow).
    private var baseUs: Int64?
    private var gapSkippedUs: Int64 = 0
    private var lastWallUs: Int64?
    private var lastStepUs: Int64 = 66_667
    private var segments: [(displayUs: Int64, wallUs: Int64)] = []
    private var recordingTargetUs: Int64 = 0
    private var recordingSpeed: Double = 1
    private var reachedFrom = false
    private var endedFromServer = false
    private var lastEnqueuedDisplayUs: Int64 = 0

    private var currentState: VideoStream.State = .idle
    private var hasPicture = false
    private var stalled = false
    private var capacityLimited = false
    private var muted = true
    private var loggedFirstFrame = false
    private var loggedRecordingPlaying = false
    private var flushObserver: NSObjectProtocol?

    init(videoRenderer: AVSampleBufferVideoRenderer?, callbacks: Callbacks) {
        self.videoRenderer = videoRenderer
        self.callbacks = callbacks
    }

    /// Attaches a MainActor-created video renderer to a launch-prewarmed HTTP stream
    /// and immediately decodes the already-buffered GOP without waiting on the network.
    func attachRenderer(_ renderer: AVSampleBufferVideoRenderer) {
        nonisolated(unsafe) let target = renderer
        queue.async { [weak self] in
            guard let self else { return }
            self.videoRenderer = target
            guard let attempt = self.active, let fmt = attempt.videoFormat, !self.pendingGOP.isEmpty else {
                self.pendingGOP.removeAll(keepingCapacity: false)
                return
            }
            let frames = self.pendingGOP
            self.pendingGOP.removeAll(keepingCapacity: false)
            target.flush()
            self.baseUs = frames[0].ptsUs
            let lastIndex = frames.count - 1
            for (idx, frame) in frames.enumerated() {
                let isNewest = idx == lastIndex
                let relUs = max(0, frame.ptsUs - (self.baseUs ?? frame.ptsUs))
                let pts = CMTime(value: relUs, timescale: 1_000_000)
                if isNewest {
                    self.synchronizer.setRate(1.0, time: CMTime(value: max(0, relUs - 40_000), timescale: 1_000_000))
                }
                if let sb = MediaFormatBuilder.videoSampleBuffer(
                    payload: frame.payload, format: fmt, pts: pts, isKey: frame.isKey,
                    doNotDisplay: !isNewest, displayImmediately: isNewest
                ) {
                    target.enqueue(sb)
                }
            }
            let newest = frames[lastIndex]
            let now = CACurrentMediaTime()
            attempt.hadFrames = true
            _ = attempt.burst.flushNow()
            self.retry.recordSuccess()
            self.lastLiveFrameWall = now
            self.latency = LiveLatencyMonitor(startedAt: now)
            _ = self.latency?.recordFrame(ptsUs: newest.ptsUs, at: now)
            #if JIRIS_METRICS && targetEnvironment(simulator)
                if !self.loggedFirstFrame {
                    self.loggedFirstFrame = true
                    Diagnostics.mark(attempt.requestedMain ? "main stream" : "tile stream")
                }
            #endif
            self.publishState(.playing, hasPicture: true, stalled: false, capacityLimited: false)
            self.callbacks.onTime(self.requestToken, Date(timeIntervalSince1970: Double(newest.ptsUs) / 1_000_000.0))
            self.notifyReady()
        }
    }

    private var synchronizer: AVSampleBufferRenderSynchronizer {
        if let existing = _synchronizer { return existing }
        let sync = AVSampleBufferRenderSynchronizer()
        if let videoRenderer {
            sync.addRenderer(videoRenderer)
            flushObserver = NotificationCenter.default.addObserver(
                forName: AVSampleBufferVideoRenderer.requiresFlushToResumeDecodingDidChangeNotification,
                object: videoRenderer,
                queue: nil
            ) { [weak self] _ in
                self?.handleFlushNotification()
            }
        }
        _synchronizer = sync
        return sync
    }

    deinit {
        if let flushObserver { NotificationCenter.default.removeObserver(flushObserver) }
        if let timeObserver { _synchronizer?.removeTimeObserver(timeObserver) }
        active?.cancel()
        standby?.cancel()
        retryTimer?.cancel()
        healthTimer?.cancel()
        mainFallbackTimer?.cancel()
        mainProbeTimer?.cancel()
        upgradeDeadlineTimer?.cancel()
        mainHealthyTimer?.cancel()
    }

    private func handleFlushNotification() {
        queue.async { [weak self] in
            guard let self, let renderer = self.videoRenderer else { return }
            if renderer.requiresFlushToResumeDecoding {
                renderer.flush()
                if let active = self.active { active.sawKeyframe = false }
                if case .live = self.mode {
                    self.scheduleReconnect(hadFrames: true)
                }
            }
        }
    }

    func start(_ nextMode: Mode, muted: Bool, token: UInt64 = 0) {
        queue.async { [weak self] in
            guard let self else { return }
            self.muted = muted
            let keepPicture = self.hasPicture
            self.cancelConnections(removeImage: false)
            self.generation = UUID()
            self.requestToken = token
            self.mode = nextMode
            self.retry.reset()
            self.capacityLimited = false
            self.stalled = false
            self.servingSub = false
            self.readyNotified = false
            self.lastLiveFrameWall = CACurrentMediaTime()
            self.loggedFirstFrame = false
            self.loggedRecordingPlaying = false
            self.endedFromServer = false
            self.reachedFrom = false
            self.resetTimeline()

            self.publishState(.connecting, hasPicture: keepPicture, stalled: false, capacityLimited: false)
            if case .live(_, _, let main, _, let adaptive) = nextMode, main && adaptive {
                if LinkQuality.shared.isConstrained {
                    self.servingSub = true
                    self.openConnection(for: nextMode, staged: false, forceSub: true)
                } else {
                    self.openConnection(for: nextMode, staged: false, forceSub: false)
                    self.scheduleMainFallback(gen: self.generation)
                }
            } else {
                self.openConnection(for: nextMode, staged: false, forceSub: false)
            }
        }
    }

    func switchAPI(_ newAPI: API) {
        queue.async { [weak self] in
            guard let self, case .live(let oldAPI, let camera, let main, let audio, let adaptive) = self.mode else {
                return
            }
            guard oldAPI != newAPI else { return }
            let nextMode = Mode.live(api: newAPI, camera: camera, main: main, audio: audio, adaptive: adaptive)
            self.mode = nextMode
            // Switching to a verified local home connection resets constrained fallback.
            let useSub = newAPI.transport != nil ? false : self.servingSub
            if newAPI.transport != nil { self.servingSub = false }
            if self.active != nil && !self.stalled {
                self.standby?.cancel()
                self.upgradeDeadlineTimer?.cancel()
                self.upgradeDeadlineTimer = nil
                self.openConnection(for: nextMode, staged: true, forceSub: useSub)
            } else {
                self.cancelConnections(removeImage: false)
                self.retry.reset()
                self.resetTimeline()
                self.openConnection(for: nextMode, staged: false, forceSub: useSub)
            }
        }
    }

    func setMuted(_ nextMuted: Bool) {
        queue.async { [weak self] in
            guard let self else { return }
            self.muted = nextMuted
            self.audioRenderer?.isMuted = nextMuted
            if nextMuted {
                if self.audioAttached {
                    self.audioRenderer?.flush()
                }
                return
            }
            // Turning sound ON: seamlessly start an audio=true connection if not already receiving audio.
            guard let currentMode = self.mode else { return }
            switch currentMode {
            case .live(let api, let camera, let main, let audio, let adaptive):
                guard main, !audio else {
                    self.attachAudioIfNeeded()
                    return
                }
                let upgraded = Mode.live(api: api, camera: camera, main: main, audio: true, adaptive: adaptive)
                self.mode = upgraded
                if self.active != nil && self.hasPicture {
                    self.standby?.cancel()
                    self.openConnection(for: upgraded, staged: true, forceSub: self.servingSub)
                } else {
                    self.cancelConnections(removeImage: false)
                    self.openConnection(for: upgraded, staged: false, forceSub: self.servingSub)
                }
            case .recording(let api, let camera, let from, let speed, let audio):
                guard abs(speed - 1.0) < 0.01, !audio else {
                    self.attachAudioIfNeeded()
                    return
                }
                let resumeAt = self.currentPlaybackDate() ?? from
                let upgraded = Mode.recording(api: api, camera: camera, from: resumeAt, speed: speed, audio: true)
                self.mode = upgraded
                self.cancelConnections(removeImage: false)
                self.resetTimeline()
                self.openConnection(for: upgraded, staged: false)
            case .still:
                break
            }
        }
    }

    func reconnectNow() {
        queue.async { [weak self] in
            guard let self, case .live(_, _, let main, _, let adaptive) = self.mode else { return }
            self.retry.reset()
            self.retryTimer?.cancel()
            self.retryTimer = nil
            if self.active == nil || self.stalled || self.currentState != .playing {
                self.cancelConnections(removeImage: false)
                self.resetTimeline()
                self.servingSub = main && adaptive && LinkQuality.shared.isConstrained
                if let mode = self.mode {
                    self.openConnection(for: mode, staged: false, forceSub: self.servingSub)
                }
            }
        }
    }

    func pause(token: UInt64 = 0) {
        queue.async { [weak self] in
            guard let self else { return }
            self.generation = UUID()
            self.requestToken = token
            self.mode = nil
            self.cancelConnections(removeImage: false)
            self._synchronizer?.rate = 0
            self.publishState(.idle, hasPicture: self.hasPicture, stalled: false, capacityLimited: false)
        }
    }

    func stop(token: UInt64 = 0) {
        queue.async { [weak self] in
            guard let self else { return }
            self.generation = UUID()
            self.requestToken = token
            self.mode = nil
            self.cancelConnections(removeImage: true)
            self._synchronizer?.rate = 0
            self.resetTimeline()
            self.publishState(.idle, hasPicture: false, stalled: false, capacityLimited: false)
        }
    }

    // AVFoundation can wait for a media-service reply when the synchronizer
    // is released. Hold the worker through this final queue turn so eviction
    // of a wall tile or a camera switch never performs that teardown on the
    // main thread or blocks the next stream's queue.
    private static let retireQueue = DispatchQueue(label: "JIris.stream.retire", qos: .utility)

    func retire(removingImage: Bool = false) {
        queue.async { [self] in
            generation = UUID()
            mode = nil
            cancelConnections(removeImage: removingImage)
            if let flushObserver { NotificationCenter.default.removeObserver(flushObserver) }
            flushObserver = nil
            let sync = _synchronizer
            let audio = audioRenderer
            _synchronizer = nil
            audioRenderer = nil
            videoRenderer = nil
            if sync != nil || audio != nil {
                nonisolated(unsafe) let retiredAudio = audio
                Self.retireQueue.async {
                    withExtendedLifetime((sync, retiredAudio)) {}
                }
            }
        }
    }

    private func cancelAdaptiveTimers() {
        mainFallbackTimer?.cancel()
        mainFallbackTimer = nil
        mainProbeTimer?.cancel()
        mainProbeTimer = nil
        upgradeDeadlineTimer?.cancel()
        upgradeDeadlineTimer = nil
        mainHealthyTimer?.cancel()
        mainHealthyTimer = nil
    }

    private func cancelConnections(removeImage: Bool) {
        retryTimer?.cancel()
        retryTimer = nil
        healthTimer?.cancel()
        healthTimer = nil
        cancelAdaptiveTimers()
        if let timeObserver {
            _synchronizer?.removeTimeObserver(timeObserver)
            self.timeObserver = nil
        }
        active?.cancel()
        active = nil
        standby?.cancel()
        standby = nil
        pendingGOP.removeAll(keepingCapacity: false)
        detachAudio()
        if removeImage {
            videoRenderer?.flush(removingDisplayedImage: true, completionHandler: nil)
            hasPicture = false
        } else {
            _synchronizer?.rate = 0
        }
    }

    private func resetTimeline() {
        baseUs = nil
        gapSkippedUs = 0
        lastWallUs = nil
        lastStepUs = 66_667
        segments.removeAll(keepingCapacity: true)
        reachedFrom = false
        endedFromServer = false
        lastEnqueuedDisplayUs = 0
    }

    private func attachAudioIfNeeded() {
        guard !muted, !audioAttached else { return }
        let renderer = audioRenderer ?? {
            let created = AVSampleBufferAudioRenderer()
            audioRenderer = created
            return created
        }()
        renderer.isMuted = false
        synchronizer.addRenderer(renderer)
        audioAttached = true
    }

    private func detachAudio() {
        guard audioAttached, let audioRenderer else { return }
        audioRenderer.flush()
        _synchronizer?.removeRenderer(audioRenderer, at: .invalid)
        audioAttached = false
    }

    private func publishState(
        _ next: VideoStream.State, hasPicture: Bool, stalled: Bool, capacityLimited: Bool
    ) {
        self.currentState = next
        self.hasPicture = hasPicture
        self.stalled = stalled
        self.capacityLimited = capacityLimited
        callbacks.onState(requestToken, next, hasPicture, stalled, capacityLimited)
    }

    private func notifyReady() {
        guard !readyNotified else { return }
        readyNotified = true
        callbacks.onReady(requestToken)
    }

    private func scheduleMainFallback(gen: UUID) {
        mainFallbackTimer?.cancel()
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + .milliseconds(650))
        timer.setEventHandler { [weak self] in
            guard let self, self.generation == gen else { return }
            self.mainFallbackTimer = nil
            guard case .live(_, _, true, _, true) = self.mode, !self.servingSub else { return }
            guard self.active?.hadFrames != true else { return }
            LinkQuality.shared.recordMainDifficulty()
            self.servingSub = true
            self.active?.cancel()
            self.active = nil
            if let mode = self.mode {
                self.openConnection(for: mode, staged: false, forceSub: true)
            }
        }
        mainFallbackTimer = timer
        timer.resume()
    }

    private func scheduleMainProbeIfEligible(gen: UUID) {
        guard mainProbeTimer == nil, standby == nil else { return }
        guard case .live(_, _, true, _, true) = mode, servingSub else { return }
        guard LinkQuality.shared.canProbeMain() else { return }
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + .milliseconds(800))
        timer.setEventHandler { [weak self] in
            guard let self, self.generation == gen else { return }
            self.mainProbeTimer = nil
            guard case .live(_, _, true, _, true) = self.mode, self.servingSub, self.standby == nil else { return }
            guard LinkQuality.shared.canProbeMain() else { return }
            self.openConnection(for: self.mode!, staged: true, forceSub: false, isMainUpgrade: true)
            self.scheduleUpgradeDeadline(gen: gen)
        }
        mainProbeTimer = timer
        timer.resume()
    }

    private func scheduleUpgradeDeadline(gen: UUID) {
        upgradeDeadlineTimer?.cancel()
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + .seconds(2))
        timer.setEventHandler { [weak self] in
            guard let self, self.generation == gen else { return }
            self.upgradeDeadlineTimer = nil
            guard let staged = self.standby, staged.isMainUpgrade else { return }
            staged.cancel()
            self.standby = nil
            LinkQuality.shared.recordMainDifficulty()
        }
        upgradeDeadlineTimer = timer
        timer.resume()
    }

    private func scheduleMainHealthy(gen: UUID) {
        mainHealthyTimer?.cancel()
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + .seconds(6))
        timer.setEventHandler { [weak self] in
            guard let self, self.generation == gen else { return }
            self.mainHealthyTimer = nil
            guard case .live(_, _, true, _, true) = self.mode, !self.servingSub, !self.stalled else { return }
            LinkQuality.shared.recordMainHealthy()
        }
        mainHealthyTimer = timer
        timer.resume()
    }

    private func stepDownToSub() {
        guard case .live(_, _, true, _, true) = mode, !servingSub else { return }
        LinkQuality.shared.recordMainDifficulty()
        mainHealthyTimer?.cancel()
        mainHealthyTimer = nil
        mainProbeTimer?.cancel()
        mainProbeTimer = nil
        upgradeDeadlineTimer?.cancel()
        upgradeDeadlineTimer = nil
        servingSub = true
        if active != nil && hasPicture {
            standby?.cancel()
            openConnection(for: mode!, staged: true, forceSub: true)
        } else {
            active?.cancel()
            active = nil
            standby?.cancel()
            standby = nil
            resetTimeline()
            openConnection(for: mode!, staged: false, forceSub: true)
        }
    }

    private func openConnection(
        for mode: Mode, staged: Bool, forceSub: Bool = false, isMainUpgrade: Bool = false
    ) {
        let gen = generation
        let api: API
        let request: URLRequest
        let audioRequested: Bool
        let requestedMain: Bool

        do {
            switch mode {
            case .live(let a, let camera, let main, let audio, _):
                api = a
                audioRequested = audio
                requestedMain = main && !forceSub
                var query = [URLQueryItem(name: "stream", value: requestedMain ? "main" : "sub")]
                if audio { query.append(.init(name: "audio", value: "true")) }
                request = try a.request(a.url("cameras/\(camera)/live/stream", query))
                #if JIRIS_METRICS && targetEnvironment(simulator)
                    if requestedMain && !staged { Diagnostics.mark("main requested") }
                #endif
            case .recording(let a, let camera, let from, let speed, let audio):
                api = a
                audioRequested = audio
                requestedMain = true
                recordingTargetUs = Int64((from.timeIntervalSince1970 * 1_000_000.0).rounded())
                recordingSpeed = max(1, min(16, speed))
                let isoFrom = Date.ISO8601FormatStyle(includingFractionalSeconds: true).format(from)
                var query = [URLQueryItem(name: "from", value: isoFrom)]
                if abs(recordingSpeed - 1.0) > 0.001 {
                    query.append(.init(name: "speed", value: String(format: "%.2g", recordingSpeed)))
                }
                if audio { query.append(.init(name: "audio", value: "true")) }
                request = try a.request(a.url("cameras/\(camera)/recording/stream", query))
                #if JIRIS_METRICS && targetEnvironment(simulator)
                    Diagnostics.mark("recording requested")
                #endif
            case .still(let a, let camera, let at):
                api = a
                audioRequested = false
                requestedMain = true
                let isoAt = Date.ISO8601FormatStyle(includingFractionalSeconds: true).format(at)
                let query = [
                    URLQueryItem(name: "from", value: isoAt),
                    URLQueryItem(name: "still", value: "true"),
                ]
                request = try a.request(a.url("cameras/\(camera)/recording/stream", query))
            }
        } catch {
            if !staged { handleFailure(statusCode: nil, errorCode: nil, hadFrames: false) }
            return
        }

        let attempt = Attempt(
            api: api, audioRequested: audioRequested, staged: staged,
            requestedMain: requestedMain, isMainUpgrade: isMainUpgrade)
        if staged {
            standby = attempt
        } else {
            active = attempt
            if case .live = mode {
                latency = LiveLatencyMonitor(startedAt: CACurrentMediaTime())
                startLiveHealthTimer(gen: gen)
            } else if case .recording = mode {
                startRecordingTimeObserver(gen: gen)
            }
        }

        let taskPriority = isMainUpgrade ? URLSessionTask.defaultPriority : URLSessionTask.highPriority
        let task = api.streamTask(
            request,
            priority: taskPriority,
            onResponse: { [weak self, weak attempt] response in
                guard let self, let attempt else { return .cancel }
                let code = (response as? HTTPURLResponse)?.statusCode ?? 0
                let now = CFAbsoluteTimeGetCurrent()
                if code == 200 {
                    LinkQuality.shared.recordResponse(ttfb: now - attempt.sentAt, now: now)
                }
                self.queue.async { [weak self, weak attempt] in
                    guard let self, let attempt, self.generation == gen else { return }
                    attempt.statusCode = code
                    attempt.responseAt = now
                }
                return .allow
            },
            onData: { [weak self, weak attempt] data in
                guard let self, let attempt else { return }
                self.queue.async { [weak self, weak attempt] in
                    guard let self, let attempt, self.generation == gen else { return }
                    guard attempt === self.active || attempt === self.standby else { return }
                    self.handleData(data, for: attempt)
                }
            },
            onComplete: { [weak self, weak attempt] error in
                guard let self, let attempt else { return }
                self.queue.async { [weak self, weak attempt] in
                    guard let self, let attempt, self.generation == gen else { return }
                    guard attempt === self.active || attempt === self.standby else { return }
                    self.handleComplete(error, for: attempt)
                }
            }
        )
        attempt.task = task
        task.resume()
    }

    private func startLiveHealthTimer(gen: UUID) {
        healthTimer?.cancel()
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + .milliseconds(500), repeating: .milliseconds(500))
        timer.setEventHandler { [weak self] in
            guard let self, self.generation == gen, case .live(_, _, let main, _, let adaptive) = self.mode else {
                return
            }
            let now = CACurrentMediaTime()
            guard let monitor = self.latency else { return }
            let sinceLastLive = now - (self.lastLiveFrameWall ?? monitor.startedAt)
            if main && adaptive && !self.servingSub && self.standby == nil && sinceLastLive >= 2.5 {
                self.stepDownToSub()
                return
            }
            let nextStale = sinceLastLive >= monitor.staleAfter
            if nextStale != self.stalled {
                self.publishState(
                    nextStale ? .connecting : self.currentState,
                    hasPicture: self.hasPicture,
                    stalled: nextStale,
                    capacityLimited: self.capacityLimited
                )
            }
            if monitor.isStalled(at: now) {
                let hadFrames = self.active?.hadFrames ?? false
                self.scheduleReconnect(hadFrames: hadFrames)
            }
        }
        healthTimer = timer
        timer.resume()
    }

    private func startRecordingTimeObserver(gen: UUID) {
        if let timeObserver {
            synchronizer.removeTimeObserver(timeObserver)
            self.timeObserver = nil
        }
        timeObserver = synchronizer.addPeriodicTimeObserver(
            forInterval: CMTime(value: 1, timescale: 15),
            queue: queue
        ) { [weak self] current in
            guard let self, self.generation == gen, case .recording = self.mode else { return }
            guard current.isNumeric else { return }
            let displayUs = Int64((current.seconds * 1_000_000.0).rounded())
            if let date = self.wallDate(forDisplayUs: displayUs) {
                self.callbacks.onTime(self.requestToken, date)
            }
            if self.endedFromServer && displayUs >= self.lastEnqueuedDisplayUs {
                self.synchronizer.rate = 0
                if let observer = self.timeObserver {
                    self.synchronizer.removeTimeObserver(observer)
                    self.timeObserver = nil
                }
                self.publishState(.ended, hasPicture: self.hasPicture, stalled: false, capacityLimited: false)
                self.notifyReady()
            }
        }
    }

    private func wallDate(forDisplayUs displayUs: Int64) -> Date? {
        guard !segments.isEmpty else { return nil }
        var chosen = segments[0]
        for seg in segments {
            if seg.displayUs <= displayUs {
                chosen = seg
            } else {
                break
            }
        }
        let wallUs = chosen.wallUs + max(0, displayUs - chosen.displayUs)
        return Date(timeIntervalSince1970: Double(wallUs) / 1_000_000.0)
    }

    private func currentPlaybackDate() -> Date? {
        if let cur = _synchronizer?.currentTime(), cur.isNumeric,
            let mapped = wallDate(forDisplayUs: Int64((cur.seconds * 1_000_000.0).rounded()))
        {
            return mapped
        }
        return lastWallUs.map { Date(timeIntervalSince1970: Double($0) / 1_000_000.0) }
    }

    private func handleData(_ data: Data, for attempt: Attempt) {
        if let code = attempt.statusCode, code != 200 {
            if attempt.errorBody.count < 4096 {
                attempt.errorBody.append(data.prefix(4096 - attempt.errorBody.count))
            }
            return
        }
        attempt.burstBytes += data.count
        if !attempt.recordedBurstThroughput, let respAt = attempt.responseAt,
            case .recording = mode
        {
            let elapsed = CFAbsoluteTimeGetCurrent() - respAt
            if attempt.burstBytes >= 48_000 && elapsed >= 0.025 && elapsed <= 0.8 {
                attempt.recordedBurstThroughput = true
                LinkQuality.shared.recordThroughput(bytes: attempt.burstBytes, elapsed: elapsed)
            }
        }
        do {
            try attempt.parser.feed(data) { record in
                try handleRecord(record, for: attempt)
            }
        } catch {
            attempt.cancel()
            if attempt === standby {
                if attempt.isMainUpgrade {
                    upgradeDeadlineTimer?.cancel()
                    upgradeDeadlineTimer = nil
                    LinkQuality.shared.recordMainDifficulty()
                }
                standby = nil
            } else {
                handleFailure(statusCode: attempt.statusCode, errorCode: nil, hadFrames: attempt.hadFrames)
            }
        }
    }

    private func handleRecord(_ record: StreamRecord, for attempt: Attempt) throws {
        switch StreamRecordKind(rawValue: record.kind) {
        case .videoConfig:
            let cfg = try StreamParser.parseVideoConfig(record.payload)
            if attempt.videoConfig?.raw != cfg.raw {
                guard let fmt = MediaFormatBuilder.videoFormatDescription(from: cfg) else {
                    throw StreamParseError.invalidPayload(kind: 1)
                }
                attempt.videoConfig = cfg
                attempt.videoFormat = fmt
                attempt.sawKeyframe = false
            }

        case .audioConfig:
            let asc = try StreamParser.parseAudioConfig(record.payload)
            if attempt.audioConfigRaw != asc {
                guard let (fmt, rate) = MediaFormatBuilder.audioFormatDescription(from: asc) else {
                    throw StreamParseError.invalidPayload(kind: 3)
                }
                attempt.audioConfigRaw = asc
                attempt.audioFormat = fmt
                attempt.audioSampleRate = rate
            }

        case .videoFrame:
            guard attempt.videoFormat != nil else { return }
            try StreamParser.validateVideoFrame(record.payload)
            let isKey = (record.flags & 1) != 0
            let isJump = (record.flags & 2) != 0
            if !attempt.sawKeyframe {
                guard isKey else { return }
                attempt.sawKeyframe = true
            }
            let frame = ParsedVideoFrame(
                payload: record.payload, ptsUs: record.timestampUs, isKey: isKey, isJump: isJump)
            if attempt.staged {
                handleStagedVideoFrame(frame, for: attempt)
            } else {
                handleActiveVideoFrame(frame, for: attempt)
            }

        case .audioFrame:
            guard !attempt.staged, !muted, let fmt = attempt.audioFormat, attempt.audioSampleRate > 0 else { return }
            guard let base = baseUs else { return }
            if case .recording = mode, !reachedFrom { return }
            attachAudioIfNeeded()
            guard let audioRenderer else { return }
            let displayUs = record.timestampUs - base - gapSkippedUs
            guard displayUs >= -500_000 else { return }
            let pts = CMTime(value: max(0, displayUs), timescale: 1_000_000)
            if let sb = MediaFormatBuilder.audioSampleBuffer(
                payload: record.payload, format: fmt, pts: pts, sampleRate: attempt.audioSampleRate
            ) {
                if audioRenderer.status == .failed { audioRenderer.flush() }
                audioRenderer.enqueue(sb)
            }

        case .endOfRecording:
            if !attempt.staged, case .recording = mode {
                endedFromServer = true
                if !hasPicture || !reachedFrom || lastEnqueuedDisplayUs == 0 {
                    synchronizer.rate = 0
                    publishState(.ended, hasPicture: hasPicture, stalled: false, capacityLimited: false)
                    notifyReady()
                }
            }

        case .jpeg, nil:
            break
        }
    }

    private func handleStagedVideoFrame(_ frame: ParsedVideoFrame, for attempt: Attempt) {
        if frame.isKey {
            attempt.stagedFrames.removeAll(keepingCapacity: true)
        }
        attempt.stagedFrames.append(frame)
        let now = CACurrentMediaTime()
        if attempt.isMainUpgrade {
            // Only promote a speculative 4K main upgrade after the burst drains and
            // continuous post-burst frames prove the line can keep up with real time.
            let actions = attempt.burst.push(frame, ptsUs: frame.ptsUs, isKey: frame.isKey, at: now)
            if attempt.burst.finishedBurst
                || actions.contains(where: { if case .display = $0 { return true }; return false })
            {
                if attempt.upgradeProbeStartWall == nil {
                    attempt.upgradeProbeStartWall = now
                    attempt.upgradeProbeStartPtsUs = frame.ptsUs
                    attempt.upgradeProbeFrames = 1
                } else {
                    attempt.upgradeProbeFrames += 1
                    let wallElapsed = now - (attempt.upgradeProbeStartWall ?? now)
                    let mediaElapsed = Double(frame.ptsUs - (attempt.upgradeProbeStartPtsUs ?? frame.ptsUs)) / 1e6
                    // If wall time is falling significantly behind media time, main cannot hold.
                    if wallElapsed > mediaElapsed + 0.45 && attempt.upgradeProbeFrames >= 3 {
                        upgradeDeadlineTimer?.cancel()
                        upgradeDeadlineTimer = nil
                        attempt.cancel()
                        if attempt === standby { standby = nil }
                        LinkQuality.shared.recordMainDifficulty()
                        return
                    }
                    if attempt.upgradeProbeFrames >= 6 && mediaElapsed >= 0.45 && wallElapsed <= mediaElapsed + 0.35 {
                        promoteStandby(attempt)
                    }
                }
            } else {
                scheduleBurstTimer(for: attempt, staged: true)
            }
            return
        }
        let actions = attempt.burst.push(frame, ptsUs: frame.ptsUs, isKey: frame.isKey, at: now)
        if attempt.stagedFrames.count >= 120
            || actions.contains(where: { if case .display = $0 { return true }; return false })
        {
            promoteStandby(attempt)
        } else {
            scheduleBurstTimer(for: attempt, staged: true)
        }
    }

    private func promoteStandby(_ attempt: Attempt) {
        guard attempt === standby else { return }
        attempt.burstTimer?.cancel()
        attempt.burstTimer = nil
        standby = nil
        active?.cancel()
        active = attempt
        attempt.staged = false

        // Keep the last displayed image on screen without a black flash.
        guard let videoRenderer else { return }
        videoRenderer.flush()
        detachAudio()
        resetTimeline()

        let frames = attempt.stagedFrames
        attempt.stagedFrames.removeAll(keepingCapacity: false)
        guard !frames.isEmpty, let fmt = attempt.videoFormat else { return }

        baseUs = frames[0].ptsUs
        let lastIndex = frames.count - 1
        for (idx, frame) in frames.enumerated() {
            let isNewest = idx == lastIndex
            let relUs = max(0, frame.ptsUs - (baseUs ?? frame.ptsUs))
            let pts = CMTime(value: relUs, timescale: 1_000_000)
            if isNewest {
                synchronizer.setRate(1.0, time: CMTime(value: max(0, relUs - 40_000), timescale: 1_000_000))
            }
            if let sb = MediaFormatBuilder.videoSampleBuffer(
                payload: frame.payload, format: fmt, pts: pts, isKey: frame.isKey,
                doNotDisplay: !isNewest, displayImmediately: isNewest
            ) {
                videoRenderer.enqueue(sb)
            }
        }
        let newest = frames[lastIndex]
        let now = CACurrentMediaTime()
        attempt.hadFrames = true
        retry.recordSuccess()
        lastLiveFrameWall = now
        latency = LiveLatencyMonitor(startedAt: now)
        _ = latency?.recordFrame(ptsUs: newest.ptsUs, at: now)
        mainFallbackTimer?.cancel()
        mainFallbackTimer = nil
        if attempt.isMainUpgrade {
            upgradeDeadlineTimer?.cancel()
            upgradeDeadlineTimer = nil
            servingSub = false
            scheduleMainHealthy(gen: generation)
        } else if !attempt.requestedMain, case .live(_, _, true, _, true) = mode {
            servingSub = true
        }
        if !muted && attempt.audioFormat != nil { attachAudioIfNeeded() }
        #if JIRIS_METRICS && targetEnvironment(simulator)
            if !loggedFirstFrame, case .live = mode {
                loggedFirstFrame = true
                Diagnostics.mark(attempt.requestedMain ? "main stream" : "tile stream")
            }
        #endif
        publishState(.playing, hasPicture: true, stalled: false, capacityLimited: false)
        callbacks.onTime(requestToken, Date(timeIntervalSince1970: Double(newest.ptsUs) / 1_000_000.0))
        notifyReady()
    }

    private func handleActiveVideoFrame(_ frame: ParsedVideoFrame, for attempt: Attempt) {
        guard let mode else { return }
        if videoRenderer == nil {
            if frame.isKey || pendingGOP.count >= 120 {
                pendingGOP.removeAll(keepingCapacity: true)
            }
            if !pendingGOP.isEmpty || frame.isKey {
                pendingGOP.append(frame)
                attempt.hadFrames = true
                lastLiveFrameWall = CACurrentMediaTime()
            }
            return
        }
        switch mode {
        case .live(_, _, let main, _, _):
            let now = CACurrentMediaTime()
            let actions = attempt.burst.push(frame, ptsUs: frame.ptsUs, isKey: frame.isKey, at: now)
            if actions.isEmpty {
                scheduleBurstTimer(for: attempt, staged: false)
            } else {
                for action in actions {
                    applyLiveBurstAction(action, for: attempt, main: main, now: now)
                }
                if !attempt.burst.finishedBurst {
                    scheduleBurstTimer(for: attempt, staged: false)
                }
            }

        case .recording:
            handleRecordingFrame(frame, for: attempt)

        case .still:
            handleStillFrame(frame, for: attempt)
        }
    }

    private func scheduleBurstTimer(for attempt: Attempt, staged: Bool) {
        attempt.burstTimer?.cancel()
        let gen = generation
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + .milliseconds(22))
        timer.setEventHandler { [weak self, weak attempt] in
            guard let self, let attempt, self.generation == gen else { return }
            let now = CACurrentMediaTime()
            if staged {
                guard attempt === self.standby else { return }
                if attempt.burst.flushIfIdle(at: now) != nil {
                    if attempt.isMainUpgrade {
                        if attempt.upgradeProbeStartWall == nil, let newest = attempt.stagedFrames.last {
                            attempt.upgradeProbeStartWall = now
                            attempt.upgradeProbeStartPtsUs = newest.ptsUs
                            attempt.upgradeProbeFrames = 1
                        }
                    } else {
                        self.promoteStandby(attempt)
                    }
                }
            } else {
                guard attempt === self.active, case .live(_, _, let main, _, _) = self.mode else { return }
                if let action = attempt.burst.flushIfIdle(at: now) {
                    self.applyLiveBurstAction(action, for: attempt, main: main, now: now)
                }
            }
        }
        attempt.burstTimer = timer
        timer.resume()
    }

    private func applyLiveBurstAction(
        _ action: LiveBurstSelector<ParsedVideoFrame>.Action,
        for attempt: Attempt,
        main: Bool,
        now: Double
    ) {
        guard let fmt = attempt.videoFormat, let videoRenderer else { return }
        if videoRenderer.requiresFlushToResumeDecoding || videoRenderer.status == .failed {
            videoRenderer.flush()
        }
        switch action {
        case .decodeHidden(let frame):
            if baseUs == nil {
                videoRenderer.flush()
                baseUs = frame.ptsUs
            }
            let relUs = max(0, frame.ptsUs - (baseUs ?? frame.ptsUs))
            if let sb = MediaFormatBuilder.videoSampleBuffer(
                payload: frame.payload, format: fmt,
                pts: CMTime(value: relUs, timescale: 1_000_000),
                isKey: frame.isKey, doNotDisplay: true, displayImmediately: false
            ) {
                videoRenderer.enqueue(sb)
            }

        case .display(let frame, let immediate):
            if baseUs == nil {
                videoRenderer.flush()
                baseUs = frame.ptsUs
            }
            let relUs = max(0, frame.ptsUs - (baseUs ?? frame.ptsUs))
            let pts = CMTime(value: relUs, timescale: 1_000_000)
            if immediate {
                synchronizer.setRate(1.0, time: CMTime(value: max(0, relUs - 40_000), timescale: 1_000_000))
            } else {
                let current = synchronizer.currentTime()
                if current.isNumeric {
                    let drift = pts.seconds - current.seconds
                    if drift > 0.25 || drift < -0.15 {
                        synchronizer.setRate(1.0, time: CMTime(value: max(0, relUs - 40_000), timescale: 1_000_000))
                    }
                }
            }
            if let sb = MediaFormatBuilder.videoSampleBuffer(
                payload: frame.payload, format: fmt, pts: pts,
                isKey: frame.isKey, doNotDisplay: false, displayImmediately: immediate
            ) {
                videoRenderer.enqueue(sb)
            }
            attempt.hadFrames = true
            retry.recordSuccess()
            lastLiveFrameWall = now
            mainFallbackTimer?.cancel()
            mainFallbackTimer = nil
            #if JIRIS_METRICS && targetEnvironment(simulator)
                if !loggedFirstFrame {
                    loggedFirstFrame = true
                    Diagnostics.mark(attempt.requestedMain ? "main stream" : "tile stream")
                }
            #endif
            if currentState != .playing || !hasPicture || stalled || capacityLimited {
                publishState(.playing, hasPicture: true, stalled: false, capacityLimited: false)
            }
            callbacks.onTime(requestToken, Date(timeIntervalSince1970: Double(frame.ptsUs) / 1_000_000.0))
            notifyReady()

            if case .live(_, _, true, _, true) = mode {
                if servingSub {
                    scheduleMainProbeIfEligible(gen: generation)
                } else if mainHealthyTimer == nil {
                    scheduleMainHealthy(gen: generation)
                }
            }

            let drift = latency?.currentDrift(ptsUs: frame.ptsUs, at: now) ?? 0
            let grewTooMuch = latency?.recordFrame(ptsUs: frame.ptsUs, at: now) ?? false
            if case .live(_, _, true, _, true) = mode, !servingSub,
                (grewTooMuch || (drift > 1.2 && LinkQuality.shared.isConstrained))
            {
                stepDownToSub()
            } else if grewTooMuch {
                scheduleReconnect(hadFrames: true)
            }
        }
    }

    private func handleRecordingFrame(_ frame: ParsedVideoFrame, for attempt: Attempt) {
        guard let fmt = attempt.videoFormat, let videoRenderer else { return }
        if videoRenderer.requiresFlushToResumeDecoding || videoRenderer.status == .failed {
            videoRenderer.flush()
        }
        let isFirstFrame = baseUs == nil
        if isFirstFrame {
            videoRenderer.flush()
            baseUs = frame.ptsUs
            gapSkippedUs = 0
            segments = [(displayUs: 0, wallUs: frame.ptsUs)]
        } else if let prevWall = lastWallUs {
            let delta = frame.ptsUs - prevWall
            if frame.isJump {
                let jump = delta - lastStepUs
                if jump > 0 {
                    gapSkippedUs += jump
                    let disp = max(0, frame.ptsUs - (baseUs ?? frame.ptsUs) - gapSkippedUs)
                    segments.append((displayUs: disp, wallUs: frame.ptsUs))
                }
            } else if delta >= 16_000 && delta <= 2_000_000 {
                lastStepUs = delta
            }
        }
        lastWallUs = frame.ptsUs
        let displayUs = max(0, frame.ptsUs - (baseUs ?? frame.ptsUs) - gapSkippedUs)
        lastEnqueuedDisplayUs = max(lastEnqueuedDisplayUs, displayUs)
        let pts = CMTime(value: displayUs, timescale: 1_000_000)

        let doNotDisplay: Bool
        let displayImmediately: Bool
        var justReachedFrom = false
        if !reachedFrom {
            if frame.ptsUs >= recordingTargetUs {
                reachedFrom = true
                justReachedFrom = true
                doNotDisplay = false
                displayImmediately = true
                synchronizer.setRate(Float(recordingSpeed), time: pts)
            } else if isFirstFrame {
                // Show the keyframe immediately while pre-rolling up to `from`.
                doNotDisplay = false
                displayImmediately = true
                synchronizer.setRate(0, time: pts)
            } else {
                // Decode intermediate pre-roll frames at maximum speed without showing.
                doNotDisplay = true
                displayImmediately = false
            }
        } else {
            doNotDisplay = false
            displayImmediately = false
        }

        if let sb = MediaFormatBuilder.videoSampleBuffer(
            payload: frame.payload, format: fmt, pts: pts,
            isKey: frame.isKey, doNotDisplay: doNotDisplay, displayImmediately: displayImmediately
        ) {
            videoRenderer.enqueue(sb)
        }
        attempt.hadFrames = true
        if !doNotDisplay {
            #if JIRIS_METRICS && targetEnvironment(simulator)
                if !loggedFirstFrame {
                    loggedFirstFrame = true
                    Diagnostics.mark("recording stream")
                }
                if justReachedFrom && !loggedRecordingPlaying {
                    loggedRecordingPlaying = true
                    Diagnostics.mark("recording playing")
                }
            #endif
            if currentState != .playing || !hasPicture {
                publishState(.playing, hasPicture: true, stalled: false, capacityLimited: false)
                let reportedUs = reachedFrom ? frame.ptsUs : max(frame.ptsUs, recordingTargetUs)
                callbacks.onTime(requestToken, Date(timeIntervalSince1970: Double(reportedUs) / 1_000_000.0))
            } else if justReachedFrom {
                callbacks.onTime(requestToken, Date(timeIntervalSince1970: Double(frame.ptsUs) / 1_000_000.0))
            }
        }
        if justReachedFrom {
            if !attempt.recordedBurstThroughput, let respAt = attempt.responseAt, attempt.burstBytes >= 24_000 {
                let elapsed = CFAbsoluteTimeGetCurrent() - respAt
                if elapsed >= 0.012 {
                    attempt.recordedBurstThroughput = true
                    LinkQuality.shared.recordThroughput(bytes: attempt.burstBytes, elapsed: elapsed)
                }
            }
            notifyReady()
        }
    }

    private func handleStillFrame(_ frame: ParsedVideoFrame, for attempt: Attempt) {
        guard let fmt = attempt.videoFormat, let videoRenderer else { return }
        videoRenderer.flush()
        let pts = CMTime.zero
        synchronizer.setRate(0, time: pts)
        if let sb = MediaFormatBuilder.videoSampleBuffer(
            payload: frame.payload, format: fmt, pts: pts,
            isKey: true, doNotDisplay: false, displayImmediately: true
        ) {
            videoRenderer.enqueue(sb)
        }
        attempt.hadFrames = true
        #if JIRIS_METRICS && targetEnvironment(simulator)
            if !loggedFirstFrame {
                loggedFirstFrame = true
                Diagnostics.mark("still stream")
            }
        #endif
        publishState(.idle, hasPicture: true, stalled: false, capacityLimited: false)
        callbacks.onTime(requestToken, Date(timeIntervalSince1970: Double(frame.ptsUs) / 1_000_000.0))
        notifyReady()
        attempt.cancel()
        active = nil
    }

    private func handleComplete(_ error: (any Error)?, for attempt: Attempt) {
        if attempt === standby {
            if attempt.isMainUpgrade {
                upgradeDeadlineTimer?.cancel()
                upgradeDeadlineTimer = nil
                LinkQuality.shared.recordMainDifficulty()
            }
            standby = nil
            attempt.cancel()
            return
        }
        let code = attempt.statusCode
        let apiError = attempt.errorBody.isEmpty ? nil : try? API.decoder.decode(APIError.self, from: attempt.errorBody)
        let hadFrames = attempt.hadFrames
        if case .live(_, _, let main, _, _) = mode, error == nil, code == 200,
            let action = attempt.burst.flushNow()
        {
            applyLiveBurstAction(action, for: attempt, main: main, now: CACurrentMediaTime())
        }
        attempt.cancel()
        active = nil

        if let urlError = error as? URLError, urlError.code == .cancelled { return }
        if error is CancellationError { return }

        guard let mode else { return }
        switch mode {
        case .live(_, _, let main, _, let adaptive):
            if main && adaptive && !servingSub && attempt.requestedMain && code != 503 && code != 404 && code != 429 {
                LinkQuality.shared.recordMainDifficulty()
                servingSub = true
            }
            handleFailure(statusCode: code, errorCode: apiError?.code, hadFrames: hadFrames)
        case .recording:
            if code == 404 || endedFromServer {
                if !endedFromServer {
                    publishState(.ended, hasPicture: hasPicture, stalled: false, capacityLimited: false)
                }
            } else if error != nil || (code != nil && code != 200) {
                publishState(
                    .offline, hasPicture: hasPicture, stalled: false,
                    capacityLimited: code == 429 || apiError?.code == "too_many_viewers"
                )
            } else {
                endedFromServer = true
                if !hasPicture || !reachedFrom {
                    synchronizer.rate = 0
                    publishState(.ended, hasPicture: hasPicture, stalled: false, capacityLimited: false)
                }
            }
            notifyReady()
        case .still:
            if !hadFrames {
                let nextState: VideoStream.State = code == 404 ? .ended : .offline
                publishState(nextState, hasPicture: hasPicture, stalled: false, capacityLimited: false)
            }
            notifyReady()
        }
    }

    private func handleFailure(statusCode: Int?, errorCode: String?, hadFrames: Bool) {
        let tooMany = statusCode == 429 || errorCode == "too_many_viewers"
        let offline = statusCode == 503 || statusCode == 404 || errorCode == "camera_offline"
        if tooMany || offline {
            publishState(
                offline ? .offline : .connecting,
                hasPicture: hasPicture,
                stalled: stalled || offline,
                capacityLimited: tooMany
            )
            notifyReady()
        }
        if case .live = mode {
            scheduleReconnect(hadFrames: hadFrames && !tooMany && !offline)
        }
    }

    private func scheduleReconnect(hadFrames: Bool) {
        guard case .live = mode else { return }
        active?.cancel()
        active = nil
        standby?.cancel()
        standby = nil
        retryTimer?.cancel()
        cancelAdaptiveTimers()
        resetTimeline()
        let delay = retry.nextDelay(hadFrames: hadFrames)
        let gen = generation
        let useSub = servingSub
        if delay <= 0 {
            if let mode { openConnection(for: mode, staged: false, forceSub: useSub) }
            return
        }
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + delay)
        timer.setEventHandler { [weak self] in
            guard let self, self.generation == gen, let mode = self.mode else { return }
            self.retryTimer = nil
            self.openConnection(for: mode, staged: false, forceSub: self.servingSub)
        }
        retryTimer = timer
        timer.resume()
    }
}

// MARK: - VideoStream & VideoSurface

// The one way to show video, live and recorded. docs/stream.md in the root has the format.
@MainActor @Observable final class VideoStream {
    enum State { case idle, connecting, playing, ended, offline }
    private(set) var state = State.idle
    /// When the picture on the screen was taken.
    private(set) var time: Date?
    var muted = true {
        didSet {
            guard muted != oldValue else { return }
            worker.setMuted(muted)
        }
    }
    private(set) var hasPicture = false
    private(set) var stalled = false
    private(set) var capacityLimited = false
    private(set) var isPictureInPictureActive = false
    private(set) var isPictureInPicturePossible = false

    private enum ActiveSource: Equatable {
        case live(camera: String, main: Bool)
        case recording(camera: String)
        case still(camera: String)

        var camera: String {
            switch self {
            case .live(let camera, _), .recording(let camera), .still(let camera): camera
            }
        }

        var isLive: Bool {
            if case .live = self { return true }
            return false
        }
    }

    private(set) var layer: AVSampleBufferDisplayLayer
    @ObservationIgnored private var worker: StreamWorker!
    @ObservationIgnored private var pipController: AVPictureInPictureController?
    @ObservationIgnored private var pipProxy: PiPProxy?
    @ObservationIgnored private var pipObservation: NSKeyValueObservation?
    @ObservationIgnored private var activeSource: ActiveSource?
    @ObservationIgnored private var requestToken: UInt64 = 0
    @ObservationIgnored private var workerHasPicture = false
    @ObservationIgnored private var displayReady = false
    @ObservationIgnored private nonisolated(unsafe) var readyObserver: NSObjectProtocol?
    @ObservationIgnored private let surfaces = NSHashTable<VideoSurface.Surface>.weakObjects()
    @ObservationIgnored var displayReadinessOverride: ((AVSampleBufferDisplayLayer) -> Bool)?
    @ObservationIgnored nonisolated let urgentID = UUID()

    private static func makeDisplayLayer() -> AVSampleBufferDisplayLayer {
        let displayLayer = AVSampleBufferDisplayLayer()
        displayLayer.videoGravity = .resizeAspect
        displayLayer.isOpaque = false
        displayLayer.backgroundColor = nil
        return displayLayer
    }

    private func makeWorker(for renderer: AVSampleBufferVideoRenderer) -> StreamWorker {
        StreamWorker(
            videoRenderer: renderer,
            callbacks: StreamWorker.Callbacks(
                onState: { [weak self] token, nextState, nextHasPicture, nextStalled, nextCapacity in
                    Task { @MainActor [weak self] in
                        guard let self, self.requestToken == token else { return }
                        self.applyWorkerState(nextState, nextHasPicture, nextStalled, nextCapacity)
                    }
                },
                onTime: { [weak self] token, date in
                    Task { @MainActor [weak self] in
                        guard let self, self.requestToken == token else { return }
                        self.time = date
                    }
                },
                onReady: { [weak self] token in
                    Task { @MainActor [weak self] in
                        guard let self, self.requestToken == token else { return }
                        StreamPriority.shared.endUrgentVideo(self.urgentID, settle: true)
                    }
                }
            )
        )
    }

    init() {
        let displayLayer = Self.makeDisplayLayer()
        self.layer = displayLayer
        self.worker = nil
        self.worker = makeWorker(for: displayLayer.sampleBufferRenderer)
        observeDisplayReadiness(for: displayLayer)
    }

    deinit {
        if let observer = readyObserver {
            NotificationCenter.default.removeObserver(observer)
        }
        let id = urgentID
        Task { @MainActor in StreamPriority.shared.endUrgentVideo(id, settle: false) }
        worker?.retire()
    }

    /// Adopts a live sub stream whose HTTP connection and latest GOP were already
    /// prewarmed off the main thread during app launch.
    fileprivate init(adopting prewarmed: PrewarmedStream) {
        let displayLayer = Self.makeDisplayLayer()
        self.layer = displayLayer
        self.worker = prewarmed.worker
        self.activeSource = .live(camera: prewarmed.key.camera, main: prewarmed.key.main)
        self.requestToken = 0
        observeDisplayReadiness(for: displayLayer)
        let snapshot = prewarmed.bind(
            onState: { [weak self] token, nextState, nextHasPicture, nextStalled, nextCapacity in
                Task { @MainActor [weak self] in
                    guard let self, self.requestToken == token else { return }
                    self.applyWorkerState(nextState, nextHasPicture, nextStalled, nextCapacity)
                }
            },
            onTime: { [weak self] token, date in
                Task { @MainActor [weak self] in
                    guard let self, self.requestToken == token else { return }
                    self.time = date
                }
            },
            onReady: { [weak self] token in
                Task { @MainActor [weak self] in
                    guard let self, self.requestToken == token else { return }
                    StreamPriority.shared.endUrgentVideo(self.urgentID, settle: true)
                }
            }
        )
        self.state = snapshot.state
        self.workerHasPicture = snapshot.hasPicture
        self.stalled = snapshot.stalled
        self.capacityLimited = snapshot.capacityLimited
        self.time = snapshot.time
        reconcileHasPicture()
        prewarmed.worker.attachRenderer(displayLayer.sampleBufferRenderer)
    }

    private func currentDisplayReady(for displayLayer: AVSampleBufferDisplayLayer) -> Bool {
        if let displayReadinessOverride { return displayReadinessOverride(displayLayer) }
        return displayLayer.isReadyForDisplay
    }

    private func observeDisplayReadiness(for displayLayer: AVSampleBufferDisplayLayer) {
        if let readyObserver {
            NotificationCenter.default.removeObserver(readyObserver)
            self.readyObserver = nil
        }
        displayReady = currentDisplayReady(for: displayLayer)
        let layerID = ObjectIdentifier(displayLayer)
        readyObserver = NotificationCenter.default.addObserver(
            forName: .AVSampleBufferDisplayLayerReadyForDisplayDidChange,
            object: displayLayer,
            queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated {
                guard let self, ObjectIdentifier(self.layer) == layerID else { return }
                let ready = self.currentDisplayReady(for: self.layer)
                if self.displayReady != ready {
                    self.displayReady = ready
                    self.reconcileHasPicture()
                }
            }
        }
    }

    /// Re-checks `layer.isReadyForDisplay` directly so a display-link poll can never
    /// miss a decoded frame becoming visible on screen.
    func refreshDisplayReadiness() {
        let ready = currentDisplayReady(for: layer)
        if displayReady != ready {
            displayReady = ready
            reconcileHasPicture()
        }
    }

    private func reconcileHasPicture() {
        if !displayReady && currentDisplayReady(for: layer) {
            displayReady = true
        }
        let ready = workerHasPicture && displayReady
        if hasPicture != ready {
            hasPicture = ready
            #if JIRIS_METRICS && targetEnvironment(simulator)
                if ready { Diagnostics.mark("layer ready") }
            #endif
        }
    }

    fileprivate func registerSurface(_ surface: VideoSurface.Surface) {
        surfaces.add(surface)
    }

    fileprivate func unregisterSurface(_ surface: VideoSurface.Surface) {
        surfaces.remove(surface)
    }

    /// Replaces the display layer synchronously so pixels from a previous camera,
    /// recording position, or playback mode can never appear underneath a fading cover,
    /// and retires the previous worker and synchronizer off the main thread.
    private func resetDisplaySurface(nextState: State) {
        stopPictureInPicture()
        workerHasPicture = false
        displayReady = false
        if hasPicture { hasPicture = false }
        if time != nil { time = nil }
        if state != nextState { state = nextState }
        if stalled { stalled = false }
        if capacityLimited { capacityLimited = false }

        let oldWorker = worker
        let oldLayer = layer
        let freshLayer = Self.makeDisplayLayer()
        layer = freshLayer
        observeDisplayReadiness(for: freshLayer)

        // Detach the old layer and attach the fresh blank layer in the same
        // Core Animation transaction before any cover fade can happen.
        for surface in surfaces.allObjects {
            surface.attach(freshLayer)
        }
        oldLayer.sampleBufferRenderer.flush(removingDisplayedImage: true, completionHandler: nil)
        worker = makeWorker(for: freshLayer.sampleBufferRenderer)
        oldWorker?.retire(removingImage: true)
    }

    private func shouldResetSurface(for nextSource: ActiveSource, clearDisplayedImage: Bool) -> Bool {
        if clearDisplayedImage { return true }
        guard let previous = activeSource else { return false }
        return previous.camera != nextSource.camera || previous.isLive != nextSource.isLive
    }

    private func applyWorkerState(
        _ nextState: State, _ nextHasPicture: Bool, _ nextStalled: Bool, _ nextCapacity: Bool
    ) {
        if state != nextState { state = nextState }
        workerHasPicture = nextHasPicture
        reconcileHasPicture()
        if stalled != nextStalled { stalled = nextStalled }
        if capacityLimited != nextCapacity { capacityLimited = nextCapacity }
        pipProxy?.setIsPlaying(nextState == .playing)
    }

    /// Exposed for unit tests to verify request-token isolation and display-readiness gating.
    var currentRequestTokenForTesting: UInt64 { requestToken }

    func deliverWorkerEventForTesting(
        token: UInt64, state nextState: State, hasPicture nextHasPicture: Bool, time nextTime: Date?
    ) {
        guard requestToken == token else { return }
        if let nextTime { time = nextTime }
        applyWorkerState(nextState, nextHasPicture, false, false)
    }

    /// Live. main: the large picture, else the small one.
    func live(_ api: API, camera: String, main: Bool, clearDisplayedImage: Bool = false) {
        startLive(api, camera: camera, main: main, adaptive: true, clearDisplayedImage: clearDisplayedImage)
    }

    func startLive(
        _ api: API, camera: String, main: Bool, adaptive: Bool, clearDisplayedImage: Bool = false
    ) {
        let nextSource = ActiveSource.live(camera: camera, main: main)
        let mustReset = shouldResetSurface(for: nextSource, clearDisplayedImage: clearDisplayedImage)
        let changed = activeSource != nextSource
        activeSource = nextSource
        requestToken &+= 1
        let token = requestToken
        if mustReset {
            resetDisplaySurface(nextState: .connecting)
        } else if changed || state == .idle || state == .ended || state == .offline {
            state = .connecting
        }
        if main {
            StreamPriority.shared.beginUrgentVideo(urgentID, timeout: .seconds(2.0))
        }
        let audio = main && !muted
        worker.start(
            .live(api: api, camera: camera, main: main, audio: audio, adaptive: adaptive),
            muted: muted, token: token)
    }

    /// A recording from a moment on. The picture that is there stays until the new one is ready
    /// unless `clearDisplayedImage` is set or the camera/mode changed.
    func play(
        _ api: API, camera: String, from: Date, speed: Double = 1, clearDisplayedImage: Bool = false
    ) {
        let nextSource = ActiveSource.recording(camera: camera)
        let mustReset = shouldResetSurface(for: nextSource, clearDisplayedImage: clearDisplayedImage)
        activeSource = nextSource
        requestToken &+= 1
        let token = requestToken
        if mustReset {
            resetDisplaySurface(nextState: .connecting)
        } else {
            state = .connecting
        }
        StreamPriority.shared.beginUrgentVideo(urgentID, timeout: .seconds(2.5))
        let audio = !muted && abs(speed - 1.0) < 0.01
        worker.start(
            .recording(api: api, camera: camera, from: from, speed: speed, audio: audio),
            muted: muted, token: token)
    }

    /// The sharp picture of a moment in the recordings, without playing.
    func still(_ api: API, camera: String, at: Date, clearDisplayedImage: Bool = false) {
        let nextSource = ActiveSource.still(camera: camera)
        let mustReset = shouldResetSurface(for: nextSource, clearDisplayedImage: clearDisplayedImage)
        activeSource = nextSource
        requestToken &+= 1
        let token = requestToken
        if mustReset {
            resetDisplaySurface(nextState: .connecting)
        } else {
            state = .connecting
        }
        StreamPriority.shared.beginUrgentVideo(urgentID, timeout: .seconds(2.0))
        worker.start(.still(api: api, camera: camera, at: at), muted: true, token: token)
    }

    /// Stops, and keeps the picture.
    func pause() {
        requestToken &+= 1
        let token = requestToken
        StreamPriority.shared.endUrgentVideo(urgentID, settle: false)
        worker.pause(token: token)
    }

    /// Stops, and forgets the picture.
    func stop() {
        activeSource = nil
        requestToken &+= 1
        StreamPriority.shared.endUrgentVideo(urgentID, settle: false)
        resetDisplaySurface(nextState: .idle)
    }

    /// Migrates a running live stream to a different API origin (e.g. tunnel to home) without a black flash.
    func switchAPI(_ api: API) {
        worker.switchAPI(api)
    }

    /// Cancels backoff and restarts immediately after a network change or foreground return.
    func reconnectNow() {
        worker.reconnectNow()
    }

    func preparePictureInPicture() {
        guard pipController == nil, AVPictureInPictureController.isPictureInPictureSupported() else { return }
        let proxy = PiPProxy { [weak self] active in
            self?.isPictureInPictureActive = active
        }
        proxy.setIsPlaying(state == .playing)
        let source = AVPictureInPictureController.ContentSource(
            sampleBufferDisplayLayer: layer, playbackDelegate: proxy)
        let controller = AVPictureInPictureController(contentSource: source)
        controller.delegate = proxy
        controller.canStartPictureInPictureAutomaticallyFromInline = false
        pipObservation = controller.observe(\.isPictureInPicturePossible, options: [.initial, .new]) {
            [weak self] ctrl, _ in
            let possible = ctrl.isPictureInPicturePossible
            Task { @MainActor [weak self] in self?.isPictureInPicturePossible = possible }
        }
        pipProxy = proxy
        pipController = controller
    }

    @discardableResult
    func startPictureInPicture() -> Bool {
        preparePictureInPicture()
        guard let controller = pipController, controller.isPictureInPicturePossible else { return false }
        controller.startPictureInPicture()
        return true
    }

    func stopPictureInPicture() {
        if pipController?.isPictureInPictureActive == true {
            pipController?.stopPictureInPicture()
        }
        pipObservation?.invalidate()
        pipObservation = nil
        pipController = nil
        pipProxy = nil
        isPictureInPictureActive = false
        isPictureInPicturePossible = false
    }
}

struct VideoSurface: UIViewRepresentable {
    let stream: VideoStream

    func makeUIView(context: Context) -> Surface { Surface() }

    func updateUIView(_ view: Surface, context: Context) {
        view.bind(stream)
    }

    static func dismantleUIView(_ view: Surface, coordinator: ()) {
        view.unbind()
    }

    final class Surface: UIView {
        private weak var displayLayer: AVSampleBufferDisplayLayer?
        private weak var boundStream: VideoStream?

        override init(frame: CGRect) {
            super.init(frame: frame)
            isOpaque = false
            backgroundColor = .clear
        }

        required init?(coder: NSCoder) { nil }

        func bind(_ stream: VideoStream) {
            if boundStream !== stream {
                boundStream?.unregisterSurface(self)
                boundStream = stream
                stream.registerSurface(self)
            }
            attach(stream.layer)
        }

        func unbind() {
            boundStream?.unregisterSurface(self)
            boundStream = nil
            detach()
        }

        func attach(_ next: AVSampleBufferDisplayLayer) {
            if displayLayer !== next || next.superlayer !== layer {
                if let old = displayLayer, old !== next, old.superlayer === layer {
                    old.removeFromSuperlayer()
                }
                displayLayer = next
                next.videoGravity = .resizeAspect
                layer.addSublayer(next)
                CATransaction.begin()
                CATransaction.setDisableActions(true)
                next.frame = bounds
                CATransaction.commit()
            }
            setNeedsLayout()
        }

        func detach() {
            if let current = displayLayer, current.superlayer === layer {
                current.removeFromSuperlayer()
            }
            displayLayer = nil
        }

        override func layoutSubviews() {
            super.layoutSubviews()
            guard let current = displayLayer, current.superlayer === layer else { return }
            CATransaction.begin()
            CATransaction.setDisableActions(true)
            current.frame = bounds
            CATransaction.commit()
        }
    }
}

// MARK: - Off-Main-Thread Launch Stream Prewarm

/// Connects and buffers a live sub stream's newest GOP completely off the main thread
/// during app launch so Wall receives live pictures with zero network latency on mount.
final class PrewarmedStream: @unchecked Sendable {
    struct Snapshot: Sendable {
        var state: VideoStream.State = .connecting
        var hasPicture = false
        var stalled = false
        var capacityLimited = false
        var time: Date?
    }

    private struct Sink {
        var snapshot = Snapshot()
        var onState: (@Sendable (UInt64, VideoStream.State, Bool, Bool, Bool) -> Void)?
        var onTime: (@Sendable (UInt64, Date) -> Void)?
        var onReady: (@Sendable (UInt64) -> Void)?
    }

    private final class SinkBox: @unchecked Sendable {
        let mutex = Mutex(Sink())
    }

    let api: API
    let key: StreamKey
    fileprivate let worker: StreamWorker
    private let sink = SinkBox()

    init(api: API, camera: String) {
        self.api = api
        self.key = StreamKey(camera: camera, main: false)
        let sinkRef = sink
        self.worker = StreamWorker(
            videoRenderer: nil,
            callbacks: StreamWorker.Callbacks(
                onState: { token, nextState, nextHasPicture, nextStalled, nextCapacity in
                    let forward: (@Sendable (UInt64, VideoStream.State, Bool, Bool, Bool) -> Void)? =
                        sinkRef.mutex.withLock { s in
                            s.snapshot.state = nextState
                            s.snapshot.hasPicture = nextHasPicture
                            s.snapshot.stalled = nextStalled
                            s.snapshot.capacityLimited = nextCapacity
                            return s.onState
                        }
                    forward?(token, nextState, nextHasPicture, nextStalled, nextCapacity)
                },
                onTime: { token, date in
                    let forward: (@Sendable (UInt64, Date) -> Void)? = sinkRef.mutex.withLock { s in
                        s.snapshot.time = date
                        return s.onTime
                    }
                    forward?(token, date)
                },
                onReady: { token in
                    let forward: (@Sendable (UInt64) -> Void)? = sinkRef.mutex.withLock { $0.onReady }
                    forward?(token)
                }
            )
        )
        self.worker.start(
            .live(api: api, camera: camera, main: false, audio: false, adaptive: false),
            muted: true, token: 0)
    }

    func bind(
        onState: @escaping @Sendable (UInt64, VideoStream.State, Bool, Bool, Bool) -> Void,
        onTime: @escaping @Sendable (UInt64, Date) -> Void,
        onReady: @escaping @Sendable (UInt64) -> Void
    ) -> Snapshot {
        sink.mutex.withLock { s in
            s.onState = onState
            s.onTime = onTime
            s.onReady = onReady
            return s.snapshot
        }
    }

    func stop() {
        sink.mutex.withLock { s in
            s.onState = nil
            s.onTime = nil
            s.onReady = nil
        }
        worker.retire()
    }
}

final class PrewarmedStreamHub: @unchecked Sendable {
    static let shared = PrewarmedStreamHub()
    private let streams = Mutex<[StreamKey: PrewarmedStream]>([:])

    func prewarm(api: API, cameras: [Camera]) {
        var created: [(StreamKey, PrewarmedStream)] = []
        for camera in cameras where camera.status.state == "online" {
            let key = StreamKey(camera: camera.id, main: false)
            let exists = streams.withLock { $0[key] != nil }
            if !exists {
                created.append((key, PrewarmedStream(api: api, camera: camera.id)))
            }
        }
        guard !created.isEmpty else { return }
        streams.withLock { map in
            for (key, item) in created {
                map[key]?.stop()
                map[key] = item
            }
        }
        let batch = created
        DispatchQueue.global(qos: .utility).asyncAfter(deadline: .now() + .seconds(6)) { [weak self] in
            guard let self else { return }
            let stale: [PrewarmedStream] = self.streams.withLock { map in
                var expired: [PrewarmedStream] = []
                for (key, item) in batch where map[key] === item {
                    map.removeValue(forKey: key)
                    expired.append(item)
                }
                return expired
            }
            for item in stale { item.stop() }
        }
    }

    func claim(key: StreamKey, api: API) -> PrewarmedStream? {
        let found: PrewarmedStream? = streams.withLock { map in
            guard let entry = map[key] else { return nil }
            map.removeValue(forKey: key)
            return entry
        }
        guard let found else { return nil }
        if found.api != api {
            found.stop()
            return nil
        }
        return found
    }

    func claimAll(api: API) -> [PrewarmedStream] {
        let all: [PrewarmedStream] = streams.withLock { map in
            let values = Array(map.values)
            map.removeAll()
            return values
        }
        var matched: [PrewarmedStream] = []
        for item in all {
            if item.api == api {
                matched.append(item)
            } else {
                item.stop()
            }
        }
        return matched
    }

    func cancelAll() {
        let all: [PrewarmedStream] = streams.withLock { map in
            let values = Array(map.values)
            map.removeAll()
            return values
        }
        for item in all { item.stop() }
    }
}

// MARK: - Live Stream Pool (Single Request per Camera/Stream + Grace Handoff)

struct StreamKey: Hashable, Sendable {
    let camera: String
    let main: Bool
}

@MainActor final class StreamPool {
    private final class Entry {
        let stream: VideoStream
        var api: API
        var leases = Set<UUID>()
        var prewarmLease: UUID?
        var graceTask: Task<Void, Never>?

        init(stream: VideoStream, api: API) {
            self.stream = stream
            self.api = api
        }
    }

    private var entries: [StreamKey: Entry] = [:]

    var activeCount: Int { entries.count }

    func existing(camera: String, main: Bool) -> VideoStream? {
        entries[StreamKey(camera: camera, main: main)]?.stream
    }

    @discardableResult
    func acquire(api: API, camera: String, main: Bool, lease: UUID, muted: Bool = true) -> VideoStream {
        let key = StreamKey(camera: camera, main: main)
        if let entry = entries[key] {
            entry.graceTask?.cancel()
            entry.graceTask = nil
            if let temp = entry.prewarmLease {
                entry.leases.remove(temp)
                entry.prewarmLease = nil
            }
            entry.leases.insert(lease)
            if main && entry.stream.muted != muted {
                entry.stream.muted = muted
            }
            if entry.api != api {
                entry.api = api
                entry.stream.switchAPI(api)
            } else if entry.stream.state == .idle {
                entry.stream.live(api, camera: camera, main: main)
            }
            return entry.stream
        }
        if !main, let prewarmed = PrewarmedStreamHub.shared.claim(key: key, api: api) {
            let stream = VideoStream(adopting: prewarmed)
            let entry = Entry(stream: stream, api: api)
            entry.leases.insert(lease)
            entries[key] = entry
            return stream
        }
        let stream = VideoStream()
        if main { stream.muted = muted }
        let entry = Entry(stream: stream, api: api)
        entry.leases.insert(lease)
        entries[key] = entry
        let hasActiveSub = main && entries[StreamKey(camera: camera, main: false)]?.stream.hasPicture == true
        stream.startLive(api, camera: camera, main: main, adaptive: !hasActiveSub)
        return stream
    }

    /// Promotes any background-prewarmed launch streams into the pool right before Wall mounts
    /// so tiles inherit already-decoded live layers synchronously on their very first frame.
    func adoptPrewarmed(api: API, grace: Duration = .seconds(3)) {
        for prewarmed in PrewarmedStreamHub.shared.claimAll(api: api) {
            let key = prewarmed.key
            guard entries[key] == nil else {
                prewarmed.stop()
                continue
            }
            let stream = VideoStream(adopting: prewarmed)
            let entry = Entry(stream: stream, api: api)
            let temp = UUID()
            entry.prewarmLease = temp
            entry.leases.insert(temp)
            entries[key] = entry
            release(camera: key.camera, main: key.main, lease: temp, grace: grace)
        }
    }

    /// Starts the main stream immediately on tap before fullScreenCover finishes mounting.
    func prewarmMain(api: API, camera: String, grace: Duration = .seconds(2)) {
        let key = StreamKey(camera: camera, main: true)
        if entries[key] != nil { return }
        let temp = UUID()
        _ = acquire(api: api, camera: camera, main: true, lease: temp)
        entries[key]?.prewarmLease = temp
        release(camera: camera, main: true, lease: temp, grace: grace)
    }

    func release(camera: String, main: Bool, lease: UUID, grace: Duration) {
        let key = StreamKey(camera: camera, main: main)
        guard let entry = entries[key] else { return }
        entry.leases.remove(lease)
        guard entry.leases.isEmpty else { return }
        entry.graceTask?.cancel()
        if grace <= .zero {
            entry.stream.stop()
            entries.removeValue(forKey: key)
            return
        }
        entry.graceTask = Task { @MainActor [weak self, weak entry] in
            try? await Task.sleep(for: grace)
            guard !Task.isCancelled, let self, let entry, self.entries[key] === entry, entry.leases.isEmpty else {
                return
            }
            entry.stream.stop()
            self.entries.removeValue(forKey: key)
        }
    }

    /// Starts sub streams early during launch so they overlap with /me and /cameras.
    func prewarm(api: API, cameras: [Camera], limit: Int = 6, grace: Duration = .seconds(3)) {
        for camera in cameras.filter({ $0.status.state == "online" }).prefix(limit) {
            let lease = UUID()
            _ = acquire(api: api, camera: camera.id, main: false, lease: lease)
            release(camera: camera.id, main: false, lease: lease, grace: grace)
        }
    }

    func switchAPI(_ api: API) {
        for entry in entries.values {
            guard entry.api != api else { continue }
            entry.api = api
            entry.stream.switchAPI(api)
        }
    }

    func reconnectAll() {
        for entry in entries.values {
            entry.stream.reconnectNow()
        }
    }

    func suspendAll(except kept: StreamKey? = nil) {
        for (key, entry) in entries where key != kept {
            entry.graceTask?.cancel()
            entry.graceTask = nil
            entry.stream.stop()
            entries.removeValue(forKey: key)
        }
    }

    func stopAll() {
        suspendAll(except: nil)
    }
}

// MARK: - Scrubbing Strips Cache

struct StripBlock: Hashable, Sendable {
    let camera: String
    let every: Int
    let startSec: Int64
    let endSec: Int64
    let width: Int

    init(camera: String, every: Int, startSec: Int64, endSec: Int64, width: Int = 0) {
        self.camera = camera
        self.every = every
        self.startSec = startSec
        self.endSec = endSec
        self.width = width
    }

    static func alignedBlocks(
        camera: String, from: Date, to: Date, every rawEvery: Int, width: Int = 0
    ) -> [StripBlock] {
        guard to > from, camera.isIdentifier else { return [] }
        let every = max(2, min(3600, rawEvery))
        // Keep 2s detail blocks compact (60s = 30 frames) so slow links download fast
        // and blocks never overflow memory; coarse blocks stay 60 steps (e.g. 1h at every=60).
        let maxSteps = every < 10 ? 30 : 60
        let stepsPerBlock = max(1, min(maxSteps, 86_400 / every))
        let span = Int64(every * stepsPerBlock)
        let fromSec = Int64(floor(from.timeIntervalSince1970))
        let toSec = Int64(ceil(to.timeIntervalSince1970))
        let alignedStart = fromSec >= 0 ? (fromSec / span) * span : ((fromSec - span + 1) / span) * span
        var blocks: [StripBlock] = []
        var cur = alignedStart
        while cur < toSec && blocks.count < 64 {
            blocks.append(StripBlock(camera: camera, every: every, startSec: cur, endSec: cur + span, width: width))
            cur += span
        }
        return blocks
    }

    func isComplete(nowSec: Int64) -> Bool {
        endSec + 5 <= nowSec
    }

    var filename: String {
        width > 0 ? "\(camera)_\(every)_\(startSec)_w\(width).strip" : "\(camera)_\(every)_\(startSec).strip"
    }
}

// The small pictures for scrubbing, in memory and on the disk of the phone.
@MainActor @Observable final class Strips {
    static let shared = Strips()

    /// Changes when new pictures came.
    private(set) var revision = 0

    struct Entry {
        let timeUs: Int64
        let image: CGImage
        let bytes: Int
        var lastUsed: UInt64
    }

    private struct PendingRequest {
        let block: StripBlock
        let api: API
        let priority: UInt64
        let centerSec: Int64
    }

    @ObservationIgnored private let memoryLimitBytes: Int
    @ObservationIgnored private let diskLimitBytes: Int
    @ObservationIgnored private let decodeMaxPixels: Int
    @ObservationIgnored private let maxConcurrentRequests = 3
    @ObservationIgnored private let decodeQueue = DispatchQueue(
        label: "JIris.strips.decode", qos: .userInitiated, attributes: .concurrent)
    @ObservationIgnored private let diskQueue = DispatchQueue(label: "JIris.strips.disk", qos: .utility)

    private final class CameraBucket {
        var entries: [Entry] = []
    }

    private struct InFlightFetch {
        let id: UUID
        let task: URLSessionDataTask
        let request: PendingRequest
    }

    @ObservationIgnored private var cache: [String: CameraBucket] = [:]
    @ObservationIgnored private var memoryBytes = 0
    @ObservationIgnored private var accessTick: UInt64 = 0
    @ObservationIgnored private var wishTick: UInt64 = 0
    @ObservationIgnored private var activeToken: String?

    @ObservationIgnored private var loadedBlocks: [StripBlock: Date] = [:]
    @ObservationIgnored private var desiredByCamera: [String: Set<StripBlock>] = [:]
    @ObservationIgnored private var queued: [StripBlock: PendingRequest] = [:]
    @ObservationIgnored private var inFlight: [StripBlock: InFlightFetch] = [:]
    @ObservationIgnored private var readingDisk: Set<StripBlock> = []
    @ObservationIgnored private var customDirectory: URL?
    @ObservationIgnored nonisolated let priorityListenerID = UUID()

    init(
        memoryLimitBytes: Int = 60 * 1024 * 1024,
        diskLimitBytes: Int = 300 * 1024 * 1024,
        decodeMaxPixels: Int = 480,
        cacheDirectory: URL? = nil
    ) {
        self.memoryLimitBytes = memoryLimitBytes
        self.diskLimitBytes = diskLimitBytes
        self.decodeMaxPixels = max(120, decodeMaxPixels)
        self.customDirectory = cacheDirectory
        StreamPriority.shared.registerListener(id: priorityListenerID) { [weak self] urgent in
            guard let self else { return }
            if urgent {
                self.suspendInFlight()
            } else {
                self.pumpQueue()
            }
        }
    }

    deinit {
        let id = priorityListenerID
        Task { @MainActor in StreamPriority.shared.removeListener(id) }
    }

    /// The nearest picture that is on the phone, and its time. Never waits: call it for each frame of a drag.
    func nearest(_ camera: String, _ at: Date) -> (image: CGImage, time: Date)? {
        guard let bucket = cache[camera], !bucket.entries.isEmpty else { return nil }
        let count = bucket.entries.count
        let targetUs = Int64((at.timeIntervalSince1970 * 1_000_000.0).rounded())
        var low = 0
        var high = count
        while low < high {
            let mid = (low + high) >> 1
            if bucket.entries[mid].timeUs < targetUs {
                low = mid + 1
            } else {
                high = mid
            }
        }
        let chosen: Int
        if low == 0 {
            chosen = 0
        } else if low == count {
            chosen = count - 1
        } else {
            let before = abs(bucket.entries[low - 1].timeUs - targetUs)
            let after = abs(bucket.entries[low].timeUs - targetUs)
            chosen = before <= after ? low - 1 : low
        }
        accessTick &+= 1
        bucket.entries[chosen].lastUsed = accessTick
        let entry = bucket.entries[chosen]
        return (entry.image, Date(timeIntervalSince1970: Double(entry.timeUs) / 1_000_000.0))
    }

    /// Loads a range in the background, one picture for every so many seconds. The newest wish comes first.
    func want(_ api: API, camera: String, from: Date, to: Date, every: Int, width: Int = 0) {
        guard camera.isIdentifier, to > from else { return }
        if activeToken != api.token {
            resetInMemory()
            activeToken = api.token
        }
        let effectiveWidth = width > 0 ? width : (LinkQuality.shared.isConstrained ? 320 : 0)
        let blocks = StripBlock.alignedBlocks(
            camera: camera, from: from, to: to, every: every, width: effectiveWidth)
        let desiredSet = Set(blocks)
        desiredByCamera[camera] = desiredSet

        // Cancel in-flight and queued requests for this camera that nobody wants anymore.
        for (block, fetch) in inFlight where block.camera == camera && !desiredSet.contains(block) {
            fetch.task.cancel()
            inFlight.removeValue(forKey: block)
            StreamPriority.shared.releaseStripSlot()
        }
        for block in queued.keys where block.camera == camera && !desiredSet.contains(block) {
            queued.removeValue(forKey: block)
        }

        wishTick &+= 1
        let priority = wishTick
        let now = Date.now
        let nowSec = Int64(now.timeIntervalSince1970)
        let centerSec = Int64(((from.timeIntervalSince1970 + to.timeIntervalSince1970) * 0.5).rounded())

        for block in blocks {
            if let loadedAt = loadedBlocks[block] {
                if block.isComplete(nowSec: nowSec) { continue }
                if now.timeIntervalSince(loadedAt) < 2.0 { continue }
            }
            if inFlight[block] != nil || readingDisk.contains(block) { continue }

            if block.isComplete(nowSec: nowSec), let folder = diskFolder(for: api.token) {
                let file = folder.appending(path: block.filename)
                let maxPixels = decodeMaxPixels
                readingDisk.insert(block)
                diskQueue.async { [weak self] in
                    let diskBytes = try? Data(contentsOf: file)
                    guard let diskBytes else {
                        Task { @MainActor [weak self] in
                            guard let self else { return }
                            self.readingDisk.remove(block)
                            guard self.isStillDesired(block) else { return }
                            self.queued[block] = PendingRequest(
                                block: block, api: api, priority: priority, centerSec: centerSec)
                            self.pumpQueue()
                        }
                        return
                    }
                    let decoded = diskBytes.isEmpty ? [] : Self.decodeStripStream(diskBytes, maxPixels: maxPixels)
                    Task { @MainActor [weak self] in
                        guard let self else { return }
                        self.readingDisk.remove(block)
                        guard self.activeToken == api.token else { return }
                        self.loadedBlocks[block] = .now
                        if !decoded.isEmpty {
                            self.insert(decoded, camera: block.camera)
                        }
                    }
                }
            } else {
                queued[block] = PendingRequest(block: block, api: api, priority: priority, centerSec: centerSec)
            }
        }
        pumpQueue()
    }

    func clear(token: String? = nil) {
        resetInMemory()
        activeToken = nil
        if let customDirectory {
            diskQueue.async { try? FileManager.default.removeItem(at: customDirectory) }
        } else if let token {
            let folder = Frames.directory(token).appending(path: "strips")
            diskQueue.async { try? FileManager.default.removeItem(at: folder) }
        }
    }

    /// Exposed for unit tests to verify memory lookup, sorting, and eviction directly.
    func insertForTesting(camera: String, time: Date, image: CGImage) {
        let us = Int64((time.timeIntervalSince1970 * 1_000_000.0).rounded())
        insert([(us, image)], camera: camera)
    }

    /// Cancels in-flight strip HTTP downloads and re-queues still-desired blocks so
    /// an urgent live or recording stream gets the full link immediately.
    func suspendInFlight() {
        guard !inFlight.isEmpty else { return }
        let active = inFlight
        inFlight.removeAll()
        for (block, fetch) in active {
            fetch.task.cancel()
            StreamPriority.shared.releaseStripSlot()
            if isStillDesired(block) {
                queued[block] = fetch.request
            }
        }
    }

    var cachedMemoryBytes: Int { memoryBytes }
    var inFlightCount: Int { inFlight.count }
    var queuedCount: Int { queued.count }

    private func resetInMemory() {
        let active = inFlight
        inFlight.removeAll()
        for fetch in active.values {
            fetch.task.cancel()
            StreamPriority.shared.releaseStripSlot()
        }
        queued.removeAll()
        desiredByCamera.removeAll()
        readingDisk.removeAll()
        loadedBlocks.removeAll()
        cache.removeAll()
        memoryBytes = 0
        revision += 1
    }

    private func isStillDesired(_ block: StripBlock) -> Bool {
        desiredByCamera[block.camera]?.contains(block) == true
    }

    private func diskFolder(for token: String?) -> URL? {
        if let customDirectory { return customDirectory }
        guard let token else { return nil }
        return Frames.directory(token).appending(path: "strips")
    }

    private func pumpQueue() {
        while inFlight.count < maxConcurrentRequests && StreamPriority.shared.canStartStrip() && !queued.isEmpty {
            guard let next = queued.values.max(by: { a, b in
                if a.priority != b.priority { return a.priority < b.priority }
                let distA = abs((a.block.startSec + a.block.endSec) / 2 - a.centerSec)
                let distB = abs((b.block.startSec + b.block.endSec) / 2 - b.centerSec)
                return distA > distB
            }) else { break }
            queued.removeValue(forKey: next.block)
            guard isStillDesired(next.block) else { continue }
            guard StreamPriority.shared.acquireStripSlot() else {
                queued[next.block] = next
                break
            }
            startFetch(next)
        }
    }

    private func startFetch(_ req: PendingRequest) {
        let block = req.block
        var query = [
            URLQueryItem(name: "from", value: Date(timeIntervalSince1970: Double(block.startSec)).ISO8601Format()),
            URLQueryItem(name: "to", value: Date(timeIntervalSince1970: Double(block.endSec)).ISO8601Format()),
            URLQueryItem(name: "every", value: String(block.every)),
        ]
        if block.width > 0 {
            query.append(.init(name: "width", value: String(block.width)))
        }
        guard let urlReq = try? req.api.request(req.api.url("cameras/\(block.camera)/recording/strip", query)) else {
            StreamPriority.shared.releaseStripSlot()
            return
        }

        final class FetchState: @unchecked Sendable {
            let lock = Mutex<Bool>(false)
            let sentAt = CFAbsoluteTimeGetCurrent()
            var responseAt: Double?
            var statusCode = 0
            var parser = StreamParser()
            var raw = Data()
        }

        let state = FetchState()
        let fetchID = UUID()
        let token = req.api.token
        let folder = diskFolder(for: token)
        let diskLimit = diskLimitBytes
        let maxPixels = decodeMaxPixels

        let task = req.api.streamTask(
            urlReq,
            priority: URLSessionTask.lowPriority,
            onResponse: { response in
                let code = (response as? HTTPURLResponse)?.statusCode ?? 0
                let now = CFAbsoluteTimeGetCurrent()
                if code == 200 {
                    LinkQuality.shared.recordResponse(ttfb: now - state.sentAt, now: now)
                }
                state.lock.withLock { _ in
                    state.statusCode = code
                    state.responseAt = now
                }
                return code == 200 ? .allow : .cancel
            },
            onData: { [weak self] chunk in
                guard let self else { return }
                let batch: [(Int64, Data)] = state.lock.withLock { _ in
                    guard state.statusCode == 200 else { return [] }
                    state.raw.append(chunk)
                    var found: [(Int64, Data)] = []
                    _ = try? state.parser.feed(chunk) { record in
                        if record.kind == StreamRecordKind.jpeg.rawValue {
                            found.append((record.timestampUs, Data(record.payload)))
                        }
                    }
                    return found
                }
                guard !batch.isEmpty else { return }
                self.decodeQueue.async { [weak self] in
                    let images = batch.compactMap { (ts, jpeg) -> (Int64, CGImage)? in
                        guard let cg = Self.decodeJPEG(jpeg, maxPixels: maxPixels) else { return nil }
                        return (ts, cg)
                    }
                    guard !images.isEmpty else { return }
                    Task { @MainActor [weak self] in
                        guard let self, self.activeToken == token else { return }
                        self.insert(images, camera: block.camera)
                    }
                }
            },
            onComplete: { [weak self] error in
                guard let self else { return }
                let now = CFAbsoluteTimeGetCurrent()
                let (ok, rawBytes, respAt): (Bool, Data, Double?) = state.lock.withLock { _ in
                    let good = error == nil && state.statusCode == 200 && ((try? state.parser.finish()) != nil)
                    return (good, good ? state.raw : Data(), state.responseAt)
                }
                if ok, let respAt, rawBytes.count >= 24_000 {
                    LinkQuality.shared.recordThroughput(bytes: rawBytes.count, elapsed: now - respAt, now: now)
                }
                Task { @MainActor [weak self] in
                    guard let self else { return }
                    if self.inFlight[block]?.id == fetchID {
                        self.inFlight.removeValue(forKey: block)
                        StreamPriority.shared.releaseStripSlot()
                    }
                    if ok && self.activeToken == token {
                        let completedAt = Date.now
                        self.loadedBlocks[block] = completedAt
                        let nowSec = Int64(completedAt.timeIntervalSince1970)
                        if block.isComplete(nowSec: nowSec), let folder {
                            let bytesToWrite = rawBytes
                            self.diskQueue.async {
                                Self.writeBlockToDisk(
                                    bytesToWrite, folder: folder, filename: block.filename, limitBytes: diskLimit)
                            }
                        }
                    }
                    self.pumpQueue()
                }
            }
        )
        inFlight[block] = InFlightFetch(id: fetchID, task: task, request: req)
        task.resume()
    }

    private func insert(_ items: [(Int64, CGImage)], camera: String) {
        let bucket = cache[camera] ?? {
            let created = CameraBucket()
            cache[camera] = created
            return created
        }()
        var changed = false
        for (timeUs, image) in items {
            let cost = max(1, image.bytesPerRow * image.height)
            accessTick &+= 1
            let entry = Entry(timeUs: timeUs, image: image, bytes: cost, lastUsed: accessTick)
            var low = 0
            var high = bucket.entries.count
            while low < high {
                let mid = (low + high) >> 1
                if bucket.entries[mid].timeUs < timeUs {
                    low = mid + 1
                } else {
                    high = mid
                }
            }
            if low < bucket.entries.count && bucket.entries[low].timeUs == timeUs {
                memoryBytes -= bucket.entries[low].bytes
                bucket.entries[low] = entry
                memoryBytes += cost
            } else {
                bucket.entries.insert(entry, at: low)
                memoryBytes += cost
            }
            changed = true
        }
        evictMemoryIfNeeded()
        if changed { revision += 1 }
    }

    private func evictMemoryIfNeeded() {
        guard memoryBytes > memoryLimitBytes else { return }
        let target = memoryLimitBytes * 85 / 100
        var all: [(camera: String, timeUs: Int64, lastUsed: UInt64, bytes: Int)] = []
        for (cam, bucket) in cache {
            for e in bucket.entries {
                all.append((cam, e.timeUs, e.lastUsed, e.bytes))
            }
        }
        all.sort { $0.lastUsed < $1.lastUsed }
        var toRemove: [String: Set<Int64>] = [:]
        var projected = memoryBytes
        for item in all {
            if projected <= target { break }
            toRemove[item.camera, default: []].insert(item.timeUs)
            projected -= item.bytes
        }
        for (cam, times) in toRemove {
            guard let bucket = cache[cam] else { continue }
            bucket.entries.removeAll { entry in
                if times.contains(entry.timeUs) {
                    memoryBytes -= entry.bytes
                    return true
                }
                return false
            }
            // Allow evicted completed blocks to be reloaded from disk on demand.
            loadedBlocks = loadedBlocks.filter { block, _ in
                guard block.camera == cam else { return true }
                let startUs = block.startSec * 1_000_000
                let endUs = block.endSec * 1_000_000
                return !times.contains(where: { $0 >= startUs && $0 < endUs })
            }
        }
    }

    private nonisolated static func decodeJPEG(_ data: Data, maxPixels: Int = 480) -> CGImage? {
        guard let source = CGImageSourceCreateWithData(data as CFData, nil) else { return nil }
        if maxPixels < 480 {
            let options: [CFString: Any] = [
                kCGImageSourceCreateThumbnailFromImageAlways: true,
                kCGImageSourceShouldCacheImmediately: true,
                kCGImageSourceThumbnailMaxPixelSize: max(1, maxPixels),
            ]
            return CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary)
        }
        let options: [CFString: Any] = [
            kCGImageSourceShouldCacheImmediately: true,
            kCGImageSourceShouldCache: true,
        ]
        return CGImageSourceCreateImageAtIndex(source, 0, options as CFDictionary)
    }

    private nonisolated static func decodeStripStream(_ data: Data, maxPixels: Int = 480) -> [(Int64, CGImage)] {
        var parser = StreamParser()
        var out: [(Int64, CGImage)] = []
        _ = try? parser.feed(data) { record in
            if record.kind == StreamRecordKind.jpeg.rawValue,
                let cg = decodeJPEG(record.payload, maxPixels: maxPixels)
            {
                out.append((record.timestampUs, cg))
            }
        }
        return out
    }

    private nonisolated static func writeBlockToDisk(
        _ data: Data, folder: URL, filename: String, limitBytes: Int
    ) {
        let fm = FileManager.default
        try? fm.createDirectory(at: folder, withIntermediateDirectories: true)
        let destination = folder.appending(path: filename)
        try? data.write(to: destination, options: [.atomic, .completeFileProtection])
        pruneDiskCache(folder: folder, limitBytes: limitBytes)
    }

    private nonisolated static func pruneDiskCache(folder: URL, limitBytes: Int) {
        let fm = FileManager.default
        let keys: Set<URLResourceKey> = [.fileSizeKey, .contentModificationDateKey]
        guard let urls = try? fm.contentsOfDirectory(at: folder, includingPropertiesForKeys: Array(keys)) else {
            return
        }
        var items: [(url: URL, size: Int, date: Date)] = []
        var total = 0
        for url in urls {
            guard let values = try? url.resourceValues(forKeys: keys),
                let size = values.fileSize
            else { continue }
            total += size
            items.append((url, size, values.contentModificationDate ?? .distantPast))
        }
        guard total > limitBytes else { return }
        let target = limitBytes * 85 / 100
        items.sort { $0.date < $1.date }
        for item in items {
            if total <= target { break }
            try? fm.removeItem(at: item.url)
            total -= item.size
        }
    }
}
