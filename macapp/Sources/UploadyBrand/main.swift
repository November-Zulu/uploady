// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import AppKit
import UploadyKit

// Exports the brand assets from the drawing code in UploadyKit/Brand.swift:
//
//   swift run UploadyBrand            writes into macapp/Brand and macapp/Resources
//
//   Brand/AppIcon.iconset/             the app icon at every size macOS wants
//   Resources/AppIcon.icns             ... packed, for the app bundle
//   Brand/app-icon.svg, mark.svg       vector sources
//   Brand/app-icon-1024.png            the app icon as one large image
//   Brand/menubar/                     menu bar icons, light and dark, 1x and 2x
//   Brand/lockups/                     the icon with the name, PNG and SVG
//   Brand/dmg-background.png           the background of the installer image

let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
let brand = root.appendingPathComponent("Brand")
let files = FileManager.default

func write(_ rep: NSBitmapImageRep, _ url: URL) {
    try? files.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
    guard let data = rep.representation(using: .png, properties: [:]) else { return }
    try? data.write(to: url)
}

func write(_ text: String, _ url: URL) {
    try? files.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
    try? Data(text.utf8).write(to: url)
}

func hex(_ value: Int) -> String { String(format: "#%06X", value) }

// MARK: App icon

let iconset = brand.appendingPathComponent("AppIcon.iconset")
try? files.removeItem(at: iconset)
for points in [16, 32, 128, 256, 512] {
    write(Brand.appIconBitmap(pixels: points), iconset.appendingPathComponent("icon_\(points)x\(points).png"))
    write(Brand.appIconBitmap(pixels: points * 2), iconset.appendingPathComponent("icon_\(points)x\(points)@2x.png"))
}
write(Brand.appIconBitmap(pixels: 1024), brand.appendingPathComponent("app-icon-1024.png"))
let icns = root.appendingPathComponent("Resources/AppIcon.icns")
try? files.createDirectory(at: icns.deletingLastPathComponent(), withIntermediateDirectories: true)
let iconutil = Process()
iconutil.executableURL = URL(fileURLWithPath: "/usr/bin/iconutil")
iconutil.arguments = ["-c", "icns", iconset.path, "-o", icns.path]
try iconutil.run()
iconutil.waitUntilExit()
print(iconutil.terminationStatus == 0 ? "wrote Resources/AppIcon.icns" : "iconutil failed")

// MARK: Vector sources

/// The mark as SVG path data in a box of `size` at `origin`.
func markPathData(x: Double, y: Double, size: Double) -> String {
    let outline = Brand.markOutline(segments: 48)
    return [outline.body, outline.arrow].map { shape in
        shape.enumerated().map { index, point in
            String(format: "%@%.2f %.2f", index == 0 ? "M" : "L", x + Double(point.x) * size, y + Double(point.y) * size)
        }.joined(separator: " ") + " Z"
    }.joined(separator: " ")
}

let stops = Brand.iconGradient.map { "<stop offset=\"\(Int($0.location * 100))%\" stop-color=\"\(hex($0.hex))\"/>" }.joined(separator: "\n      ")

func tile(x: Double, y: Double, size: Double, id: String) -> String {
    let radius = size * 0.2237
    let rounding = Double(Brand.markRounding) * size
    return """
      <rect x="\(x)" y="\(y)" width="\(size)" height="\(size)" rx="\(radius)" fill="url(#\(id)-tile)"/>
      <path d="\(markPathData(x: x, y: y, size: size))" fill="url(#\(id)-mark)" stroke="url(#\(id)-mark)" stroke-width="\(rounding)" stroke-linejoin="round"/>
    """
}

func definitions(id: String, x: Double, y: Double, size: Double) -> String {
    """
      <linearGradient id="\(id)-tile" gradientUnits="userSpaceOnUse" x1="\(x)" y1="\(y)" x2="\(x + size)" y2="\(y + size)">
          \(stops)
        </linearGradient>
        <linearGradient id="\(id)-mark" gradientUnits="userSpaceOnUse" x1="0" y1="\(y + size * 0.1)" x2="0" y2="\(y + size * 0.85)">
          <stop offset="0%" stop-color="#FFFFFF"/>
          <stop offset="55%" stop-color="#FFFFFF"/>
          <stop offset="100%" stop-color="#B4EEFF"/>
        </linearGradient>
    """
}

write("""
<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1024 1024" width="1024" height="1024">
  <title>Uploady app icon</title>
  <defs>
  \(definitions(id: "icon", x: 100, y: 100, size: 824))
  </defs>
\(tile(x: 100, y: 100, size: 824, id: "icon"))
</svg>

""", brand.appendingPathComponent("app-icon.svg"))

write("""
<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1000 1000" width="1000" height="1000">
  <title>Uploady mark</title>
  <!-- One colour; set "color" on the element that embeds it. -->
  <path d="\(markPathData(x: -220, y: -140, size: 1440))" fill="currentColor" stroke="currentColor" stroke-width="\(Double(Brand.markRounding) * 1440)" stroke-linejoin="round"/>
</svg>

""", brand.appendingPathComponent("mark.svg"))
print("wrote app-icon.svg, mark.svg")

// MARK: Menu bar icons

for scale in [1, 2] {
    let suffix = scale == 1 ? "" : "@2x"
    let pixels = 18 * scale
    let menubar = brand.appendingPathComponent("menubar")
    write(Brand.markBitmap(pixels: pixels, color: .black), menubar.appendingPathComponent("idle-light\(suffix).png"))
    write(Brand.markBitmap(pixels: pixels, color: .white), menubar.appendingPathComponent("idle-dark\(suffix).png"))
    write(Brand.markBitmap(pixels: pixels, color: NSColor(hex: Brand.primaryHex), badge: .active), menubar.appendingPathComponent("active\(suffix).png"))
    write(Brand.markBitmap(pixels: pixels, color: NSColor(hex: Brand.pausedHex), badge: .paused), menubar.appendingPathComponent("paused\(suffix).png"))
    write(Brand.markBitmap(pixels: pixels, color: NSColor(hex: Brand.errorHex), badge: .problem), menubar.appendingPathComponent("problem\(suffix).png"))
}
print("wrote menubar/")

// MARK: Lockups

/// The icon with the name next to it, and optionally the tagline.
func lockup(tagline: Bool, dark: Bool, scale: CGFloat) -> NSBitmapImageRep {
    let height: CGFloat = 160, width: CGFloat = 620
    let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: Int(width * scale), pixelsHigh: Int(height * scale), bitsPerSample: 8,
                               samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
    rep.size = NSSize(width: width, height: height)
    NSGraphicsContext.saveGraphicsState()
    NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
    Brand.appIcon(points: height).draw(in: NSRect(x: 0, y: 0, width: height, height: height))
    let ink = dark ? NSColor.white : NSColor(hex: Brand.textHex)
    let name = NSAttributedString(string: Brand.name, attributes: [
        .font: NSFont.systemFont(ofSize: 86, weight: .bold), .foregroundColor: ink, .kern: -1.5,
    ])
    name.draw(at: NSPoint(x: height + 8, y: tagline ? 44 : 28))
    if tagline {
        let line = NSAttributedString(string: Brand.tagline.uppercased(), attributes: [
            .font: NSFont.systemFont(ofSize: 21, weight: .medium), .foregroundColor: ink, .kern: 7,
        ])
        line.draw(at: NSPoint(x: height + 12, y: 22))
    }
    NSGraphicsContext.restoreGraphicsState()
    return rep
}

let lockups = brand.appendingPathComponent("lockups")
for (tagline, name) in [(false, "uploady"), (true, "uploady-tagline")] {
    for (dark, tone) in [(false, ""), (true, "-on-dark")] {
        write(lockup(tagline: tagline, dark: dark, scale: 2), lockups.appendingPathComponent("\(name)\(tone)@2x.png"))
        let ink = dark ? "#FFFFFF" : hex(Brand.textHex)
        let taglineSVG = tagline ? "\n  <text x=\"172\" y=\"138\" font-family=\"-apple-system, 'SF Pro Text', 'Helvetica Neue', sans-serif\" font-size=\"21\" font-weight=\"500\" letter-spacing=\"7\" fill=\"\(ink)\">\(Brand.tagline.uppercased())</text>" : ""
        write("""
        <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 620 160" width="620" height="160">
          <title>Uploady</title>
          <defs>
          \(definitions(id: "lockup", x: 15.6, y: 15.6, size: 128.8))
          </defs>
        \(tile(x: 15.6, y: 15.6, size: 128.8, id: "lockup"))
          <text x="168" y="\(tagline ? 100 : 112)" font-family="-apple-system, 'SF Pro Display', 'Helvetica Neue', sans-serif" font-size="86" font-weight="700" letter-spacing="-1.5" fill="\(ink)">\(Brand.name)</text>\(taglineSVG)
        </svg>

        """, lockups.appendingPathComponent("\(name)\(tone).svg"))
    }
}
print("wrote lockups/")

// MARK: Installer background

// The window of the installer image, as on the sheet: the icon's colours
// flowing from the top left, a touch of lavender at the bottom right, and a
// white arrow from the app to the Applications folder. The layout is the
// one macapp/make-dmg.sh gives the Finder window: 640 x 400 points, icons
// of 128 points centred at (170, 185) and (470, 185) from the top left.
let dmgSize = NSSize(width: 640, height: 400)
let dmg = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: Int(dmgSize.width) * 2, pixelsHigh: Int(dmgSize.height) * 2, bitsPerSample: 8,
                           samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
dmg.size = dmgSize
NSGraphicsContext.saveGraphicsState()
NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: dmg)
let dmgRect = NSRect(origin: .zero, size: dmgSize)
// The colours of the icon, from the top left to the bottom right.
NSGradient(colorsAndLocations: (NSColor(hex: 0x3DEBA6), 0), (NSColor(hex: 0x08D0C3), 0.34), (NSColor(hex: 0x08A6DE), 0.68), (NSColor(hex: Brand.primaryHex), 1))!
    .draw(from: NSPoint(x: 0, y: dmgSize.height), to: NSPoint(x: dmgSize.width, y: 0), options: [])
// Lavender from the bottom right corner.
NSGradient(colors: [NSColor(hex: 0xC9B8FF).withAlphaComponent(0.95), NSColor(hex: 0xB9A7F5).withAlphaComponent(0.55), NSColor(hex: 0xB9A7F5).withAlphaComponent(0)])!
    .draw(fromCenter: NSPoint(x: dmgSize.width + 20, y: -30), radius: 0, toCenter: NSPoint(x: dmgSize.width + 20, y: -30), radius: 430, options: [])
// Soft bands of light flowing across, as the waves on the sheet.
func band(_ top: [CGFloat], _ bottom: [CGFloat], alpha: CGFloat) {
    let path = NSBezierPath()
    path.move(to: NSPoint(x: -10, y: top[0]))
    path.curve(to: NSPoint(x: dmgSize.width + 10, y: top[3]), controlPoint1: NSPoint(x: 210, y: top[1]), controlPoint2: NSPoint(x: 430, y: top[2]))
    path.line(to: NSPoint(x: dmgSize.width + 10, y: bottom[3]))
    path.curve(to: NSPoint(x: -10, y: bottom[0]), controlPoint1: NSPoint(x: 430, y: bottom[2]), controlPoint2: NSPoint(x: 210, y: bottom[1]))
    path.close()
    NSColor.white.withAlphaComponent(alpha).setFill()
    path.fill()
}
band([330, 440, 250, 330], [250, 330, 150, 250], alpha: 0.13)
band([215, 300, 100, 190], [130, 190, 20, 110], alpha: 0.10)
band([95, 150, -20, 70], [-10, -10, -10, -10], alpha: 0.12)
// A light veil keeps the whole thing soft, and labels readable in both
// the light and the dark appearance of the Finder.
NSColor.white.withAlphaComponent(0.10).setFill()
dmgRect.fill(using: .sourceOver)
// The arrow from the app to the Applications folder.
let arrowY = dmgSize.height - 185
let arrow = NSBezierPath()
arrow.move(to: NSPoint(x: 286, y: arrowY))
arrow.line(to: NSPoint(x: 352, y: arrowY))
arrow.move(to: NSPoint(x: 332, y: arrowY + 21))
arrow.line(to: NSPoint(x: 354, y: arrowY))
arrow.line(to: NSPoint(x: 332, y: arrowY - 21))
arrow.lineWidth = 11
arrow.lineCapStyle = .round
arrow.lineJoinStyle = .round
let arrowShadow = NSShadow()
arrowShadow.shadowColor = NSColor(hex: 0x0A5CE2).withAlphaComponent(0.35)
arrowShadow.shadowBlurRadius = 8
arrowShadow.shadowOffset = NSSize(width: 0, height: -2)
arrowShadow.set()
NSColor.white.setStroke()
arrow.stroke()
NSGraphicsContext.restoreGraphicsState()
write(dmg, brand.appendingPathComponent("dmg-background.png"))
print("wrote dmg-background.png")
