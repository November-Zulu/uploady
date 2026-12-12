// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import AppKit
import SwiftUI
import UploadyKit

/// Uploady for the Mac: a menu bar app in front of the uploady service.
@main
struct UploadyApp: App {
    @StateObject private var model = AppModel()
    @Environment(\.openWindow) private var openWindow
    @Environment(\.openSettings) private var openSettings

    init() {
        // Setting up and removing the background service without the
        // interface, for scripts:
        //   Uploady.app/Contents/MacOS/Uploady --install-service
        //   Uploady.app/Contents/MacOS/Uploady --uninstall-service
        let arguments = CommandLine.arguments.dropFirst()
        if arguments.contains("--install-service") {
            do {
                try ServiceManager().install()
                print("The Uploady service is installed and running.")
                exit(0)
            } catch {
                FileHandle.standardError.write(Data("Uploady: \(error.localizedDescription)\n".utf8))
                exit(1)
            }
        }
        if arguments.contains("--uninstall-service") {
            ServiceManager().uninstall()
            print("The Uploady service was stopped and removed. Configuration, state and log were kept.")
            exit(0)
        }
    }

    var body: some Scene {
        MenuBarExtra {
            MenuContent(model: model, open: { window in
                // A menu bar app is not active by itself; bring it forward
                // so that the window does not open behind others.
                NSApp.activate(ignoringOtherApps: true)
                openWindow(id: window)
            }, openSettings: {
                NSApp.activate(ignoringOtherApps: true)
                openSettings()
            })
        } label: {
            Image(nsImage: Brand.menuBarImage(model.menuBarState))
                .task {
                    model.start()
                    await openAtLaunch()
                }
        }
        .menuBarExtraStyle(.menu)

        Window(Brand.name, id: "main") {
            MainWindow(model: model)
                .tint(Brand.primary)
                .modifier(DockPresence())
        }
        .defaultSize(width: 880, height: 580)
        .windowToolbarStyle(.unified)

        // The standard Settings window, with its toolbar of panes.
        Settings {
            SettingsView(model: model, tab: Self.initialSettingsTab)
                .tint(Brand.primary)
                .modifier(DockPresence())
        }
    }
}

extension UploadyApp {
    /// The pane the settings window starts on: "settings:permissions" and
    /// so on in UPLOADY_APP_OPEN, otherwise the first.
    static var initialSettingsTab: SettingsView.Tab {
        let requested = ProcessInfo.processInfo.environment["UPLOADY_APP_OPEN"] ?? ""
        guard let name = requested.split(separator: ":").dropFirst().first else { return .general }
        return SettingsView.Tab(rawValue: String(name)) ?? .general
    }

    /// Opens a window when the app starts if there is a reason to: the
    /// service still has to be set up, or UPLOADY_APP_OPEN asks for one
    /// ("main", "add", "attention", "transfers" or "settings").
    @MainActor
    private func openAtLaunch() async {
        let requested = ProcessInfo.processInfo.environment["UPLOADY_APP_OPEN"] ?? ""
        // Give the model a moment to find out about the service.
        for _ in 0..<20 where model.link == .unknown {
            try? await Task.sleep(nanoseconds: 150_000_000)
        }
        switch requested {
        case _ where requested.hasPrefix("settings"):
            NSApp.activate(ignoringOtherApps: true)
            openSettings()
        case "main", "add", "attention", "transfers":
            model.section = MainSection(rawValue: requested) ?? .folders
            model.showAddPair = requested == "add"
            openWindow(id: "main")
        default:
            if model.link == .notInstalled {
                openWindow(id: "main")
            }
        }
    }
}

/// Shows the app in the Dock while one of its windows is open, and only
/// then: in between it lives in the menu bar alone.
struct DockPresence: ViewModifier {
    @MainActor static var openWindows = 0

    func body(content: Content) -> some View {
        content
            .onAppear {
                Self.openWindows += 1
                NSApp.setActivationPolicy(.regular)
                NSApp.activate(ignoringOtherApps: true)
            }
            .onDisappear {
                Self.openWindows -= 1
                if Self.openWindows <= 0 {
                    Self.openWindows = 0
                    NSApp.setActivationPolicy(.accessory)
                }
            }
    }
}
