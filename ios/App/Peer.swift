import AVFoundation
import Foundation
import Synchronization
@preconcurrency import WebRTC

final class FrameCounter: NSObject, RTCVideoRenderer, Sendable {
    let timestamp = Mutex<Int64?>(nil)
    func setSize(_ size: CGSize) {}
    func renderFrame(_ frame: RTCVideoFrame?) {
        if let frame { timestamp.withLock { $0 = frame.timeStampNs } }
    }
}

@MainActor final class Peer {
    private static let factory: RTCPeerConnectionFactory = {
        // The binary references capture APIs, but this client is receive-only.
        // Do not let WebRTC restore its default play-and-record audio category.
        let configuration = RTCAudioSessionConfiguration.webRTC()
        configuration.category = AVAudioSession.Category.playback.rawValue
        configuration.mode = AVAudioSession.Mode.moviePlayback.rawValue
        configuration.categoryOptions = []
        RTCAudioSessionConfiguration.setWebRTC(configuration)
        return RTCPeerConnectionFactory(
            encoderFactory: RTCDefaultVideoEncoderFactory(), decoderFactory: RTCDefaultVideoDecoderFactory())
    }()
    private let api: API
    private var peer: RTCPeerConnection?
    private var location: URL?
    private(set) var receivesAudio = false
    private var speaker: RTCAudioTrack?
    private var track: RTCVideoTrack?
    private(set) lazy var view: RTCMTLVideoView = {
        let renderer = RTCMTLVideoView()
        renderer.videoContentMode = .scaleAspectFit
        return renderer
    }()
    let frames = FrameCounter()
    init(api: API) {
        self.api = api
    }
    func mute(_ muted: Bool) { speaker?.isEnabled = !muted }
    func start(_ url: URL, audio: Bool, muted: Bool) async throws {
        let config = RTCConfiguration()
        config.sdpSemantics = .unifiedPlan
        let constraints = RTCMediaConstraints(mandatoryConstraints: nil, optionalConstraints: nil)
        guard let connection = Self.factory.peerConnection(with: config, constraints: constraints, delegate: nil)
        else { throw APIError("whep") }
        peer = connection
        let receive = RTCRtpTransceiverInit()
        receive.direction = .recvOnly
        _ = connection.addTransceiver(of: .video, init: receive)
        if audio {
            _ = connection.addTransceiver(of: .audio, init: receive)
        }
        let offer = try await connection.offer(for: constraints)
        try await connection.setLocalDescription(offer)
        for _ in 0..<25 {
            if connection.iceGatheringState == .complete { break }
            try await Task.sleep(for: .milliseconds(40))
        }
        var request = try api.request(url, "POST")
        request.setValue("application/sdp", forHTTPHeaderField: "Content-Type")
        request.timeoutInterval = 5
        request.httpBody = Data((connection.localDescription ?? offer).sdp.utf8)
        let (data, http) = try await api.data(request)
        if let value = http.value(forHTTPHeaderField: "Location"),
            let resource = URL(string: value, relativeTo: url)?.absoluteURL, resource.sameOrigin(api.server)
        {
            location = resource
        }
        try Task.checkCancellation()
        receivesAudio = Self.hasIncomingAudio(String(decoding: data, as: UTF8.self))
        try await connection.setRemoteDescription(
            RTCSessionDescription(type: .answer, sdp: String(decoding: data, as: UTF8.self)))
        try Task.checkCancellation()
        for item in connection.receivers {
            if let video = item.track as? RTCVideoTrack {
                track = video
                video.add(view)
                video.add(frames)
            }
            if let audio = item.track as? RTCAudioTrack {
                speaker = audio
                mute(muted)
            }
        }
    }
    nonisolated static func hasIncomingAudio(_ sdp: String) -> Bool {
        let lines = sdp.split(whereSeparator: { $0.isNewline })
        var audio = false
        for line in lines {
            if line.hasPrefix("m=") { audio = line.hasPrefix("m=audio ") && !line.hasPrefix("m=audio 0 ") }
            if audio && (line == "a=sendonly" || line == "a=sendrecv") { return true }
        }
        return false
    }
    func stop() {
        track?.remove(view)
        track?.remove(frames)
        peer?.close()
        peer = nil
        if let location {
            self.location = nil
            Task { [api] in _ = try? await api.data(api.request(location, "DELETE")) }
        }
    }
}
