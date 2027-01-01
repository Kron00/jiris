import CoreGraphics
import CoreText
import Foundation
import ImageIO

/// Top-left origin in the orientation of the returned JPEG. Never infer this from the event.
struct DetectionBox: Equatable, Sendable {
    let bounds: CGRect

    init?(_ header: String?) {
        guard let header, header.utf8.count <= 256 else { return nil }
        let parts = header.split(separator: ",", omittingEmptySubsequences: false)
        guard parts.count == 4 else { return nil }
        let numbers = parts.compactMap { Double($0.trimmingCharacters(in: .whitespaces)) }
        guard numbers.count == 4, numbers.allSatisfy(\.isFinite) else { return nil }
        let x = max(0, min(1, numbers[0]))
        let y = max(0, min(1, numbers[1]))
        let width = min(1 - x, numbers[2])
        let height = min(1 - y, numbers[3])
        guard width > 0, height > 0, x + width > x, y + height > y else { return nil }
        bounds = CGRect(x: x, y: y, width: width, height: height)
    }

    func pixels(in size: CGSize) -> CGRect {
        bounds.applying(CGAffineTransform(scaleX: size.width, y: size.height))
    }

    /// Timeline crops keep the entire highlight in view.
    func preview(in size: CGSize, including tag: CGRect = .null) -> CGRect {
        let frame = CGRect(origin: .zero, size: size)
        let focus = pixels(in: size).union(tag).intersection(frame)
        let short = min(size.width, size.height)
        let side = max(160, short * 0.50, max(focus.width, focus.height) * 1.28)
        let width = min(size.width, side)
        let height = min(size.height, side)
        let x = max(0, min(size.width - width, focus.midX - width / 2))
        let y = max(0, min(size.height - height, focus.midY - height / 2))
        return CGRect(x: x / size.width, y: y / size.height, width: width / size.width, height: height / size.height)
    }

    /// Only the small notification tile is clipped. Keep the full JPEG for a long press.
    func notificationPreview(in size: CGSize, person: Bool) -> CGRect {
        let subject = pixels(in: size)
        // Leave room on both sides. For a standing person, frame the upper body with
        // a little headroom. Keep at least a 3x tile's worth of source pixels.
        let side = min(size.width, size.height,
            ceil(max(120, subject.width * 1.28, subject.height * (person ? 0.78 : 1.28))))
        let centered = subject.midY - side / 2
        let top = person ? min(centered, subject.minY - side * 0.14) : centered
        let x = min(size.width - side, max(0, (subject.midX - side / 2).rounded()))
        let y = min(size.height - side, max(0, top.rounded()))
        return CGRect(x: x / size.width, y: y / size.height, width: side / size.width, height: side / size.height)
    }
}

extension L {
    static func boxLabel(_ word: String) -> String {
        let label = labels.contains(word) ? word : "other"
        return String(localized: String.LocalizationValue("box." + label))
    }

    static func highlighted(_ label: String, camera: String) -> String {
        String(format: String(localized: "box.accessibility"), label, camera)
    }
}

/// The bitmap already includes the mark. A late network reply or a subsequent event edit
/// cannot apply its coordinates to a different still, a recording or a camera preview.
struct DetectionPicture: Sendable {
    enum Style: Hashable, Sendable { case tagged, outline, notification }

    let image: CGImage
    let label: String?
    let preview: CGRect?
    var boxBounds: CGRect?

    static func decode(
        _ source: CGImageSource, response: HTTPURLResponse, word: String?, maxPixels: Int, displayWidth: CGFloat,
        style: Style = .tagged
    ) -> Self? {
        decode(
            source, boxHeader: response.value(forHTTPHeaderField: "Jiris-Box"), word: word,
            maxPixels: maxPixels, displayWidth: displayWidth, style: style)
    }

    static func decode(
        _ source: CGImageSource, boxHeader: String?, word: String?, maxPixels: Int, displayWidth: CGFloat,
        style: Style
    ) -> Self? {
        let options: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceShouldCacheImmediately: true,
            kCGImageSourceThumbnailMaxPixelSize: max(1, maxPixels),
        ]
        guard let image = CGImageSourceCreateThumbnailAtIndex(source, 0, options as CFDictionary) else {
            return nil
        }
        guard let word, word != "motion",
            let box = DetectionBox(boxHeader),
            let result = draw(image, box: box, word: word, displayWidth: displayWidth, style: style)
        else { return Self(image: image, label: nil, preview: nil) }
        return result
    }

    private static func draw(
        _ image: CGImage, box: DetectionBox, word: String, displayWidth: CGFloat, style: Style
    ) -> Self? {
        let size = CGSize(width: image.width, height: image.height)
        guard min(size.width, size.height) >= 48,
            let context = CGContext(
                data: nil, width: image.width, height: image.height, bitsPerComponent: 8, bytesPerRow: 0,
                space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue)
        else { return nil }

        let frame = CGRect(origin: .zero, size: size)
        context.draw(image, in: frame)
        let label = L.boxLabel(word)
        let scale = max(0.5, size.width / min(350, max(120, displayWidth)))
        let orange = CGColor(red: 1, green: 0.46, blue: 0.16, alpha: 1)
        let rect = box.pixels(in: size)
        context.saveGState()
        context.translateBy(x: 0, y: size.height)
        context.scaleBy(x: 1, y: -1)
        if style == .notification {
            let crop = box.notificationPreview(in: size, person: word == "person")
            // Aim for one point in the tile, capped at the expanded photo's line weight.
            let stroke = max(1, min(crop.width * size.width / 40, scale * 1.6).rounded())
            let inset = stroke / 2
            let outline = rect.insetBy(dx: -inset, dy: -inset).integral.insetBy(dx: inset, dy: inset)
            let radius = min(stroke * 1.5, min(outline.width, outline.height) / 2)
            let path = CGPath(roundedRect: outline, cornerWidth: radius, cornerHeight: radius, transform: nil)
            context.addPath(path)
            context.setStrokeColor(CGColor(gray: 0, alpha: 0.35))
            context.setLineWidth(stroke + 2)
            context.strokePath()
            context.addPath(path)
            context.setStrokeColor(orange)
            context.setLineWidth(stroke)
            context.strokePath()
            guard let marked = context.makeImage() else { return nil }
            return Self(image: marked, label: label, preview: crop, boxBounds: box.bounds)
        }
        let showTag = style == .tagged && displayWidth >= 200
        let stroke = max(2, scale * (showTag && displayWidth >= 220 ? 2.4 : 1.6))
        context.setLineJoin(.round)
        context.setStrokeColor(CGColor(gray: 0, alpha: 0.68))
        context.stroke(rect, width: stroke * 1.6)
        context.setStrokeColor(orange)
        context.stroke(rect, width: stroke)
        // Keep the accessible label even when a tag would obscure the subject.
        if !showTag {
            context.restoreGState()
            guard let marked = context.makeImage() else { return nil }
            return Self(image: marked, label: label, preview: box.preview(in: size, including: rect), boxBounds: box.bounds)
        }

        let fontSize = min(size.height / 7, scale * (displayWidth < 220 ? 9 : 12))
        guard let font = CTFontCreateUIFontForLanguage(.emphasizedSystem, fontSize, nil) else { return nil }
        let dark = CGColor(gray: 0.035, alpha: 1)
        let attributes: [NSAttributedString.Key: Any] = [
            .init(kCTFontAttributeName as String): font,
            .init(kCTForegroundColorAttributeName as String): dark,
        ]
        let line = CTLineCreateWithAttributedString(NSAttributedString(string: label, attributes: attributes))
        let textWidth = CTLineGetTypographicBounds(line, nil, nil, nil)
        let pad = fontSize * 0.48
        let tagWidth = ceil(textWidth + 2 * pad)
        let tagHeight = ceil(fontSize * 1.5)
        guard tagWidth < size.width - 2 * stroke else { return nil }

        let x = max(stroke, min(rect.minX - stroke / 2, size.width - tagWidth - stroke))
        let y: CGFloat
        if rect.minY >= tagHeight + stroke {
            y = rect.minY - tagHeight
        } else if rect.maxY + tagHeight + stroke <= size.height {
            y = rect.maxY
        } else {
            y = max(stroke, min(rect.maxY - tagHeight, size.height - tagHeight - stroke))
        }
        let tag = CGRect(x: x, y: y, width: tagWidth, height: tagHeight)
        context.setFillColor(orange)
        let radius = fontSize * 0.3
        context.addPath(CGPath(roundedRect: tag, cornerWidth: radius, cornerHeight: radius, transform: nil))
        context.fillPath()
        context.restoreGState()
        context.textPosition = CGPoint(x: x + pad, y: size.height - tag.midY - CTFontGetCapHeight(font) / 2)
        CTLineDraw(line, context)
        guard let marked = context.makeImage() else { return nil }
        return Self(image: marked, label: label, preview: box.preview(in: size, including: tag), boxBounds: box.bounds)
    }
}
