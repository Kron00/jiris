import AVFoundation
import SwiftUI

// The one way to show video, live and recorded. docs/stream.md in the root has the format.
// This is only the outline that the screens can rely on. The engine behind it comes next.
@MainActor @Observable final class VideoStream {
    enum State { case idle, connecting, playing, ended, offline }
    private(set) var state = State.idle
    /// When the picture on the screen was taken.
    private(set) var time: Date?
    var muted = true
    @ObservationIgnored let layer = AVSampleBufferDisplayLayer()

    /// Live. main: the large picture, else the small one.
    func live(_ api: API, camera: String, main: Bool) {}
    /// A recording from a moment on. The picture that is there stays until the new one is ready.
    func play(_ api: API, camera: String, from: Date, speed: Double = 1) {}
    /// The sharp picture of a moment in the recordings, without playing.
    func still(_ api: API, camera: String, at: Date) {}
    /// Stops, and keeps the picture.
    func pause() {}
    /// Stops, and forgets the picture.
    func stop() {}
}

struct VideoSurface: UIViewRepresentable {
    let stream: VideoStream
    func makeUIView(context: Context) -> UIView { UIView() }
    func updateUIView(_ view: UIView, context: Context) {}
}

// The small pictures for scrubbing, in memory and on the disk of the phone.
@MainActor @Observable final class Strips {
    static let shared = Strips()
    /// Changes when new pictures came.
    private(set) var revision = 0
    /// The nearest picture that is on the phone, and its time. Never waits: call it for each frame of a drag.
    func nearest(_ camera: String, _ at: Date) -> (image: CGImage, time: Date)? { nil }
    /// Loads a range in the background, one picture for every so many seconds. The newest wish comes first.
    func want(_ api: API, camera: String, from: Date, to: Date, every: Int) {}
}
