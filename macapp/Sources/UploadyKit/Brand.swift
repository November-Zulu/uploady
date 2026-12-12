// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import AppKit
import SwiftUI

/// The Uploady brand: colours and the mark, a "U" whose right stem is an
/// upward arrow. Everything that shows the mark (the app icon, the menu bar
/// icon, the exported assets) is drawn from the one definition here, after
/// the branding sheet the brand was defined on.
public enum Brand {
    public static let name = "Uploady"
    public static let tagline = "File Upload Inbox"

    // MARK: Palette (from the branding sheet)

    public static let primaryHex = 0x0A84FF
    public static let accentHex = 0x30D158
    public static let tealHex = 0x0AC5C6
    public static let textHex = 0x0F172A
    public static let secondaryHex = 0x475569
    public static let borderHex = 0xE2E8F0
    public static let surfaceHex = 0xF8FAFC
    /// The states that have no colour on the sheet's palette but are shown
    /// in its status icons.
    public static let pausedHex = 0xFF9F0A
    public static let errorHex = 0xFF453A

    public static let primary = Color(hex: primaryHex)
    public static let accent = Color(hex: accentHex)
    public static let teal = Color(hex: tealHex)
    public static let paused = Color(hex: pausedHex)
    public static let error = Color(hex: errorHex)

    /// The gradient of the app icon, from its top-left to its bottom-right
    /// corner: mint, through the brand teal, to a deep version of the
    /// primary blue.
    public static let iconGradient: [(location: CGFloat, hex: Int)] = [(0, 0x3DEBA6), (0.34, 0x08D0C3), (0.62, 0x08A6DE), (1, 0x0A5CE2)]

    public static var gradient: LinearGradient {
        LinearGradient(stops: iconGradient.map { Gradient.Stop(color: Color(hex: $0.hex), location: $0.location) },
                       startPoint: .topLeading, endPoint: .bottomTrailing)
    }

    // MARK: The mark

    /// The outline of the mark as points in the unit square, y pointing
    /// down, closed. `segments` is the number of straight pieces each half
    /// circle is made of.
    public static func markOutline(segments: Int = 40) -> (body: [CGPoint], arrow: [CGPoint]) {
        // Proportions measured from the branding sheet.
        // The outline is rounded by a stroke of markRounding, which adds half
        // of that on every side; the figures here are the measured outer
        // edges, pulled in by that half.
        let grow = markRounding / 2
        let left: CGFloat = 0.205 + grow, stem: CGFloat = 0.184 - 2 * grow, right: CGFloat = 0.782 - grow
        let top: CGFloat = 0.292, arrowBase: CGFloat = 0.352
        let centre = CGPoint(x: (left + right) / 2, y: 0.550)
        let outer = (right - left) / 2, inner = outer - stem

        var body: [CGPoint] = [CGPoint(x: left, y: top), CGPoint(x: left, y: centre.y)]
        // Around the bottom, on the outside, from the left to the right.
        for step in 0...segments {
            let angle = CGFloat.pi - CGFloat.pi * CGFloat(step) / CGFloat(segments)
            body.append(CGPoint(x: centre.x + outer * cos(angle), y: centre.y + outer * sin(angle)))
        }
        body.append(CGPoint(x: right, y: arrowBase))
        body.append(CGPoint(x: right - stem, y: arrowBase))
        // And back on the inside, from the right to the left.
        for step in 0...segments {
            let angle = CGFloat.pi * CGFloat(step) / CGFloat(segments)
            body.append(CGPoint(x: centre.x + inner * cos(angle), y: centre.y + inner * sin(angle)))
        }
        body.append(CGPoint(x: left + stem, y: top))

        let axis = right - stem / 2
        let arrow = [CGPoint(x: axis, y: 0.158), CGPoint(x: axis + 0.148, y: arrowBase + 0.006), CGPoint(x: axis - 0.148, y: arrowBase + 0.006)]
        return (body, arrow)
    }

    /// The mark as a path filling `rect`. `flipped` says whether y points
    /// down in the coordinate system the path is for (as in SwiftUI) or up
    /// (as in AppKit and Core Graphics).
    public static func markPath(in rect: CGRect, flipped: Bool) -> CGPath {
        let outline = markOutline()
        let path = CGMutablePath()
        func place(_ point: CGPoint) -> CGPoint {
            CGPoint(x: rect.minX + point.x * rect.width,
                    y: flipped ? rect.minY + point.y * rect.height : rect.maxY - point.y * rect.height)
        }
        for shape in [outline.body, outline.arrow] {
            path.addLines(between: shape.map(place))
            path.closeSubpath()
        }
        return path
    }

    /// How much the corners of the mark are rounded, as a stroke width
    /// relative to the size of the mark.
    public static let markRounding: CGFloat = 0.040

    /// The mark with its corners rounded, as one outline.
    public static func roundedMarkPath(in rect: CGRect, flipped: Bool) -> CGPath {
        let path = markPath(in: rect, flipped: flipped)
        // Stroking with round joins rounds the corners; the union makes one
        // shape of the fill and its stroke.
        let stroke = path.copy(strokingWithWidth: markRounding * rect.width, lineCap: .round, lineJoin: .round, miterLimit: 1)
        return path.union(stroke, using: .winding)
    }

    // MARK: Drawing

    /// Draws the mark in the current graphics context.
    static func drawMark(in rect: CGRect, context: CGContext, colors: [CGColor]) {
        context.saveGState()
        context.addPath(roundedMarkPath(in: rect, flipped: false))
        context.clip(using: .winding)
        if colors.count > 1, let gradient = CGGradient(colorsSpace: CGColorSpace(name: CGColorSpace.sRGB), colors: colors as CFArray, locations: nil) {
            context.drawLinearGradient(gradient, start: CGPoint(x: rect.midX, y: rect.maxY - 0.1 * rect.height),
                                       end: CGPoint(x: rect.midX, y: rect.minY + 0.15 * rect.height), options: [.drawsBeforeStartLocation, .drawsAfterEndLocation])
        } else if let color = colors.first {
            context.setFillColor(color)
            context.fill(rect.insetBy(dx: -rect.width, dy: -rect.height))
        }
        context.restoreGState()
    }

    /// The app icon as a bitmap of `pixels` × `pixels`: the mark in white on
    /// the gradient tile, with the margins and shadow of a macOS icon.
    public static func appIconBitmap(pixels: Int) -> NSBitmapImageRep {
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: pixels, pixelsHigh: pixels, bitsPerSample: 8, samplesPerPixel: 4,
                                   hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        rep.size = NSSize(width: pixels, height: pixels)
        guard let graphics = NSGraphicsContext(bitmapImageRep: rep) else { return rep }
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = graphics
        let context = graphics.cgContext
        let size = CGFloat(pixels)
        // The tile of a macOS icon covers 824 of 1024 points and has
        // continuous ("squircle") corners.
        let tile = CGRect(x: 0, y: 0, width: size, height: size).insetBy(dx: size * 100 / 1024, dy: size * 100 / 1024)
        let tilePath = RoundedRectangle(cornerRadius: tile.width * 0.235, style: .continuous).path(in: tile).cgPath
        let space = CGColorSpace(name: CGColorSpace.sRGB)

        // A soft shadow in the blue of the tile, as if it floated.
        context.saveGState()
        context.setShadow(offset: CGSize(width: 0, height: -size * 0.016), blur: size * 0.035, color: NSColor(hex: 0x071E52).withAlphaComponent(0.36).cgColor)
        context.addPath(tilePath)
        context.setFillColor(NSColor(hex: 0x08A6DE).cgColor)
        context.fillPath()
        context.restoreGState()

        context.saveGState()
        context.addPath(tilePath)
        context.clip()
        let colors = iconGradient.map { NSColor(hex: $0.hex).cgColor } as CFArray
        if let gradient = CGGradient(colorsSpace: space, colors: colors, locations: iconGradient.map(\.location)) {
            context.drawLinearGradient(gradient, start: CGPoint(x: tile.minX + tile.width * 0.08, y: tile.maxY),
                                       end: CGPoint(x: tile.maxX - tile.width * 0.08, y: tile.minY), options: [.drawsBeforeStartLocation, .drawsAfterEndLocation])
        }
        // Light falling on the top left, and the bottom right in shade.
        if let glow = CGGradient(colorsSpace: space, colors: [NSColor.white.withAlphaComponent(0.30).cgColor, NSColor.white.withAlphaComponent(0).cgColor] as CFArray, locations: nil) {
            let centre = CGPoint(x: tile.minX + tile.width * 0.22, y: tile.maxY - tile.height * 0.06)
            context.drawRadialGradient(glow, startCenter: centre, startRadius: 0, endCenter: centre, endRadius: tile.width * 0.7, options: [])
        }
        if let shade = CGGradient(colorsSpace: space, colors: [NSColor(hex: 0x0A2FB8).withAlphaComponent(0.38).cgColor, NSColor(hex: 0x0A2FB8).withAlphaComponent(0).cgColor] as CFArray, locations: nil) {
            let centre = CGPoint(x: tile.maxX - tile.width * 0.12, y: tile.minY + tile.height * 0.10)
            context.drawRadialGradient(shade, startCenter: centre, startRadius: 0, endCenter: centre, endRadius: tile.width * 0.55, options: [])
        }
        // A glassy rim: a bright edge along the top that fades out towards
        // the bottom.
        if let rim = CGGradient(colorsSpace: space, colors: [NSColor.white.withAlphaComponent(0.62).cgColor, NSColor.white.withAlphaComponent(0.10).cgColor, NSColor.white.withAlphaComponent(0.0).cgColor] as CFArray, locations: [0, 0.45, 1]) {
            context.saveGState()
            context.addPath(tilePath.copy(strokingWithWidth: size * 0.018, lineCap: .round, lineJoin: .round, miterLimit: 1))
            context.clip()
            context.drawLinearGradient(rim, start: CGPoint(x: tile.midX, y: tile.maxY), end: CGPoint(x: tile.midX, y: tile.minY), options: [])
            context.restoreGState()
        }
        context.restoreGState()

        // The mark, with a shadow that lifts it off the tile.
        context.saveGState()
        context.setShadow(offset: CGSize(width: 0, height: -size * 0.018), blur: size * 0.03, color: NSColor(hex: 0x0638A8).withAlphaComponent(0.40).cgColor)
        context.beginTransparencyLayer(auxiliaryInfo: nil)
        // White, shading into a light blue towards the bottom.
        drawMark(in: tile, context: context, colors: [NSColor.white.cgColor, NSColor.white.cgColor, NSColor(hex: 0xE6F9FF).cgColor, NSColor(hex: 0x9EE8FF).cgColor])
        context.endTransparencyLayer()
        context.restoreGState()
        NSGraphicsContext.restoreGraphicsState()
        return rep
    }

    public static func appIcon(points: CGFloat) -> NSImage {
        let rep = appIconBitmap(pixels: Int(points * 2))
        rep.size = NSSize(width: points, height: points)
        let image = NSImage(size: rep.size)
        image.addRepresentation(rep)
        return image
    }

    /// The mark alone, in one colour, as a bitmap.
    public static func markBitmap(pixels: Int, color: NSColor, badge: Badge? = nil, badgeColor: NSColor? = nil) -> NSBitmapImageRep {
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: pixels, pixelsHigh: pixels, bitsPerSample: 8, samplesPerPixel: 4,
                                   hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        rep.size = NSSize(width: pixels, height: pixels)
        guard let graphics = NSGraphicsContext(bitmapImageRep: rep) else { return rep }
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = graphics
        let context = graphics.cgContext
        let size = CGFloat(pixels)
        // The mark sits a little high in its box; centre it optically and
        // let it fill the image.
        let box = CGRect(x: -size * 0.22, y: -size * 0.30, width: size * 1.44, height: size * 1.44)
        drawMark(in: box, context: context, colors: [color.cgColor])
        if let badge {
            let diameter = size * 0.5
            let circle = CGRect(x: size - diameter, y: 0, width: diameter, height: diameter)
            // Clear a ring around the badge so that it reads against the mark.
            context.setBlendMode(.clear)
            context.fillEllipse(in: circle.insetBy(dx: -size * 0.06, dy: -size * 0.06))
            context.setBlendMode(.normal)
            context.setFillColor((badgeColor ?? color).cgColor)
            context.fillEllipse(in: circle)
            context.setBlendMode(.clear)
            let unit = diameter / 10
            switch badge {
            case .paused:
                context.fill(CGRect(x: circle.minX + unit * 2.9, y: circle.minY + unit * 2.6, width: unit * 1.5, height: unit * 4.8))
                context.fill(CGRect(x: circle.minX + unit * 5.6, y: circle.minY + unit * 2.6, width: unit * 1.5, height: unit * 4.8))
            case .problem:
                context.fill(CGRect(x: circle.midX - unit * 0.8, y: circle.minY + unit * 4.2, width: unit * 1.6, height: unit * 3.6))
                context.fillEllipse(in: CGRect(x: circle.midX - unit * 0.9, y: circle.minY + unit * 1.9, width: unit * 1.8, height: unit * 1.8))
            case .active:
                // An upward arrow head.
                context.move(to: CGPoint(x: circle.midX, y: circle.maxY - unit * 2.2))
                context.addLine(to: CGPoint(x: circle.maxX - unit * 2.4, y: circle.minY + unit * 3.4))
                context.addLine(to: CGPoint(x: circle.minX + unit * 2.4, y: circle.minY + unit * 3.4))
                context.closePath()
                context.fillPath()
            }
            context.setBlendMode(.normal)
        }
        NSGraphicsContext.restoreGraphicsState()
        return rep
    }

    public enum Badge { case active, paused, problem }

    /// What the menu bar icon says.
    public enum MenuBarState: String, CaseIterable {
        /// Running, nothing to do: the plain mark, in the colour of the
        /// menu bar.
        case idle
        /// Uploading.
        case active
        case paused
        /// Something needs a person, or the service is not running.
        case problem
    }

    /// The menu bar icon for a state. The idle icon is a template image, so
    /// macOS colours it for light and dark menu bars; the others carry the
    /// colour of their state, as the status icons on the sheet do.
    public static func menuBarImage(_ state: MenuBarState) -> NSImage {
        let points: CGFloat = 18
        let image = NSImage(size: NSSize(width: points, height: points))
        for scale in [1, 2, 3] {
            let pixels = Int(points) * scale
            let rep: NSBitmapImageRep
            switch state {
            case .idle: rep = markBitmap(pixels: pixels, color: .black)
            case .active: rep = markBitmap(pixels: pixels, color: NSColor(hex: primaryHex), badge: .active)
            case .paused: rep = markBitmap(pixels: pixels, color: NSColor(hex: pausedHex), badge: .paused)
            case .problem: rep = markBitmap(pixels: pixels, color: NSColor(hex: errorHex), badge: .problem)
            }
            rep.size = image.size
            image.addRepresentation(rep)
        }
        image.isTemplate = state == .idle
        return image
    }
}

/// The mark as a SwiftUI shape.
public struct UploadyMark: Shape {
    public init() {}

    public func path(in rect: CGRect) -> Path {
        let side = min(rect.width, rect.height)
        let square = CGRect(x: rect.midX - side / 2, y: rect.midY - side / 2, width: side, height: side)
        return Path(Brand.roundedMarkPath(in: square, flipped: true))
    }
}

/// The app icon as a view.
public struct AppIconView: View {
    var size: CGFloat

    public init(size: CGFloat) {
        self.size = size
    }

    public var body: some View {
        Image(nsImage: Brand.appIcon(points: size))
            .resizable()
            .interpolation(.high)
            .frame(width: size, height: size)
            .accessibilityLabel(Brand.name)
    }
}

extension Color {
    public init(hex: Int) {
        self.init(.sRGB, red: Double((hex >> 16) & 0xFF) / 255, green: Double((hex >> 8) & 0xFF) / 255, blue: Double(hex & 0xFF) / 255, opacity: 1)
    }
}

extension NSColor {
    public convenience init(hex: Int) {
        self.init(srgbRed: CGFloat((hex >> 16) & 0xFF) / 255, green: CGFloat((hex >> 8) & 0xFF) / 255, blue: CGFloat(hex & 0xFF) / 255, alpha: 1)
    }
}
