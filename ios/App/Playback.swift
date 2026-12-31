import AVKit
import Observation
import SwiftUI
import Synchronization

struct Watchdog {
    enum Action { case connecting, live, fallback, reconnect }
    let whep: Bool
    var start: Double
    private(set) var last: Double?
    private var stamp: Int64?
    init(whep: Bool, now: Double) {
        self.whep = whep
        start = now
    }
    mutating func check(at now: Double, stamp next: Int64?, failed: Bool = false) -> Action {
        if let next, next != stamp {
            stamp = next
            last = now
        }
        let limit = last == nil ? (whep ? 3.0 : 10.0) : 3.0
        if failed || now - (last ?? start) >= limit { return whep ? .fallback : .reconnect }
        return last == nil ? .connecting : .live
    }
}
@Observable @MainActor final class Playback {
    enum State { case connecting, live, stale, offline }
    var state = State.connecting
    var capacityLimited = false
    var peer: Peer?
    // SwiftUI may create tile values frequently. Allocate AVFoundation objects
    // only for surfaces that are actually being shown.
    @ObservationIgnored private lazy var player: AVPlayer = {
        let player = AVPlayer()
        player.isMuted = muted
        return player
    }()
    @ObservationIgnored private(set) lazy var layer: AVPlayerLayer = AVPlayerLayer(player: player)
    var muted = true {
        didSet {
            player.isMuted = muted
            peer?.mute(muted)
        }
    }
    var pip: AVPictureInPictureController?
    private(set) var hasItem = false
    private var generation = UUID()
    @ObservationIgnored private var wallTask: Task<Void, Never>?
    @ObservationIgnored var held = false
    var preview: UIImage?
    func startTile(api: API, camera: Camera) {
        guard wallTask == nil else { return }
        wallTask = Task {
            await live(api: api, camera: camera, main: false, preferHLS: false)
        }
    }
    func stopTile() {
        guard !held else { return }
        wallTask?.cancel()
        wallTask = nil
        stop()
    }

    func stop() {
        generation = UUID()
        state = .offline
        capacityLimited = false
        peer?.stop()
        peer = nil
        pip?.stopPictureInPicture()
        pip = nil
        if hasItem {
            player.pause()
            player.replaceCurrentItem(with: nil)
            hasItem = false
        }
    }
    func live(api: API, camera: Camera, main: Bool, preferHLS: Bool) async {
        stop()
        guard camera.status.state == "online" else { return }
        state = .connecting
        let ticket = generation
        let path = "cameras/\(camera.id)/live/"
        let query = [URLQueryItem(name: "stream", value: main ? "main" : "sub")]

        #if JIRIS_METRICS && targetEnvironment(simulator)
            if main { Diagnostics.mark("main requested") }
            let preferHLS = preferHLS || (main && ProcessInfo.processInfo.arguments.contains("-main-hls"))
        #endif
        if !preferHLS {
            let rtc = Peer(api: api)
            peer = rtc
            do {
                try await rtc.start(
                    api.url(path + "whep", query), audio: main && camera.can?.audio != false,
                    muted: muted)
                var monitor = Watchdog(whep: true, now: CACurrentMediaTime())
                while !Task.isCancelled && generation == ticket {
                    if !muted && !rtc.receivesAudio { break }
                    let result = monitor.check(
                        at: CACurrentMediaTime(), stamp: rtc.frames.timestamp.withLock { $0 })
                    if result == .fallback { break }

                    #if JIRIS_METRICS && targetEnvironment(simulator)
                        if result == .live && state != .live { Diagnostics.mark(main ? "main WHEP" : "tile WHEP") }
                    #endif
                    state = result == .live ? .live : .connecting
                    try await Task.sleep(for: .milliseconds(300))
                }
            } catch let error as APIError where error.code == "too_many_viewers" {
                if ticket == generation { capacityLimited = true }
            } catch {}
            rtc.stop()
            guard ticket == generation, !Task.isCancelled else { return }
            if state == .live { state = .stale }
            peer = nil
        }
        while !Task.isCancelled && ticket == generation {
            do {
                let media = try await MediaTokens.shared.url(api: api, path: path + "index.m3u8", query: query)
                let item = AVPlayerItem(url: media.url)
                guard ticket == generation, !Task.isCancelled else { return }

                let output = AVPlayerItemVideoOutput(pixelBufferAttributes: nil)
                item.add(output)
                hasItem = true
                player.replaceCurrentItem(with: item)
                if main && AVPictureInPictureController.isPictureInPictureSupported() {
                    pip = AVPictureInPictureController(playerLayer: layer)
                }
                player.play()
                var monitor = Watchdog(whep: false, now: CACurrentMediaTime())
                while !Task.isCancelled && generation == ticket {
                    if media.refresh <= .now { break }
                    let time = output.itemTime(forHostTime: CACurrentMediaTime())
                    var pts = CMTime.invalid
                    var stamp: Int64?
                    if time.isNumeric, output.hasNewPixelBuffer(forItemTime: time),
                        output.copyPixelBuffer(forItemTime: time, itemTimeForDisplay: &pts) != nil, pts.isNumeric
                    {
                        stamp = pts.convertScale(90000, method: .default).value
                    }
                    let result = monitor.check(
                        at: CACurrentMediaTime(), stamp: stamp, failed: item.status == .failed)
                    if result == .reconnect { break }

                    #if JIRIS_METRICS && targetEnvironment(simulator)
                        if result == .live && state != .live { Diagnostics.mark(main ? "main HLS" : "tile HLS") }
                    #endif
                    if result == .live {
                        capacityLimited = false
                        state = .live
                    }
                    try await Task.sleep(for: .milliseconds(300))
                }
            } catch {}
            guard ticket == generation else { return }
            state = .stale
            pip?.stopPictureInPicture()
            player.replaceCurrentItem(with: nil)
            hasItem = false
            try? await Task.sleep(for: .seconds(2))
        }
    }
}
struct PlayerSurface: UIViewRepresentable {
    let playback: Playback
    func makeUIView(context: Context) -> Surface { Surface() }
    func updateUIView(_ view: Surface, context: Context) {
        view.install(playback.peer?.view, layer: playback.hasItem ? playback.layer : nil)
    }
    final class Surface: UIView {
        private var video: UIView?
        private var player: AVPlayerLayer?
        func install(_ current: UIView?, layer next: AVPlayerLayer?) {
            if player !== next || next?.superlayer !== layer {
                player?.removeFromSuperlayer()
                player = next
                if let next { layer.addSublayer(next) }
            }
            if current !== video || current?.superview !== self {
                video?.removeFromSuperview()
                video = current
                if let current { addSubview(current) }
            }
            setNeedsLayout()
        }
        override func layoutSubviews() {
            super.layoutSubviews()
            CATransaction.begin()
            CATransaction.setDisableActions(true)
            player?.frame = bounds
            video?.frame = bounds
            CATransaction.commit()
        }
    }
}
