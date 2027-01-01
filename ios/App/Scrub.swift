import ImageIO
import SwiftUI
import Synchronization
import UIKit

struct ScrubScale {
    let window: Double
    let width: Double
    init(window: Double, width: Double) {
        self.window = min(86400, max(300, window))
        self.width = max(1, width)
    }
    var seconds: Double { window / width }
    var every: Int { min(3600, max(2, Int(ceil(seconds * 3 / 2)) * 2)) }
    var major: Double {
        [60, 120, 300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200].first {
            Double($0) / seconds >= 68
        }.map(Double.init) ?? 86400
    }
    func x(_ date: Date, at center: Date) -> Double { width / 2 + date.timeIntervalSince(center) / seconds }
    func date(_ x: Double, at center: Date) -> Date { center.addingTimeInterval((x - width / 2) * seconds) }
    func trim(_ span: Span, start: Bool, to date: Date, now: Date) -> Span {
        if start { return Span(from: min(date, span.to.addingTimeInterval(-1)), to: span.to) }
        return Span(from: span.from, to: min(now, max(date, span.from.addingTimeInterval(1))))
    }
}

extension Timeline.Mark {
    var priority: Int {
        switch label {
        case "person": 0
        case "car", "bus", "truck", "motorcycle", "bicycle": 1
        case "dog", "cat", "bird", "horse", "sheep", "cow", "bear": 2
        case "motion": 4
        default: 3
        }
    }

    func contains(_ date: Date) -> Bool {
        date >= from && date <= (to ?? .now)
    }
}

extension Array where Element == Timeline.Mark {
    // A jump lands three seconds before the event. Skip that same event in
    // both directions until playback passes it, including keyframe rounding.
    func adjacent(to position: Date, selected: Timeline.Mark?, forward: Bool) -> Timeline.Mark? {
        let pivot: Date
        if let selected, position >= selected.from.addingTimeInterval(-5),
            position <= (selected.to ?? selected.from.addingTimeInterval(5))
        {
            pivot = selected.from
        } else {
            pivot = position
        }
        let i = lowerBound(pivot.addingTimeInterval(forward ? 0.001 : 0)) + (forward ? 0 : -1)
        return indices.contains(i) ? self[i] : nil
    }

    // Keep groups fixed as the viewport moves. Use an explicitly selected event as
    // the anchor so skipping to an event never leaves its photo behind another one.
    func grouped(spacing: TimeInterval, anchor: Timeline.Mark?) -> (marks: [Timeline.Mark], counts: [Int]) {
        guard !isEmpty else { return ([], []) }
        var pivot = count - 1
        if let anchor {
            var i = lowerBound(anchor.from)
            while i < count && self[i].from == anchor.from {
                if self[i].id == anchor.id { pivot = i; break }
                i += 1
            }
        }
        var marks = [Timeline.Mark]()
        var counts = [Int]()
        let gap = Swift.max(0.001, spacing)
        var first = lowerBound(self[pivot].from.addingTimeInterval(-gap))
        var i = first
        while i > 0 {
            let previous = i - 1
            i = lowerBound(self[previous].from.addingTimeInterval(-gap))
            marks.append(self[previous])
            counts.append(previous + 1 - i)
        }
        marks.reverse()
        counts.reverse()
        i = pivot
        while i < count {
            marks.append(self[i])
            i = Swift.max(i + 1, lowerBound(self[i].from.addingTimeInterval(gap)))
            counts.append(i - first)
            first = i
        }
        return (marks, counts)
    }

    // Group positions stay tied to the ruler. Choosing a more important subject
    // changes its picture, symbol and tap target without shifting the group.
    func representatives(counts: [Int], anchor: Timeline.Mark?) -> [Timeline.Mark] {
        var index = 0
        return counts.map { size in
            defer { index += size }
            var best = self[index]
            for mark in self[index..<(index + size)] {
                if mark.id == anchor?.id { return mark }
                if mark.priority < best.priority { best = mark }
            }
            return best
        }
    }

    func lowerBound(_ date: Date) -> Int {
        var low = 0
        var high = count
        while low < high {
            let i = (low + high) / 2
            if self[i].from < date { low = i + 1 } else { high = i }
        }
        return low
    }
}

struct Scrub: UIViewRepresentable {
    let deck: ReviewDeck
    func makeUIView(context: Context) -> ScrubRail { ScrubRail(deck) }
    func updateUIView(_ view: ScrubRail, context: Context) {
        if deck.active { view.start() } else { view.suspend() }
        _ = deck.selection
        view.setNeedsLayout()
    }
    static func dismantleUIView(_ view: ScrubRail, coordinator: ()) { view.suspend() }
}

/// The scroll view supplies touch physics only. The layers stay in viewport coordinates, so
/// neither the number of days nor the number of events determines the size of the view tree.
final class ScrubRail: UIView, UIScrollViewDelegate {
    let deck: ReviewDeck
    private let scroll = UIScrollView()
    private let haptic = UISelectionFeedbackGenerator()
    private var display: CADisplayLink?
    private let film = LayerPool()
    private let ticks = LayerPool()
    private let badges = LayerPool()
    private let trimLayers = LayerPool()
    private let line = LayerPool()
    private let labels = NSCache<NSString, UIImage>()
    private let tickLabels = NSCache<NSNumber, UIImage>()
    private var cachedZoneTime = -Double.infinity
    private var cachedZoneOffset = 0.0
    private let time = DateFormatter()
    private let hour = DateFormatter()
    private var icons = [String: UIImage]()
    private var hits: [(Double, Timeline.Mark)] = []
    private var handles: [UIView] = []
    private var adjusting: Int?
    private var scaleAtStart = 0.0
    private var filmAnchor = 0.0
    private var positions = [Timeline.Mark]()
    private(set) var visibleMarks = [Timeline.Mark]()
    var tracking: Bool { scroll.isTracking || pinchActive || adjusting != nil }
    private var groupSizes = [Int]()
    private var badgeStep = 0.0
    private var anchor: Timeline.Mark?
    func highlight(_ mark: Timeline.Mark) {
        anchor = mark
        badgeStep = 0
        paint()
    }
    private var lastHaptic = 0.0
    #if JIRIS_METRICS && targetEnvironment(simulator)
        private var trace = DragTrace()
    #endif
    private var pinchActive = false
    private var suppress = false
    private let extent = 1_000_000.0
    private var offset = 0.0
    private var previous = Date.now
    private var lastEvent: String?
    private(set) var version = -1
    private var scale: ScrubScale { ScrubScale(window: deck.window, width: bounds.width) }
    private let orange = UIColor(Iris.orange)
    private let minor = UIColor.white.withAlphaComponent(0.27)
    private let steel = UIColor(white: 0.56, alpha: 1)
    private let railColor = UIColor(white: 0.12, alpha: 1)
    private let activityColor = UIColor.white.withAlphaComponent(0.65)
    private let shade = UIColor.black.withAlphaComponent(0.58)

    init(_ deck: ReviewDeck) {
        self.deck = deck
        super.init(frame: .zero)
        time.timeStyle = .short
        hour.setLocalizedDateFormatFromTemplate("j")
        labels.countLimit = 120
        tickLabels.countLimit = 240
        clipsToBounds = true
        scroll.showsHorizontalScrollIndicator = false
        scroll.accessibilityElementsHidden = true
        scroll.contentInsetAdjustmentBehavior = .never
        scroll.decelerationRate = .fast
        scroll.panGestureRecognizer.maximumNumberOfTouches = 1
        scroll.bounces = false
        scroll.delegate = self
        addSubview(scroll)
        scroll.addGestureRecognizer(UIPinchGestureRecognizer(target: self, action: #selector(pinch)))
        scroll.addGestureRecognizer(UITapGestureRecognizer(target: self, action: #selector(tap)))
        for pool in [film, ticks, badges, trimLayers, line] { layer.addSublayer(pool.root) }
        for i in 0...1 {
            let handle = UIView()
            handle.tag = i
            handle.addGestureRecognizer(UIPanGestureRecognizer(target: self, action: #selector(trim)))
            handle.accessibilityIdentifier = i == 0 ? "review.start" : "review.end"
            addSubview(handle)
            handles.append(handle)
        }
        deck.rail = self
    }

    required init?(coder: NSCoder) { nil }
    override func layoutSubviews() {
        super.layoutSubviews()
        if scroll.bounds.size != bounds.size {
            scroll.frame = bounds
            resetScroll()
        }
        paint()
    }
    func start() {
        guard display == nil else { return }
        deck.rail = self
        let link = CADisplayLink(target: self, selector: #selector(tick))
        link.preferredFrameRateRange = .init(minimum: 30, maximum: 120, preferred: 120)
        link.add(to: .main, forMode: .common)
        display = link
    }
    func suspend() {
        display?.invalidate()
        display = nil
        scroll.stopScrollingAndZooming()
    }
    @objc private func tick() {
        deck.frame()
        #if JIRIS_METRICS && targetEnvironment(simulator)
            if deck.moving, let display {
                trace.sample(display.timestamp, time: deck.position, shown: deck.cover?.image,
                    nearest: deck.nearest(deck.camera, deck.position))
            }
        #endif
        if let i = adjusting, let pan = handles[i].gestureRecognizers?.first as? UIPanGestureRecognizer {
            let x = pan.location(in: self).x
            let edge = max(0, x - bounds.width + 22) - max(0, 22 - x)
            if edge != 0 {
                deck.moved(deck.position.addingTimeInterval(edge * scale.seconds * 0.08))
                adjust(i, x: x)
            }
        }
    }

    func resetScroll() {
        suppress = true
        scroll.stopScrollingAndZooming()
        offset = extent
        scroll.contentSize = CGSize(
            width: extent + bounds.width + max(0, Date.now.timeIntervalSince(deck.position) / scale.seconds),
            height: bounds.height)
        scroll.contentOffset = CGPoint(x: offset, y: 0)
        suppress = false
    }
    func scrollViewWillBeginDragging(_ scrollView: UIScrollView) {
        guard !pinchActive else { return }
        offset = scroll.contentOffset.x
        scroll.contentSize.width =
            offset + bounds.width + max(0, Date.now.timeIntervalSince(deck.position) / scale.seconds)
        previous = deck.position
        haptic.prepare()
        deck.begin()
        #if JIRIS_METRICS && targetEnvironment(simulator)
            Diagnostics.scroll.begin()
        #endif
    }
    func scrollViewDidScroll(_ scrollView: UIScrollView) {
        guard !suppress, !pinchActive, adjusting == nil, deck.moving else { return }
        let delta = scroll.contentOffset.x - offset
        guard delta != 0 else { return }
        offset = scroll.contentOffset.x
        deck.moved(deck.position.addingTimeInterval(delta * scale.seconds))
        let moment = deck.position
        let events = deck.days.marks
        let index = events.lowerBound(moment) - 1
        let event =
            index >= 0 && (events[index].to ?? events[index].from.addingTimeInterval(3)) >= moment
            ? events[index].id : nil
        let hour = !Calendar.current.isDate(previous, equalTo: moment, toGranularity: .hour)
        if (event != nil && event != lastEvent || hour) && CACurrentMediaTime() - lastHaptic > 0.09 {
            lastHaptic = CACurrentMediaTime()
            haptic.selectionChanged()
        }
        previous = moment
        lastEvent = event
    }
    func scrollViewDidEndDragging(_ scrollView: UIScrollView, willDecelerate decelerate: Bool) {
        #if JIRIS_METRICS && targetEnvironment(simulator)
            trace.report("drag")
            Diagnostics.mark("finger lifted")
        #endif
        if !decelerate && !pinchActive { finish() }
    }
    func scrollViewDidEndDecelerating(_ scrollView: UIScrollView) {
        if !pinchActive { finish() }
    }
    private func finish() {
        #if JIRIS_METRICS && targetEnvironment(simulator)
            trace.finish()
            Diagnostics.scroll.end()
            Diagnostics.sample()
        #endif
        deck.settle()
    }
    private var filmHeight: Double { bounds.height < 120 ? 0 : min(78, max(32, (bounds.height - 59) * 0.43)) }
    private var barY: Double { filmHeight + (bounds.height < 120 ? 22 : 29) }
    private var eventSide: Double { bounds.height < 120 ? 48 : min(106, bounds.height - barY - 32) }

    @objc private func pinch(_ gesture: UIPinchGestureRecognizer) {
        switch gesture.state {
        case .began:
            pinchActive = true
            scroll.stopScrollingAndZooming()
            scaleAtStart = deck.window
            // Use the nearest tile center as the local origin. Scaling a fractional
            // stride from the Unix epoch would reshuffle all thumbnails on every frame.
            let interval = max(58, filmHeight * 16 / 9) * scale.seconds
            let time = deck.position.timeIntervalSince1970
            filmAnchor += ((time - filmAnchor) / interval).rounded() * interval
            deck.begin()
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.scroll.begin()
            #endif
        case .changed:
            deck.window = ScrubScale(window: scaleAtStart / gesture.scale, width: bounds.width).window
            deck.moved(deck.position)
        default:
            pinchActive = false
            finish()
        }
    }
    @objc private func tap(_ gesture: UITapGestureRecognizer) {
        let p = gesture.location(in: self)
        if p.y >= barY - 4, let hit = hits.min(by: { abs($0.0 - p.x) < abs($1.0 - p.x) }),
            abs(hit.0 - p.x) <= eventSide / 2 + 5
        {
            deck.jumpEvent(hit.1)
        } else {
            deck.seek(scale.date(p.x, at: deck.position), play: deck.selection == nil)
        }
    }
    @objc private func trim(_ gesture: UIPanGestureRecognizer) {
        guard let i = gesture.view?.tag else { return }
        switch gesture.state {
        case .began:
            adjusting = i
            deck.begin()
        case .changed:
            adjust(i, x: gesture.location(in: self).x)
        default:
            adjusting = nil
            deck.settle()
        }
    }
    private func adjust(_ index: Int, x: Double) {
        guard let selection = deck.selection else { return }
        let value = scale.date(max(0, min(bounds.width, x)), at: deck.position)
        let updated = scale.trim(selection, start: index == 0, to: value, now: .now)
        deck.selection = updated
        let edge = index == 0 ? updated.from : updated.to
        deck.trimTarget = edge
        deck.updatePreview()
        paint()
    }

    func paint() {
        guard bounds.width > 0, bounds.height > 0 else { return }
        CATransaction.begin()
        CATransaction.setDisableActions(true)
        defer { CATransaction.commit() }
        let size = scale
        let date = deck.position
        let end = min(bounds.width, size.x(.now, at: date))
        let height = bounds.height
        let bar = barY
        let tileHeight = filmHeight
        let tileWidth = max(58, tileHeight * 16 / 9)
        let zero = date.timeIntervalSince1970
        let center = bounds.midX
        let step = size.major
        let seconds = size.seconds
        if abs(zero - cachedZoneTime) > 60 {
            cachedZoneTime = zero
            cachedZoneOffset = Double(TimeZone.current.secondsFromGMT(for: date))
        }
        let zone = cachedZoneOffset
        let start = size.date(0, at: date)
        let last = size.date(end, at: date)
        for image in deck.miniatures.allObjects {
            if let near = deck.nearest(image.id, date, retain: true) {
                image.show(near.image)
            } else if image.image == nil, let cached = deck.cachedStill(image.id) {
                image.show(cached)
            }
        }

        if tileHeight > 18 {
            let interval = tileWidth * seconds
            let anchor = filmAnchor - interval / 2
            var t = anchor + floor((start.timeIntervalSince1970 - anchor) / interval) * interval
            let fallback = deck.cachedStill(deck.camera)
            while t < last.timeIntervalSince1970 {
                let x = center + (t - zero) / seconds
                let stamp = Date(timeIntervalSince1970: t + interval / 2)
                let target = min(.now, stamp)
                let near = deck.nearest(deck.camera, target)
                let picture = deck.days.recording(at: target) == false ? nil : (near?.image ?? fallback)
                film.put(x, 0, tileWidth - 2, tileHeight, railColor, picture, radius: 5)
                t += interval
            }
            film.root.masksToBounds = true
            film.root.anchorPoint = .zero
            film.root.bounds = CGRect(x: 0, y: 0, width: end, height: tileHeight)
        }
        film.end()

        let minorStep = step / (step == 60 || step == 120 || step == 1800 || step == 3600 ? 6 : 5)
        let first = Int(floor((start.timeIntervalSince1970 + zone) / minorStep))
        let count = Int((step / minorStep).rounded())
        for index in first...first + Int(deck.window / minorStep) + 2 {
            let t = Double(index) * minorStep - zone
            let x = center + (t - zero) / seconds
            if x > end { break }
            let major = index.isMultiple(of: count)
            if major && x >= 29 && x < bounds.width - 29 && abs(x - center) > 32 {
                let label = tickLabel(for: t)
                ticks.put(x - label.size.width / 2, bar - 21, label.size.width, 16, .clear, label.cgImage)
            }
        }
        ticks.put(0, bar, end, 3, railColor, radius: 1)
        func ranges(_ spans: [Span], color: UIColor, y: Double, height: Double) {
            guard !spans.isEmpty else { return }
            var low = 0
            var high = spans.count
            while low < high {
                let mid = (low + high) >> 1
                if spans[mid].to <= start { low = mid + 1 } else { high = mid }
            }
            var right = -1.0
            var idx = low
            while idx < spans.count {
                let span = spans[idx]
                if span.from > last { break }
                if span.to > start {
                    let x = max(0, size.x(span.from, at: date))
                    let finish = min(end, size.x(span.to, at: date))
                    if finish > right {
                        ticks.put(x, y, max(1, finish - x), height, color, radius: 2)
                        right = max(x + 1, finish)
                    }
                }
                idx += 1
            }
        }
        ranges(deck.days.recorded, color: steel, y: bar, height: 3)
        ranges(deck.days.motion, color: activityColor, y: bar, height: 2)
        for index in first...first + Int(deck.window / minorStep) + 2 {
            let x = center + (Double(index) * minorStep - zone - zero) / seconds
            if x > end { break }
            let major = index.isMultiple(of: count)
            ticks.put(x.rounded(), bar - (major ? 4 : 1), 1, major ? 10 : 5, major ? .white : minor)
        }
        ticks.end()

        hits.removeAll(keepingCapacity: true)
        // Pick representatives independently of viewport position. Starting a new
        // group at the left edge makes every badge change during a dense-day pan.
        let separation = (eventSide + 11) * seconds
        if version != deck.days.version || abs(badgeStep - separation) > separation * 0.05 {
            version = deck.days.version
            badgeStep = separation
            (positions, groupSizes) = deck.days.marks.grouped(spacing: separation, anchor: anchor)
            visibleMarks = deck.days.marks.representatives(counts: groupSizes, anchor: anchor)
        }
        let marks = positions
        var i = marks.lowerBound(start.addingTimeInterval(-eventSide * seconds))
        while i < marks.count, marks[i].from <= last {
            let mark = visibleMarks[i]
            let x = size.x(marks[i].from, at: date)
            let icon = icon(mark.label)
            let side = eventSide
            let y = bar + 10
            let photo = deck.previews.event(mark.id)
            let active = mark.contains(date)
            badges.put(x - 1, bar, 2, 11, .white, radius: 1)
            if active {
                badges.put(x - side / 2 - 2, y - 2, side + 4, side + 4, .white, radius: Iris.radius + 2)
                let caption = label(L.label(mark.label) + "  " + time.string(from: mark.from), width: 174)
                let left = min(max(0, x - 87), max(0, bounds.width - 174))
                badges.put(left, y + side + 4, 174, 16, .clear, caption.cgImage)
            }
            badges.put(x - side / 2, y, side, side, railColor, photo, radius: Iris.radius)
            badges.put(x - side / 2, y + side - 21, 21, 21, .black, icon.cgImage, radius: 10.5)
            if groupSizes[i] > 1 {
                let number = label(groupSizes[i].formatted(), width: 40)
                let width = min(side - 21, max(21, Double(String(groupSizes[i]).count * 8 + 8)))
                badges.put(x + side / 2 - width, y + side - 21, width, 21, .black, radius: 10.5)
                badges.put(x + side / 2 - width / 2 - 20, y + side - 18, 40, 16, .clear, number.cgImage)
            }
            hits.append((x, mark))
            i += 1
        }
        badges.end()
        for handle in handles { handle.isHidden = deck.selection == nil }
        if let range = deck.selection {
            let left = size.x(range.from, at: date)
            let right = size.x(range.to, at: date)
            trimLayers.put(0, 0, max(0, left), height, shade)
            trimLayers.put(right, 0, max(0, bounds.width - right), height, shade)
            for y in [0, height - 1.5] { trimLayers.put(left, y, right - left, 1.5, .white) }
            for i in 0...1 {
                let x = i == 0 ? left : right
                let grip = x + (i == 0 ? -3 : 3)
                trimLayers.put(grip - 4, 0, 8, height, .white, radius: 3)
                trimLayers.put(grip - 1, height / 2 - 11, 2, 22, .black, radius: 1)
                handles[i].frame = CGRect(x: i == 0 ? left - 44 : right, y: 0, width: 44, height: height)
            }
        }
        trimLayers.end()
        line.put(center - 2.5, 0, 5, bar + 9, shade, radius: 2)
        line.put(center - 1.5, 0, 3, bar + 9, orange, radius: 1.5)
        line.put(center - 5, 0, 10, 6, orange, radius: 3)
        line.end()
    }

    private func tickLabel(for epochSeconds: Double) -> UIImage {
        let key = NSNumber(value: Int64(epochSeconds.rounded()))
        if let cached = tickLabels.object(forKey: key) { return cached }
        let stamp = Date(timeIntervalSince1970: epochSeconds)
        let text = (Calendar.current.component(.minute, from: stamp) == 0 ? hour : time).string(from: stamp)
        let rendered = label(text)
        tickLabels.setObject(rendered, forKey: key)
        return rendered
    }

    private func label(_ text: String, width: CGFloat = 68) -> UIImage {
        if let cached = labels.object(forKey: text as NSString) { return cached }
        let image = UIGraphicsImageRenderer(size: CGSize(width: width, height: 16)).image { _ in
            let font = UIFont.monospacedDigitSystemFont(ofSize: 12, weight: .medium)
            let style = NSMutableParagraphStyle()
            style.alignment = .center
            text.draw(
                in: CGRect(x: 0, y: 0, width: width, height: 16),
                withAttributes: [.font: font, .foregroundColor: UIColor(white: 0.76, alpha: 1), .paragraphStyle: style])
        }
        labels.setObject(image, forKey: text as NSString)
        return image
    }

    private func icon(_ word: String) -> UIImage {
        let symbol: String
        let color = UIColor.white
        switch word {
        case "person":
            symbol = "figure.walk"
        case "car", "bus", "truck", "motorcycle", "bicycle":
            symbol = "car.fill"
        case "dog", "cat", "bird", "horse", "sheep", "cow", "bear":
            symbol = "pawprint.fill"
        case "package":
            symbol = "shippingbox.fill"
        default:
            symbol = "waveform"
        }
        if let image = icons[symbol] { return image }
        let image = UIGraphicsImageRenderer(size: CGSize(width: 26, height: 26)).image { context in
            color.withAlphaComponent(0.19).setFill()
            context.cgContext.fillEllipse(in: CGRect(x: 0, y: 0, width: 26, height: 26))
            if let glyph = UIImage(
                systemName: symbol, withConfiguration: UIImage.SymbolConfiguration(pointSize: 13, weight: .bold))
            {
                let size = glyph.size
                glyph.withTintColor(color).draw(at: CGPoint(x: 13 - size.width / 2, y: 13 - size.height / 2))
            }
        }
        icons[symbol] = image
        return image
    }
}

@MainActor private final class LayerPool {
    let root = CALayer()
    private var layers = [CALayer]()
    private var count = 0

    func put(
        _ x: Double, _ y: Double, _ w: Double, _ h: Double, _ color: UIColor,
        _ image: CGImage? = nil, radius: Double = 0
    ) {
        guard w > 0, h > 0 else { return }
        if count == layers.count {
            let item = CALayer()
            item.contentsGravity = .resizeAspectFill
            item.masksToBounds = true
            root.addSublayer(item)
            layers.append(item)
        }
        let item = layers[count]
        item.isHidden = false
        item.frame = CGRect(x: x, y: y, width: w, height: h)
        item.cornerRadius = radius
        item.backgroundColor = color.cgColor
        if (item.contents as AnyObject?) !== image { item.contents = image }
        count += 1
    }
    func end() {
        for i in count..<layers.count where !layers[i].isHidden {
            layers[i].isHidden = true
            layers[i].contents = nil
        }
        count = 0
    }
}

/// Keep an inexpensive overview independent of the engine's full-size strip
/// blocks. Crossing into the next block must not evict the day under the finger.
@MainActor final class ScrubPreviews {
    private struct Page: Hashable {
        enum Kind { case start, drag, window, day }
        let camera: String
        let kind: Kind
    }
    private struct ActiveFetch {
        let id: UUID
        let task: URLSessionDataTask
        let usesSlot: Bool
    }
    private typealias Sample = (image: CGImage, time: Date)
    // Unified sorted per-camera sample cache so panning left and back right
    // never discards frames we already downloaded.
    private var samples: [String: [Sample]] = [:]
    private var fetches: [Page: ActiveFetch] = [:]
    private var latestFetchID: [Page: UUID] = [:]
    private var centers: [Page: (at: Date, span: Double, pixels: Int)] = [:]
    private var eventTasks: [String: Task<Void, Never>] = [:]
    private let pictures = NSCache<NSString, UIImage>()
    private let decodeQueue = DispatchQueue(
        label: "JIris.scrub.decode", qos: .userInitiated, attributes: .concurrent)
    private(set) var revision = 0
    private(set) var first = true
    private(set) var stripRequestsStarted = 0
    private var retry: [String: Date] = [:]
    private let maxSamplesPerCamera = 280

    init() { pictures.countLimit = 60 }

    func clear() {
        cancelAllFetches(clearCenters: true)
        latestFetchID.removeAll()
        eventTasks.values.forEach { $0.cancel() }
        eventTasks.removeAll()
        centers.removeAll()
        samples.removeAll()
        pictures.removeAllObjects()
        retry.removeAll()
        first = true
    }

    /// Cancels in-flight background preview and event thumbnail fetches while
    /// keeping already-decoded pictures so an urgent video request gets the full link.
    func pauseBackground() {
        for (key, fetch) in fetches where !(first && key.kind == .start) {
            fetch.task.cancel()
            fetches.removeValue(forKey: key)
            latestFetchID[key] = nil
            if fetch.usesSlot { StreamPriority.shared.releaseStripSlot() }
            if key.kind != .day { centers[key] = nil }
        }
        eventTasks.values.forEach { $0.cancel() }
        eventTasks.removeAll()
    }

    /// Cancels non-drag background work (event badges, secondary cameras, day overview)
    /// when a scrub gesture begins so live drag frames get 100% of a slow link.
    func focusOnScrub(camera: String) {
        for (key, fetch) in fetches where !(key.camera == camera && (key.kind == .drag || key.kind == .start)) {
            fetch.task.cancel()
            fetches.removeValue(forKey: key)
            latestFetchID[key] = nil
            if fetch.usesSlot { StreamPriority.shared.releaseStripSlot() }
            if key.kind != .day { centers[key] = nil }
        }
        eventTasks.values.forEach { $0.cancel() }
        eventTasks.removeAll()
    }

    private func cancelAllFetches(clearCenters: Bool) {
        let active = fetches
        fetches.removeAll()
        for (key, fetch) in active {
            fetch.task.cancel()
            latestFetchID[key] = nil
            if fetch.usesSlot { StreamPriority.shared.releaseStripSlot() }
            if clearCenters { centers[key] = nil }
        }
    }

    func event(_ id: String) -> CGImage? { pictures.object(forKey: id as NSString)?.cgImage }

    func loadEvents(_ api: API, marks: [Timeline.Mark], at time: Date, window: Double) {
        guard !StreamPriority.shared.videoUrgent else { return }
        let constrained = LinkQuality.shared.isConstrained
        let limit = constrained ? 1 : 3
        // On slow links only load badges currently visible on screen; never fetch
        // off-screen event thumbnails while the user is scrubbing or watching.
        let reach = constrained ? window * 0.55 : window * 0.6 + 3600
        let maxInspect = constrained ? 10 : 20
        var right = marks.lowerBound(time)
        var left = right - 1
        for _ in 0..<maxInspect {
            guard eventTasks.count < limit else { break }
            let before = left >= 0 ? time.timeIntervalSince(marks[left].from) : Double.infinity
            let after = right < marks.count ? marks[right].from.timeIntervalSince(time) : Double.infinity
            guard min(before, after) <= reach else { break }
            let mark = marks[before < after ? left : right]
            if before < after { left -= 1 } else { right += 1 }
            let id = mark.id
            guard id.isIdentifier, event(id) == nil, eventTasks[id] == nil,
                retry[id, default: .distantPast] <= .now else { continue }
            // Reuse already-decoded event cards in memory with zero network traffic.
            if let cached = Frames.cachedEventMemory(token: api.token, id: id, style: .outline, minPixels: 240) {
                let cropped = Self.cropPicture(cached)
                pictures.setObject(cropped, forKey: id as NSString)
                revision &+= 1
                continue
            }
            eventTasks[id] = Task { [weak self] in
                let image = await Self.eventCrop(api, id: id, label: mark.label)
                guard let self, !Task.isCancelled else { return }
                self.eventTasks[id] = nil
                if let image {
                    self.pictures.setObject(image, forKey: id as NSString)
                    self.revision &+= 1
                } else {
                    self.retry = self.retry.filter { $0.value > .now }
                    self.retry[id] = Date.now.addingTimeInterval(60)
                }
            }
        }
    }

    private nonisolated static func cropPicture(_ picture: DetectionPicture) -> UIImage {
        let image = picture.image
        guard let region = picture.preview else { return UIImage(cgImage: image) }
        let pixels = region.applying(CGAffineTransform(scaleX: CGFloat(image.width), y: CGFloat(image.height)))
        return UIImage(cgImage: image.cropping(to: pixels.integral) ?? image)
    }

    @concurrent private static func eventCrop(_ api: API, id: String, label: String) async -> UIImage? {
        guard let picture = try? await Frames.event(
            api, id: id, label: label, points: 72, scale: 3, showTag: false, background: true
        ) else { return nil }
        return cropPicture(picture)
    }

    func nearest(_ camera: String, _ time: Date) -> (image: CGImage, time: Date)? {
        guard let list = samples[camera], !list.isEmpty else { return nil }
        var low = 0
        var high = list.count
        while low < high {
            let i = (low + high) >> 1
            if list[i].time < time { low = i + 1 } else { high = i }
        }
        if low == 0 { return list[0] }
        if low == list.count { return list[list.count - 1] }
        let before = abs(list[low - 1].time.timeIntervalSince(time))
        let after = abs(list[low].time.timeIntervalSince(time))
        return before <= after ? list[low - 1] : list[low]
    }

    func retain(_ cameras: Set<String>) {
        for key in Array(centers.keys) where !cameras.contains(key.camera) {
            if let fetch = fetches.removeValue(forKey: key) {
                fetch.task.cancel()
                if fetch.usesSlot { StreamPriority.shared.releaseStripSlot() }
            }
            latestFetchID[key] = nil
            centers[key] = nil
        }
        for camera in Array(samples.keys) where !cameras.contains(camera) {
            samples.removeValue(forKey: camera)
        }
    }

    /// Streams a compact viewport pass while the user is actively dragging into an
    /// uncached or sparse part of the timeline so scrub previews update live instead
    /// of staying frozen until the finger lifts.
    func prepareWhileScrubbing(
        _ api: API, camera: String, time: Date, window: Double, direction: Double, recorded: Bool?
    ) {
        guard camera.isIdentifier, recorded != false else { return }
        let desiredGap = max(12.0, window / 18.0)
        if let near = nearest(camera, time), abs(near.time.timeIntervalSince(time)) <= desiredGap {
            return
        }
        let constrained = LinkQuality.shared.isConstrained
        let key = Page(camera: camera, kind: .drag)
        let center = time.addingTimeInterval(direction * window * 0.15)
        // Avoid re-requesting a region we already requested (whether still in flight
        // or just completed, e.g. across a recording gap with no frames).
        if let old = centers[key], abs(old.at.timeIntervalSince(center)) < window * 0.35,
            abs(old.span - window * 1.1) < window * 0.4
        {
            return
        }
        let span = max(24.0, window * 1.1)
        let frames = constrained ? 10.0 : 18.0
        let step = min(3600, max(2, Int(ceil(span / frames))))
        let pixels = constrained ? 240 : 320
        let requestWidth = constrained ? 240 : 0
        startFetch(
            api, key: key, primary: true, center: center, span: span, step: step,
            pixels: pixels, requestWidth: requestWidth, isInteractive: true)
    }

    func prepare(_ api: API, camera: String, primary: Bool, time: Date, window: Double, direction: Double) {
        let constrained = LinkQuality.shared.isConstrained
        // Only ask the server to downscale strip JPEGs on slow links; fast LAN streams
        // the pre-encoded 480px strip directly from disk with zero server CPU work.
        let requestWidth = constrained ? 240 : 0
        let pixels = primary ? (constrained ? 240 : 320) : 128

        if first {
            // Cold start: load 10 compact JPEGs covering the visible viewport so the
            // film rail fills fast with tight coverage.
            guard primary else { return }
            let half = window * 0.55
            let to = min(Date.now, time.addingTimeInterval(half))
            let from = max(to.addingTimeInterval(-window * 1.1), time.addingTimeInterval(-half))
            let span = max(12, to.timeIntervalSince(from))
            let step = min(3600, max(2, Int(ceil(span / 10.0))))
            startFetch(
                api, key: Page(camera: camera, kind: .start), primary: true,
                center: time, span: span, step: step, pixels: pixels, requestWidth: requestWidth,
                from: from, to: to, isInteractive: true)
            return
        }

        guard !StreamPriority.shared.videoUrgent else { return }

        if primary {
            let limit = constrained ? 24.0 : 48.0
            let step = max(2, Int(ceil(window / limit)))
            startFetch(
                api, key: Page(camera: camera, kind: .window), primary: true,
                center: time.addingTimeInterval(direction * window * 0.15),
                span: 1.4 * window, step: step, pixels: pixels, requestWidth: requestWidth)
            let end = min(Date.now, time.addingTimeInterval(43200))
            startFetch(
                api, key: Page(camera: camera, kind: .day), primary: true,
                center: end.addingTimeInterval(-43200), span: 86400,
                step: constrained ? 2400 : 1200, pixels: 240, requestWidth: requestWidth)
        } else if constrained {
            // On a slow link, keep secondary cameras compact (4 pictures at width=240, ~20 KB).
            let span = min(window, 600.0)
            let step = max(60, Int(ceil(span / 4.0)))
            startFetch(
                api, key: Page(camera: camera, kind: .window), primary: false,
                center: time, span: span, step: step, pixels: pixels, requestWidth: requestWidth)
        } else {
            let step = max(2, Int(ceil(window / 24.0)))
            startFetch(
                api, key: Page(camera: camera, kind: .window), primary: false,
                center: time.addingTimeInterval(direction * window * 0.15),
                span: 1.4 * window, step: step, pixels: pixels, requestWidth: requestWidth)
            let end = min(Date.now, time.addingTimeInterval(43200))
            startFetch(
                api, key: Page(camera: camera, kind: .day), primary: false,
                center: end.addingTimeInterval(-43200), span: 86400, step: 2400,
                pixels: pixels, requestWidth: requestWidth)
        }
    }

    private func startFetch(
        _ api: API, key: Page, primary: Bool, center: Date, span: Double, step: Int,
        pixels: Int, requestWidth: Int,
        from explicitFrom: Date? = nil, to explicitTo: Date? = nil,
        isInteractive: Bool = false
    ) {
        if let old = centers[key], old.pixels >= pixels,
            abs(old.at.timeIntervalSince(center)) < span * 0.25,
            abs(old.span - span) < span * 0.3
        {
            return
        }
        if !isInteractive {
            guard !StreamPriority.shared.videoUrgent else { return }
        }
        let to = explicitTo ?? min(Date.now, center.addingTimeInterval(span / 2))
        let from = explicitFrom ?? max(to.addingTimeInterval(-span), center.addingTimeInterval(-span / 2))
        guard to.timeIntervalSince(from) >= 1, key.camera.isIdentifier else { return }

        var usesSlot = false
        if !isInteractive {
            if let oldFetch = fetches.removeValue(forKey: key) {
                oldFetch.task.cancel()
                if oldFetch.usesSlot { StreamPriority.shared.releaseStripSlot() }
            }
            guard StreamPriority.shared.acquireStripSlot() else { return }
            usesSlot = true
        } else if let oldFetch = fetches.removeValue(forKey: key) {
            oldFetch.task.cancel()
            if oldFetch.usesSlot { StreamPriority.shared.releaseStripSlot() }
        }

        var query = Span(from: from, to: to).query + [URLQueryItem(name: "every", value: String(step))]
        if requestWidth > 0 {
            query.append(.init(name: "width", value: String(requestWidth)))
        }
        guard let request = try? api.request(api.url("cameras/\(key.camera)/recording/strip", query)) else {
            if usesSlot { StreamPriority.shared.releaseStripSlot() }
            return
        }

        centers[key] = (center, span, pixels)
        let fetchID = UUID()
        latestFetchID[key] = fetchID

        final class StreamState: @unchecked Sendable {
            let lock = Mutex<Bool>(false)
            let sentAt = CFAbsoluteTimeGetCurrent()
            var responseAt: Double?
            var statusCode = 0
            var parser = StreamParser()
            var totalBytes = 0
            var emitted = 0
        }

        let state = StreamState()
        let priority = isInteractive ? URLSessionTask.highPriority : URLSessionTask.lowPriority
        let camera = key.camera
        let kind = key.kind
        let focusTime = center
        let limit = maxSamplesPerCamera

        let task = api.streamTask(
            request,
            priority: priority,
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
                    state.totalBytes += chunk.count
                    var found: [(Int64, Data)] = []
                    _ = try? state.parser.feed(chunk) { record in
                        guard record.kind == StreamRecordKind.jpeg.rawValue, state.emitted < 160 else { return }
                        state.emitted += 1
                        found.append((record.timestampUs, Data(record.payload)))
                    }
                    return found
                }
                guard !batch.isEmpty else { return }
                self.decodeQueue.async { [weak self] in
                    let decoded = batch.compactMap { (ts, jpeg) -> Sample? in
                        guard let cg = Self.decodeThumbnail(jpeg, pixels: pixels) else { return nil }
                        return (cg, Date(timeIntervalSince1970: Double(ts) / 1e6))
                    }
                    guard !decoded.isEmpty else { return }
                    Task { @MainActor [weak self] in
                        guard let self, self.latestFetchID[key] == fetchID else { return }
                        let wasEmptyForPrimary = primary && (self.samples[camera]?.isEmpty ?? true)
                        var existing = self.samples[camera] ?? []
                        Self.mergeSamples(decoded, into: &existing, focus: focusTime, limit: limit)
                        self.samples[camera] = existing
                        #if JIRIS_METRICS && targetEnvironment(simulator)
                            if wasEmptyForPrimary {
                                Diagnostics.mark("first scrub previews")
                            }
                        #endif
                        self.revision &+= 1
                    }
                }
            },
            onComplete: { [weak self] error in
                guard let self else { return }
                let now = CFAbsoluteTimeGetCurrent()
                let (ok, totalBytes, respAt): (Bool, Int, Double?) = state.lock.withLock { _ in
                    let good = error == nil && state.statusCode == 200
                    return (good, state.totalBytes, state.responseAt)
                }
                if ok, let respAt, totalBytes >= 24_000 {
                    LinkQuality.shared.recordThroughput(bytes: totalBytes, elapsed: now - respAt, now: now)
                }
                Task { @MainActor [weak self] in
                    guard let self, let active = self.fetches[key], active.id == fetchID else { return }
                    self.fetches.removeValue(forKey: key)
                    if active.usesSlot { StreamPriority.shared.releaseStripSlot() }
                    if !ok {
                        self.centers[key] = nil
                    }
                    if self.first && primary && kind == .start {
                        self.first = false
                    }
                }
            }
        )
        fetches[key] = ActiveFetch(id: fetchID, task: task, usesSlot: usesSlot)
        stripRequestsStarted &+= 1
        task.resume()
    }

    private static func mergeSamples(
        _ incoming: [Sample], into existing: inout [Sample], focus: Date, limit: Int
    ) {
        for sample in incoming {
            if let last = existing.last, last.time <= sample.time {
                if last.time == sample.time {
                    existing[existing.count - 1] = sample
                } else {
                    existing.append(sample)
                }
            } else {
                var low = 0
                var high = existing.count
                while low < high {
                    let mid = (low + high) >> 1
                    if existing[mid].time < sample.time { low = mid + 1 } else { high = mid }
                }
                if low < existing.count && existing[low].time == sample.time {
                    existing[low] = sample
                } else {
                    existing.insert(sample, at: low)
                }
            }
        }
        // Trim only from whichever end is farthest from the current scrub position so
        // nearby frames stay resident across back-and-forth dragging.
        while existing.count > limit {
            let firstDist = abs(existing[0].time.timeIntervalSince(focus))
            let lastDist = abs(existing[existing.count - 1].time.timeIntervalSince(focus))
            if firstDist >= lastDist {
                existing.removeFirst()
            } else {
                existing.removeLast()
            }
        }
    }

    private nonisolated static func decodeThumbnail(_ data: Data, pixels: Int) -> CGImage? {
        let options: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceShouldCacheImmediately: true,
            kCGImageSourceThumbnailMaxPixelSize: pixels,
        ]
        guard let source = CGImageSourceCreateWithData(data as CFData, nil) else { return nil }
        return CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary)
    }
}

#if JIRIS_METRICS && targetEnvironment(simulator)
    /// Compare the assigned preview with the closest decoded sample available
    /// at the display callback. Source spacing and UI delay are separate.
    @MainActor private struct DragTrace {
        var frames = 0, late = 0, over33 = 0, lag = 0, empty = 0, held = 0, distant = 0
        var previous = 0.0, worst = 0.0, changed = 0.0
        var mismatch: Double?
        var lastImage: CGImage?
        var lastTime: Date?

        mutating func sample(_ now: Double, time: Date, shown: CGImage?, nearest: ReviewDeck.Preview?) {
            defer { previous = now }
            if previous > 0 {
                let ms = 1000 * (now - previous)
                frames += 1
                worst = max(worst, ms)
                if ms > 16.7 { late += 1 }
                if ms > 33 { over33 += 1 }
            }
            guard let nearest else { empty += 1; return }
            if nearest.image !== shown {
                if let mismatch { if now - mismatch > 0.1 { lag += 1 } } else { mismatch = now }
            } else { mismatch = nil }
            if abs(nearest.time.timeIntervalSince(time)) > 0.1 { distant += 1 }
            if lastImage !== shown || time == lastTime { changed = now }
            else if now - changed > 0.1 { held += 1 }
            lastImage = shown
            lastTime = time
        }
        func report(_ phase: String) {
            Diagnostics.mark("\(phase) frames \(frames) late \(late) over33 \(over33) worstUs \(Int(worst * 1000)) lag \(lag) empty \(empty) held \(held) distant \(distant)")
        }

        mutating func finish() {
            report("scrub")
            self = DragTrace()
        }
    }
#endif
