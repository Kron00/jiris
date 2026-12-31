import SwiftUI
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

extension Array where Element == Timeline.Mark {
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
    private let time = DateFormatter()
    private var icons = [String: UIImage]()
    private var hits: [(Double, Timeline.Mark)] = []
    private var handles: [UIView] = []
    private var adjusting: Int?
    private var scaleAtStart = 0.0
    private var filmAnchor = 0.0
    private var visibleMarks = [Timeline.Mark]()
    private var badgeStep = 0.0
    private var lastHaptic = 0.0
    private var pinchActive = false
    private var suppress = false
    private let extent = 1_000_000.0
    private var offset = 0.0
    private var previous = Date.now
    private var lastEvent: String?
    private(set) var version = -1
    private var scale: ScrubScale { ScrubScale(window: deck.window, width: bounds.width) }
    private let orange = UIColor(Iris.accent)
    private let minor = UIColor.white.withAlphaComponent(0.27)
    private let steel = UIColor(red: 0.39, green: 0.49, blue: 0.56, alpha: 1)
    private let railColor = UIColor(white: 0.12, alpha: 1)
    private let activityColor = UIColor.white.withAlphaComponent(0.65)
    private let shade = UIColor.black.withAlphaComponent(0.58)

    init(_ deck: ReviewDeck) {
        self.deck = deck
        super.init(frame: .zero)
        time.dateFormat = "HH:mm"
        labels.countLimit = 120
        clipsToBounds = true
        scroll.showsHorizontalScrollIndicator = false
        scroll.accessibilityElementsHidden = true
        scroll.contentInsetAdjustmentBehavior = .never
        scroll.decelerationRate = .normal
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
        if !decelerate && !pinchActive { finish() }
    }
    func scrollViewDidEndDecelerating(_ scrollView: UIScrollView) {
        if !pinchActive { finish() }
    }
    private func finish() {
        #if JIRIS_METRICS && targetEnvironment(simulator)
            Diagnostics.scroll.end()
            Diagnostics.sample()
        #endif
        deck.settle()
    }
    @objc private func pinch(_ gesture: UIPinchGestureRecognizer) {
        switch gesture.state {
        case .began:
            pinchActive = true
            scroll.stopScrollingAndZooming()
            scaleAtStart = deck.window
            // Use the nearest tile center as the local origin. Scaling a fractional
            // stride from the Unix epoch would reshuffle all thumbnails on every frame.
            let interval = max(58, (bounds.height - 86) * 16 / 9) * scale.seconds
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
        if p.y > bounds.height - 53, let hit = hits.min(by: { abs($0.0 - p.x) < abs($1.0 - p.x) }),
            abs(hit.0 - p.x) < 24
        {
            deck.seek(hit.1.from, play: deck.selection == nil)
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
        let bar = height - 40
        let tileHeight = bar - 46
        let tileWidth = max(58, tileHeight * 16 / 9)
        let zero = date.timeIntervalSince1970
        let center = bounds.midX
        let step = size.major
        let seconds = size.seconds
        let zone = Double(TimeZone.current.secondsFromGMT(for: date))
        let start = size.date(0, at: date)
        let last = size.date(end, at: date)
        for image in deck.miniatures.allObjects {
            if let near = deck.nearest(image.id, date, retain: true) { image.show(near.image) }
        }

        if tileHeight > 18 {
            let interval = tileWidth * seconds
            let anchor = filmAnchor - interval / 2
            var t = anchor + floor((start.timeIntervalSince1970 - anchor) / interval) * interval
            while t < last.timeIntervalSince1970 {
                let x = center + (t - zero) / seconds
                let stamp = Date(timeIntervalSince1970: t + interval / 2)
                let target = min(.now, stamp)
                let near = deck.nearest(deck.camera, target)
                let picture = near.flatMap {
                    abs($0.time.timeIntervalSince(target)) < max(interval, 4) ? $0.image : nil
                }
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
            let length = major ? 11.0 : 5.0
            ticks.put(x.rounded(), bar - 6 - length, 1, length, major ? .lightGray : minor)
            if major && x >= 20 && x < bounds.width - 20 && abs(x - center) > 21 {
                let text = time.string(from: Date(timeIntervalSince1970: t))
                let label = label(text)
                ticks.put(x - label.size.width / 2, bar - 37, label.size.width, 16, .clear, label.cgImage)
            }
        }
        ticks.put(0, bar, end, 6, railColor, radius: 3)
        func ranges(_ spans: [Span], color: UIColor, y: Double, height: Double) {
            var right = -1.0
            for span in spans where span.to > start && span.from <= last {
                let x = max(0, size.x(span.from, at: date))
                let finish = min(end, size.x(span.to, at: date))
                guard finish > right else { continue }
                ticks.put(x, y, max(1, finish - x), height, color, radius: 2)
                right = max(x + 1, finish)
            }
        }
        ranges(deck.days.recorded, color: steel, y: bar, height: 6)
        ranges(deck.days.motion, color: activityColor, y: bar, height: 2)
        ticks.end()

        hits.removeAll(keepingCapacity: true)
        // Pick representatives independently of viewport position. Starting a new
        // group at the left edge makes every badge change during a dense-day pan.
        if version != deck.days.version || abs(badgeStep - seconds) > seconds * 0.10 {
            version = deck.days.version
            badgeStep = seconds
            visibleMarks.removeAll(keepingCapacity: true)
            let all = deck.days.marks
            var index = 0
            while index < all.count {
                let mark = all[index]
                visibleMarks.append(mark)
                index = max(index + 1, all.lowerBound(mark.from.addingTimeInterval(40 * seconds)))
            }
        }
        let marks = visibleMarks
        var i = marks.lowerBound(start.addingTimeInterval(-15 * seconds))
        while i < marks.count, marks[i].from <= last {
            let mark = marks[i]
            let x = size.x(mark.from, at: date)
            let icon = icon(mark.label)
            badges.put(x - 1.5, bar - 1, 3, 10, .white, radius: 1)
            badges.put(x - 13, bar + 12, 26, 26, .clear, icon.cgImage)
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
            for y in [0, height - 3] { trimLayers.put(left, y, right - left, 3, orange) }
            for i in 0...1 {
                let x = i == 0 ? left : right
                let grip = x + (i == 0 ? -7 : 7)
                trimLayers.put(grip - 8, 0, 16, height, orange, radius: 5)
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

    private func label(_ text: String) -> UIImage {
        if let cached = labels.object(forKey: text as NSString) { return cached }
        let image = UIGraphicsImageRenderer(size: CGSize(width: 42, height: 16)).image { _ in
            let font = UIFont.monospacedDigitSystemFont(ofSize: 12, weight: .medium)
            let style = NSMutableParagraphStyle()
            style.alignment = .center
            text.draw(
                in: CGRect(x: 0, y: 0, width: 42, height: 16),
                withAttributes: [.font: font, .foregroundColor: UIColor(white: 0.76, alpha: 1), .paragraphStyle: style])
        }
        labels.setObject(image, forKey: text as NSString)
        return image
    }

    private func icon(_ word: String) -> UIImage {
        let symbol: String
        let color: UIColor
        switch word {
        case "person":
            symbol = "figure.walk"
            color = orange
        case "car", "bus", "truck", "motorcycle", "bicycle":
            symbol = "car.fill"
            color = .systemTeal
        case "dog", "cat", "bird", "horse", "sheep", "cow", "bear":
            symbol = "pawprint.fill"
            color = .systemPurple
        case "package":
            symbol = "shippingbox.fill"
            color = .systemYellow
        default:
            symbol = "waveform"
            color = .lightGray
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
