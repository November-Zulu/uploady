// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import AppKit
import SwiftUI
import UploadyKit

// Renders the screens of the app with sample data into PNG files, so that
// the interface can be reviewed without a running service and without
// clicking through the app.
//
//   swift run UploadySnapshots <output directory>

@MainActor
func render<V: View>(_ view: V, size: NSSize, to url: URL, dark: Bool = false) {
    let hosting = NSHostingView(rootView: view.frame(width: size.width, height: size.height))
    let window = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.titled, .fullSizeContentView], backing: .buffered, defer: false)
    window.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
    window.contentView = hosting
    window.setFrameOrigin(NSPoint(x: -20000, y: -20000)) // off every screen
    window.orderFront(nil)
    hosting.layoutSubtreeIfNeeded()
    // Let SwiftUI run its tasks and settle its layout.
    RunLoop.main.run(until: Date().addingTimeInterval(0.6))
    hosting.layoutSubtreeIfNeeded()
    guard let bitmap = hosting.bitmapImageRepForCachingDisplay(in: hosting.bounds) else {
        print("could not render \(url.lastPathComponent)")
        return
    }
    hosting.cacheDisplay(in: hosting.bounds, to: bitmap)
    if let data = bitmap.representation(using: .png, properties: [:]) {
        try? data.write(to: url)
        print("wrote \(url.lastPathComponent)")
    }
    window.orderOut(nil)
}

@MainActor
func main() {
    let output = URL(fileURLWithPath: CommandLine.arguments.count > 1 ? CommandLine.arguments[1] : "snapshots")
    try? FileManager.default.createDirectory(at: output, withIntermediateDirectories: true)
    let app = NSApplication.shared
    app.setActivationPolicy(.accessory)

    func file(_ name: String) -> URL { output.appendingPathComponent(name + ".png") }
    let window = NSSize(width: 900, height: 600)
    let sheet = NSSize(width: 640, height: 560)
    let settings = NSSize(width: 620, height: 470)

    let model = SampleData.model()
    render(MainWindow(model: model), size: window, to: file("01-folders"))
    model.section = .attention
    render(MainWindow(model: model), size: window, to: file("02-attention"))
    model.section = .transfers
    render(MainWindow(model: model), size: window, to: file("03-transfers"))
    model.section = .folders
    render(MainWindow(model: model), size: window, to: file("04-folders-dark"), dark: true)

    render(MainWindow(model: SampleData.model(empty: true)), size: window, to: file("05-no-folders"))
    render(MainWindow(model: SampleData.model(link: .notInstalled)), size: window, to: file("06-setup"))
    render(MainWindow(model: SampleData.model(link: .stopped)), size: window, to: file("07-stopped"))

    let home = FileManager.default.homeDirectoryForCurrentUser.path
    render(AddPairFlow(model: model), size: sheet, to: file("10-add-1-folder"))
    render(AddPairFlow(model: model, step: .source, source: home + "/Documents/Scans"), size: sheet, to: file("11-add-1-chosen"))
    render(AddPairFlow(model: model, step: .destination, source: home + "/Documents/Scans"), size: sheet, to: file("12-add-2-destination"))
    render(AddPairFlow(model: model, step: .destination, source: home + "/Documents/Scans", browsing: .newConnection), size: sheet, to: file("13-add-2-connect"))
    render(AddPairFlow(model: model, step: .destination, source: home + "/Documents/Scans", destination: .local("/Volumes/Archive/Scans"), browsing: .local), size: sheet, to: file("14-add-2-local"))
    render(AddPairFlow(model: model, step: .review, source: home + "/Documents/Scans",
                       destination: .remote(connection: "office-nas", path: "documents/scans"),
                       browsing: .connection("office-nas"), check: SampleData.preview), size: sheet, to: file("15-add-3-review"))

    render(SettingsView(model: model, tab: .general), size: settings, to: file("20-settings-general"))
    render(SettingsView(model: model, tab: .permissions), size: settings, to: file("21-settings-access"))
    render(SettingsView(model: model, tab: .uploads), size: settings, to: file("22-settings-uploads"))
    render(SettingsView(model: model, tab: .servers), size: settings, to: file("23-settings-servers"))
}

MainActor.assumeIsolated { main() }
