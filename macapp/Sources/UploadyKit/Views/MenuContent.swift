// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import AppKit
import SwiftUI

/// The menu behind the menu bar icon, laid out after the branding sheet:
/// the state at the top, then Open, View Transfers and Pause, then Settings
/// and Quit.
public struct MenuContent: View {
    @ObservedObject var model: AppModel
    /// Opens (and brings forward) a window of the app by its identifier.
    var open: (String) -> Void
    var openSettings: () -> Void

    public init(model: AppModel, open: @escaping (String) -> Void, openSettings: @escaping () -> Void) {
        self.model = model
        self.open = open
        self.openSettings = openSettings
    }

    /// The limits offered in the menu, in rclone's notation.
    static let limits: [(label: String, value: String)] = [
        ("Unlimited", ""), ("1 MB/s", "1M"), ("5 MB/s", "5M"), ("20 MB/s", "20M"),
    ]

    public var body: some View {
        // "Uploady — Running", and what it is doing.
        Label {
            Text("\(Brand.name) — \(model.stateWord)")
        } icon: {
            Image(nsImage: Brand.appIcon(points: 18))
        }
        if model.isConnected, model.status?.inboxes.isEmpty == false {
            Text(model.summary)
            ForEach(model.inboxes.flatMap { $0.transfers ?? [] }.prefix(3)) { transfer in
                Text("    \(Format.folderName(transfer.file)) — \(transfer.stageLabel)\(transfer.stage == "uploading" ? " \(transfer.percent)%" : "")")
            }
        }
        Divider()

        Button {
            model.section = .folders
            open("main")
        } label: {
            Label("Open \(Brand.name)…", systemImage: "folder")
        }
        if model.isConnected {
            Button {
                model.section = .transfers
                open("main")
            } label: {
                Label("View Transfers…", systemImage: "list.bullet")
            }
            Button {
                model.section = .folders
                model.showAddPair = true
                open("main")
            } label: {
                Label("Add Folder…", systemImage: "folder.badge.plus")
            }
            if !model.attention.isEmpty {
                Button {
                    model.section = .attention
                    open("main")
                } label: {
                    Label("Needs Attention (\(model.attention.count))…", systemImage: "exclamationmark.triangle")
                }
            }
            if let status = model.status, !status.inboxes.isEmpty {
                if status.allPaused {
                    Button { model.setPaused(false) } label: { Label("Resume Uploads", systemImage: "play") }
                } else {
                    Button { model.setPaused(true) } label: { Label("Pause Uploads", systemImage: "pause") }
                }
                Button { model.rescan() } label: { Label("Scan Folders Now", systemImage: "arrow.clockwise") }
            }
            Menu {
                let current = model.settings?.bwlimit ?? ""
                ForEach(Self.limits, id: \.value) { limit in
                    Toggle(limit.label, isOn: Binding(get: { current == limit.value }, set: { _ in model.setBandwidthLimit(limit.value) }))
                }
                if !Self.limits.contains(where: { $0.value == current }) {
                    Divider()
                    Toggle("Custom: \(current)", isOn: .constant(true))
                }
            } label: {
                Label("Upload Speed", systemImage: "speedometer")
            }
        } else if model.link == .stopped {
            Button { model.startService() } label: { Label("Start Uploading", systemImage: "play") }
        }
        Divider()

        Button(action: openSettings) {
            Label("Settings…", systemImage: "gearshape")
        }
        .keyboardShortcut(",")
        // Closing the app does not stop uploads: the service runs on.
        Button {
            NSApp.terminate(nil)
        } label: {
            Label("Quit \(Brand.name)", systemImage: "rectangle.portrait.and.arrow.right")
        }
        .keyboardShortcut("q")
    }
}
