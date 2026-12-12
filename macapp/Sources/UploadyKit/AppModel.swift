// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import AppKit
import Foundation
import UserNotifications

/// The sections of the main window.
public enum MainSection: String, Hashable, CaseIterable, Identifiable {
    case folders, transfers, attention
    public var id: String { rawValue }
}

/// What the app knows about the background service.
public enum Link: Equatable {
    /// Not determined yet.
    case unknown
    /// The service has never been set up on this Mac.
    case notInstalled
    /// Installed but not running.
    case stopped
    /// Connected; the status is live.
    case connected
    /// Running according to launchd, but not answering.
    case unreachable(String)
}

/// The state of the app: a live copy of what the service reports, and the
/// actions the interface offers. Every action is a call to the API of the
/// service; the app keeps no state of its own that matters.
@MainActor
public final class AppModel: ObservableObject {
    @Published public var link: Link = .unknown
    @Published public var status: ServiceStatus?
    @Published public var attention: [AttentionItem] = []
    @Published public var connections: [StorageConnection] = []
    @Published public var settings: ServiceSettings?
    @Published public var permissions: Permissions?
    @Published public var history: [HistoryRecord] = []
    @Published public var updateAvailable = false
    /// The last error of an action, shown as an alert.
    @Published public var alert: String?
    /// True while the service is being installed or restarted.
    @Published public var busy = false

    // What the main window shows.
    @Published public var section: MainSection = .folders
    @Published public var showAddPair = false
    /// A folder dropped onto the window, for the add flow to start with.
    @Published public var pendingSource: String?

    public let service: ServiceManager
    public private(set) var api: UploadyAPI?
    private var follower: Task<Void, Never>?
    private var followGeneration = 0
    private var knownAttention: Set<String> = []
    private var attentionSignature = ""
    /// False for a model that only holds sample data.
    private let live: Bool

    public init(service: ServiceManager = ServiceManager(), live: Bool = true) {
        self.service = service
        self.live = live
    }

    // MARK: Derived state

    public var inboxes: [InboxStatus] { status?.inboxes ?? [] }

    public var isConnected: Bool { link == .connected }

    /// What the menu bar icon shows.
    public var menuBarState: Brand.MenuBarState {
        guard link == .connected, let status else {
            return link == .unknown ? .idle : .problem
        }
        if !attention.isEmpty || status.anyOffline { return .problem }
        if status.totals.active > 0 { return .active }
        if status.allPaused { return .paused }
        return .idle
    }

    /// The state of the service in a word, for the head of the menu.
    public var stateWord: String {
        switch link {
        case .unknown: return "Connecting"
        case .notInstalled: return "Not set up"
        case .stopped: return "Stopped"
        case .unreachable: return "Not answering"
        case .connected:
            guard let status else { return "Running" }
            if !attention.isEmpty { return "Needs attention" }
            if status.anyOffline { return "Destination offline" }
            if status.allPaused { return "Paused" }
            if status.totals.active > 0 { return "Uploading" }
            return "Running"
        }
    }

    /// One line that says how things are.
    public var summary: String {
        switch link {
        case .unknown: return "Connecting to the Uploady service…"
        case .notInstalled: return "Uploady is not set up yet"
        case .stopped: return "The Uploady service is stopped"
        case .unreachable: return "The Uploady service is not answering"
        case .connected: break
        }
        guard let status else { return "Connecting…" }
        if status.inboxes.isEmpty { return "No folders set up yet" }
        let totals = status.totals
        if totals.active > 0 {
            let speed = Format.speed(totals.speedBytesPerSecond)
            return "Uploading \(Format.files(totals.active))" + (speed.isEmpty ? "" : " at \(speed)") +
                (totals.queueDepth > totals.active ? ", \(totals.queueDepth - totals.active) waiting" : "")
        }
        if status.allPaused { return "Paused" + (totals.queueDepth > 0 ? ", \(Format.files(totals.queueDepth)) waiting" : "") }
        if status.anyOffline { return "Destination offline" + (totals.queueDepth > 0 ? ", \(Format.files(totals.queueDepth)) waiting" : "") }
        if totals.queueDepth > 0 { return "\(Format.files(totals.queueDepth)) waiting" }
        return "Everything is uploaded"
    }

    // MARK: Connecting

    /// Works out the state of the service and connects to it.
    public func start() {
        guard live else { return }
        Task { await refreshLink() }
    }

    public func refreshLink() async {
        guard live else { return }
        let service = self.service
        let (state, socket, update) = await Task.detached {
            (service.state(), service.socketPath(), service.needsUpdate())
        }.value
        updateAvailable = update
        switch state {
        case .notInstalled:
            stopFollowing()
            link = .notInstalled
        case .stopped:
            stopFollowing()
            link = .stopped
        case .running:
            if api?.socketPath != socket {
                api = UploadyAPI(socketPath: socket)
            }
            follow()
        }
    }

    private func stopFollowing() {
        followGeneration += 1
        follower?.cancel()
        follower = nil
        status = nil
        api = nil
    }

    /// Keeps a connection to the event stream of the service open,
    /// reconnecting when it breaks.
    private func follow() {
        guard let api, follower == nil else { return }
        followGeneration += 1
        let generation = followGeneration
        // The model lives as long as the app does, and the task is cancelled
        // when following stops, so a strong reference is fine here.
        let model = self
        follower = Task.detached {
            var failures = 0
            while !Task.isCancelled {
                do {
                    try api.followStatus(shouldStop: { Task.isCancelled }) { status in
                        Task { @MainActor in model.received(status, generation: generation) }
                    }
                    failures = 0
                } catch {
                    failures += 1
                    if failures >= 3 {
                        let message = error.localizedDescription
                        await MainActor.run {
                            guard model.followGeneration == generation else { return }
                            model.link = .unreachable(message)
                            model.status = nil
                        }
                    }
                }
                if Task.isCancelled { return }
                try? await Task.sleep(nanoseconds: UInt64(min(failures + 1, 5)) * 1_000_000_000)
                // The service may have been stopped or replaced meanwhile.
                if failures >= 3 {
                    await model.linkLost(generation: generation)
                    return
                }
            }
        }
    }

    private func linkLost(generation: Int) async {
        guard followGeneration == generation else { return }
        follower = nil
        await refreshLink()
    }

    private func received(_ status: ServiceStatus, generation: Int) {
        guard followGeneration == generation else { return }
        let first = self.status == nil
        noteProgress(from: self.status, to: status)
        self.status = status
        link = .connected
        // The attention list is derived from the status; fetch it again
        // when the parts of the status it depends on change.
        let signature = status.inboxes.map {
            "\($0.name)|\($0.sourceError ?? "")|\($0.destinationOnline)|\($0.held)|\($0.retrying)|\($0.quarantineOrphans)|\($0.rescuedFiles)|\($0.scanProblems)|\($0.watcher)"
        }.joined(separator: ";")
        if first || signature != attentionSignature {
            attentionSignature = signature
            Task { await refreshAttention(notify: !first) }
        }
        if first {
            Task {
                await refreshConnections()
                await refreshSettings()
            }
        }
    }

    // MARK: Upload complete

    /// The lifetime counters when the current run of uploads began.
    private var batchStart: (files: Int, bytes: Int64)?

    /// Posts "Upload Complete" when a run of uploads has finished: when
    /// work was going on and now nothing is uploading or waiting any more.
    private func noteProgress(from old: ServiceStatus?, to new: ServiceStatus) {
        func working(_ status: ServiceStatus) -> Bool {
            status.totals.active + status.totals.queued + status.totals.settling > 0 && !status.allPaused
        }
        let totals = new.totals
        if working(new) {
            if batchStart == nil, let old {
                batchStart = (old.totals.lifetimeDeliveredFiles, old.totals.lifetimeDeliveredBytes)
            } else if batchStart == nil {
                batchStart = (totals.lifetimeDeliveredFiles, totals.lifetimeDeliveredBytes)
            }
            return
        }
        guard let start = batchStart else { return }
        batchStart = nil
        let files = totals.lifetimeDeliveredFiles - start.files
        let bytes = totals.lifetimeDeliveredBytes - start.bytes
        guard files > 0, UserDefaults.standard.object(forKey: Self.notifyCompleteKey) as? Bool ?? true else { return }
        Notifier.post(title: "Upload Complete", body: "\(Format.files(files)) (\(Format.bytes(bytes))) uploaded successfully.")
    }

    /// The preference for "Upload Complete" notifications.
    public static let notifyCompleteKey = "notifyWhenUploadsComplete"

    // MARK: Refreshing

    public func refreshAttention(notify: Bool = false) async {
        guard let api else { return }
        guard let items = try? await api.attention() else { return }
        attention = items
        let ids = Set(items.map(\.id))
        if notify {
            for item in items where !knownAttention.contains(item.id) {
                Notifier.post(title: item.title, body: item.file.map { "\($0) (\(item.pair))" } ?? item.pair)
            }
        }
        knownAttention = ids
    }

    public func refreshConnections() async {
        guard let api, let list = try? await api.connections() else { return }
        connections = list
    }

    public func refreshSettings() async {
        guard let api, let current = try? await api.settings() else { return }
        settings = current
    }

    public func refreshPermissions() async {
        guard let api, let current = try? await api.permissions() else { return }
        permissions = current
    }

    public func refreshHistory() async {
        guard let api, let records = try? await api.history() else { return }
        history = records
    }

    // MARK: Actions

    /// Runs an action against the API and shows its error, if any.
    @discardableResult
    public func perform(_ action: @escaping (UploadyAPI) async throws -> Void) async -> Bool {
        guard let api else {
            alert = APIError.notRunning.localizedDescription
            return false
        }
        do {
            try await action(api)
            return true
        } catch {
            alert = error.localizedDescription
            return false
        }
    }

    public func setPaused(_ paused: Bool, pair: String? = nil) {
        Task { await perform { try await $0.setPaused(paused, pair: pair) } }
    }

    public func rescan(pair: String? = nil) {
        Task { await perform { try await $0.rescan(pair: pair) } }
    }

    public func retry(pair: String? = nil) {
        Task { await perform { try await $0.retry(pair: pair) } }
    }

    public func removePair(_ name: String) {
        Task {
            await perform { api in
                let result = try await api.removePair(name)
                if let leftover = result.leftover, !leftover.isEmpty {
                    await MainActor.run {
                        self.alert = "The folder was removed from uploady. \(leftover.count) file(s) that were being finished remain inside it, in the hidden folder “.uploady”:\n\n" +
                            leftover.joined(separator: "\n")
                    }
                }
            }
        }
    }

    public func resolve(_ item: AttentionItem, action: String) {
        Task {
            await perform { _ = try await $0.resolve(item, action: action) }
            await refreshAttention()
        }
    }

    public func setBandwidthLimit(_ limit: String) {
        Task {
            await perform { api in
                let result = try await api.updateSettings(SettingsPatch(bwlimit: limit))
                await MainActor.run { self.settings = result.settings }
            }
        }
    }

    public func updateSettings(_ patch: SettingsPatch) async -> Bool {
        await perform { api in
            let result = try await api.updateSettings(patch)
            await MainActor.run {
                self.settings = result.settings
                if let pending = result.restartRequired, !pending.isEmpty {
                    self.alert = "Saved. Takes effect when the service restarts: " + pending.joined(separator: ", ")
                }
            }
        }
    }

    public func deleteConnection(_ name: String) {
        Task {
            await perform { try await $0.deleteConnection(name) }
            await refreshConnections()
        }
    }

    // MARK: The service itself

    private func serviceAction(_ action: @escaping @Sendable (ServiceManager) throws -> Void) {
        let service = self.service
        busy = true
        Task {
            let failure: String? = await Task.detached {
                do {
                    try action(service)
                    return nil
                } catch {
                    return error.localizedDescription
                }
            }.value
            if let failure {
                alert = failure
            }
            // Give the service a moment to open its socket.
            try? await Task.sleep(nanoseconds: 1_200_000_000)
            stopFollowing()
            await refreshLink()
            busy = false
        }
    }

    /// Installs the service (or updates it to the version in the app) and
    /// starts it.
    public func installService() { serviceAction { try $0.install() } }
    public func startService() { serviceAction { try $0.start() } }
    public func stopService() { serviceAction { $0.stop() } }
    public func restartService() { serviceAction { try $0.restart() } }

    // MARK: Finder

    public func reveal(_ path: String) {
        NSWorkspace.shared.activateFileViewerSelecting([URL(fileURLWithPath: path)])
    }

    public func openFolder(_ path: String) {
        NSWorkspace.shared.open(URL(fileURLWithPath: path))
    }

    /// Opens the Full Disk Access pane of System Settings.
    public func openFullDiskAccessSettings() {
        if let url = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_AllFiles") {
            NSWorkspace.shared.open(url)
        }
    }
}

/// Notifications for things that need a person. Notifications need a real
/// app bundle; when the app is run from the build directory there is none,
/// and they are skipped.
enum Notifier {
    static func post(title: String, body: String) {
        guard Bundle.main.bundleIdentifier != nil else { return }
        let center = UNUserNotificationCenter.current()
        center.requestAuthorization(options: [.alert, .sound]) { granted, _ in
            guard granted else { return }
            let content = UNMutableNotificationContent()
            content.title = title
            content.body = body
            center.add(UNNotificationRequest(identifier: UUID().uuidString, content: content, trigger: nil))
        }
    }
}
