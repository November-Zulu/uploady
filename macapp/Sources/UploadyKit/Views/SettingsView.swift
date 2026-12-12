// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import ServiceManagement
import SwiftUI

/// The settings window.
public struct SettingsView: View {
    @ObservedObject var model: AppModel
    @State private var tab: Tab

    public enum Tab: String, Hashable {
        case general, permissions, uploads, servers, log
    }

    public init(model: AppModel, tab: Tab = .general) {
        self.model = model
        _tab = State(initialValue: tab)
    }

    public var body: some View {
        TabView(selection: $tab) {
            GeneralSettings(model: model)
                .tabItem { Label("General", systemImage: "gearshape") }.tag(Tab.general)
            PermissionSettings(model: model)
                .tabItem { Label("Access", systemImage: "lock.shield") }.tag(Tab.permissions)
            UploadSettings(model: model)
                .tabItem { Label("Uploads", systemImage: "arrow.up.circle") }.tag(Tab.uploads)
            ServerSettings(model: model)
                .tabItem { Label("Servers", systemImage: "server.rack") }.tag(Tab.servers)
            LogSettings(model: model)
                .tabItem { Label("Log", systemImage: "doc.text") }.tag(Tab.log)
        }
        .frame(width: 620, height: 470)
        .alert("Uploady", isPresented: Binding(get: { model.alert != nil }, set: { if !$0 { model.alert = nil } })) {
            Button("OK") { model.alert = nil }
        } message: {
            Text(model.alert ?? "")
        }
    }
}

// MARK: - General

struct GeneralSettings: View {
    @ObservedObject var model: AppModel
    @AppStorage(AppModel.notifyCompleteKey) private var notifyComplete = true
    @State private var launchAtLogin = SMAppService.mainApp.status == .enabled
    @State private var loginItemError: String?

    private var serviceLine: (text: String, color: Color) {
        switch model.link {
        case .connected: return ("Running", .green)
        case .stopped: return ("Stopped", .orange)
        case .notInstalled: return ("Not installed", .secondary)
        case .unreachable: return ("Not answering", .red)
        case .unknown: return ("Checking…", .secondary)
        }
    }

    var body: some View {
        Form {
            Section("Background service") {
                LabeledContent("Status") {
                    HStack(spacing: 6) {
                        Circle().fill(serviceLine.color).frame(width: 8, height: 8)
                        Text(serviceLine.text)
                        if model.busy { ProgressView().controlSize(.small) }
                    }
                }
                if let status = model.status {
                    LabeledContent("Version", value: status.version)
                    LabeledContent("Running since", value: Format.time(status.startedAt))
                }
                if model.updateAvailable {
                    LabeledContent("Update") {
                        Button("Update the Service to This App's Version") { model.installService() }
                    }
                }
                HStack {
                    switch model.link {
                    case .notInstalled:
                        Button("Install and Start") { model.installService() }
                    case .stopped:
                        Button("Start") { model.startService() }
                    default:
                        Button("Restart") { model.restartService() }
                        Button("Stop") { model.stopService() }
                    }
                }
                .disabled(model.busy)
                Text("The service does the uploading. It starts when you log in and keeps running when this app is closed. Stopping it pauses everything; an upload in progress is finished first.")
                    .font(.caption).foregroundStyle(.secondary)
            }
            Section("This app") {
                Toggle("Notify me when uploads complete", isOn: $notifyComplete)
                Toggle("Open Uploady in the menu bar at login", isOn: Binding(get: { launchAtLogin }, set: { setLaunchAtLogin($0) }))
                if let loginItemError {
                    Text(loginItemError).font(.caption).foregroundStyle(.red)
                }
            }
            if let settings = model.settings {
                Section("Files") {
                    LabeledContent("Configuration") { pathButton(settings.configFile) }
                    LabeledContent("State") { pathButton(settings.stateDir) }
                }
            }
        }
        .formStyle(.grouped)
        .task { await model.refreshSettings() }
    }

    private func pathButton(_ path: String) -> some View {
        Button(Format.path(path)) { model.reveal(path) }
            .buttonStyle(.link)
            .lineLimit(1)
            .truncationMode(.middle)
    }

    private func setLaunchAtLogin(_ enabled: Bool) {
        do {
            if enabled {
                try SMAppService.mainApp.register()
            } else {
                try SMAppService.mainApp.unregister()
            }
            launchAtLogin = enabled
            loginItemError = nil
        } catch {
            loginItemError = "Could not change the login item: \(error.localizedDescription)"
        }
    }
}

// MARK: - Access

struct PermissionSettings: View {
    @ObservedObject var model: AppModel
    @State private var checking = false

    var body: some View {
        Form {
            Section("Full Disk Access") {
                if let permissions = model.permissions {
                    LabeledContent("Background service") {
                        HStack(spacing: 6) {
                            Image(systemName: symbol(permissions.fullDiskAccess))
                                .foregroundStyle(color(permissions.fullDiskAccess))
                            Text(label(permissions.fullDiskAccess))
                        }
                    }
                    if permissions.fullDiskAccess != "granted" && permissions.fullDiskAccess != "not-applicable" {
                        Text("macOS protects folders such as Desktop, Documents and Downloads, and external and network drives. To upload from them, the background service needs Full Disk Access. Add this program in System Settings, then restart the service:")
                            .font(.callout).foregroundStyle(.secondary)
                        Text(permissions.executable)
                            .font(.caption.monospaced()).textSelection(.enabled)
                        HStack {
                            Button("Open System Settings") { model.openFullDiskAccessSettings() }
                            Button("Show the Program in Finder") { model.reveal(permissions.executable) }
                            Button("Restart the Service") { model.restartService() }
                        }
                    } else if permissions.fullDiskAccess == "granted" {
                        Text("The service can read protected folders.").font(.callout).foregroundStyle(.secondary)
                    }
                } else {
                    Text(model.isConnected ? "Checking…" : "The service is not running.").foregroundStyle(.secondary)
                }
            }
            if let permissions = model.permissions, !permissions.pairs.isEmpty {
                Section("Folders") {
                    ForEach(permissions.pairs) { access in
                        LabeledContent {
                            HStack(spacing: 6) {
                                Image(systemName: access.readable && access.writable ? "checkmark.circle.fill" : "xmark.octagon.fill")
                                    .foregroundStyle(access.readable && access.writable ? .green : .red)
                                Text(verdict(access))
                            }
                        } label: {
                            Text(Format.path(access.source)).lineLimit(1).truncationMode(.middle)
                        }
                    }
                }
            }
            Section {
                HStack {
                    Button("Check Again") { check() }
                    if checking { ProgressView().controlSize(.small) }
                }
                Text("Access belongs to the service program, not to this app. If the program is replaced by an update, macOS may ask for it to be granted again.")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
        .formStyle(.grouped)
        .task { await model.refreshPermissions() }
    }

    private func check() {
        checking = true
        Task {
            await model.refreshPermissions()
            checking = false
        }
    }

    private func verdict(_ access: PairAccess) -> String {
        if access.readable && access.writable { return "Can be used" }
        if access.protected == true { return "Blocked by macOS: needs Full Disk Access" }
        if !access.readable { return "Cannot be read" }
        return "Cannot be changed (files could not be removed)"
    }

    private func label(_ state: String) -> String {
        switch state {
        case "granted": return "Granted"
        case "denied": return "Not granted"
        case "not-applicable": return "Not needed on this system"
        default: return "Could not be determined"
        }
    }

    private func symbol(_ state: String) -> String {
        switch state {
        case "granted", "not-applicable": return "checkmark.circle.fill"
        case "denied": return "xmark.octagon.fill"
        default: return "questionmark.circle.fill"
        }
    }

    private func color(_ state: String) -> Color {
        switch state {
        case "granted", "not-applicable": return .green
        case "denied": return .red
        default: return .orange
        }
    }
}

// MARK: - Uploads

struct UploadSettings: View {
    @ObservedObject var model: AppModel
    @State private var maxTransfers = 4
    @State private var limited = false
    @State private var limit = "5M"
    @State private var verify = VerifyMode.strict
    @State private var conflict = ConflictPolicy.rename
    @State private var stableFor = "10s"
    @State private var loaded = false
    @State private var saving = false

    var body: some View {
        Form {
            Section("All folders together") {
                Stepper("Upload up to \(maxTransfers) file\(maxTransfers == 1 ? "" : "s") at once", value: $maxTransfers, in: 1...16)
                Toggle("Limit the upload speed", isOn: $limited)
                if limited {
                    TextField("Limit", text: $limit, prompt: Text("5M"))
                    Text("Per second, for example 500k, 5M or 1G. A schedule such as “08:00,1M 19:00,off” also works and takes effect when the service restarts.")
                        .font(.caption).foregroundStyle(.secondary)
                }
            }
            Section("Defaults for new folders") {
                Text("Folders that do not set these themselves follow them.").font(.caption).foregroundStyle(.secondary)
            }
            PairOptions(verify: $verify, conflict: $conflict, stableFor: $stableFor)
            Section {
                HStack {
                    Spacer()
                    if saving { ProgressView().controlSize(.small) }
                    Button("Save") { save() }.disabled(!loaded || saving).keyboardShortcut(.defaultAction)
                }
            }
        }
        .formStyle(.grouped)
        .task {
            await model.refreshSettings()
            load()
        }
    }

    private func load() {
        guard let settings = model.settings else { return }
        maxTransfers = settings.maxTransfers
        limited = !settings.bwlimit.isEmpty
        if limited { limit = settings.bwlimit }
        verify = VerifyMode(rawValue: settings.defaults["verify"]?.stringValue ?? "") ?? .strict
        conflict = ConflictPolicy(rawValue: settings.defaults["on_conflict"]?.stringValue ?? "") ?? .rename
        stableFor = settings.defaults["stable_for"]?.stringValue ?? "10s"
        loaded = true
    }

    private func save() {
        saving = true
        Task {
            let patch = SettingsPatch(
                maxTransfers: maxTransfers,
                bwlimit: limited ? limit.trimmingCharacters(in: .whitespaces) : "",
                defaults: ["verify": .string(verify.rawValue), "on_conflict": .string(conflict.rawValue), "stable_for": .string(stableFor)]
            )
            _ = await model.updateSettings(patch)
            saving = false
        }
    }
}

// MARK: - Servers

struct ServerSettings: View {
    @ObservedObject var model: AppModel
    @State private var adding = false
    @State private var tests: [String: ConnectionTest] = [:]
    @State private var testing: Set<String> = []
    @State private var removing: StorageConnection?

    var body: some View {
        VStack(spacing: 0) {
            if model.connections.isEmpty {
                ContentUnavailableView("No Servers", systemImage: "server.rack",
                                       description: Text("Connections to file servers are saved here. You can also add one while adding a folder."))
            } else {
                List(model.connections) { connection in
                    HStack(alignment: .top) {
                        Image(systemName: "server.rack").font(.title3).foregroundStyle(.tint).frame(width: 26)
                        VStack(alignment: .leading, spacing: 3) {
                            Text(connection.name).font(.headline)
                            Text(detail(connection)).font(.callout).foregroundStyle(.secondary)
                            let users = model.inboxes.filter { $0.destination.hasPrefix(connection.name + ":") }
                            if !users.isEmpty {
                                Text("Used by " + users.map { Format.folderName($0.source) }.joined(separator: ", "))
                                    .font(.caption).foregroundStyle(.secondary)
                            }
                            if let test = tests[connection.name] {
                                Label(test.ok ? "Connected, \(test.folders?.count ?? 0) share(s)" : (test.error ?? "Could not connect"),
                                      systemImage: test.ok ? "checkmark.circle.fill" : "xmark.octagon.fill")
                                    .font(.caption).foregroundStyle(test.ok ? .green : .red)
                            }
                            if !connection.usable {
                                Text("This kind of storage (\(connection.type)) is not included in this version of Uploady.")
                                    .font(.caption).foregroundStyle(.orange)
                            }
                        }
                        Spacer()
                        if testing.contains(connection.name) { ProgressView().controlSize(.small) }
                        Button("Test") { test(connection) }.disabled(!connection.usable || testing.contains(connection.name))
                        Button("Remove", role: .destructive) { removing = connection }
                    }
                    .padding(.vertical, 4)
                }
                .listStyle(.inset)
            }
            if let problem = model.settings?.connectionsProblem, !problem.isEmpty {
                Callout(kind: .problem, text: "The saved servers cannot be unlocked: \(problem).")
                    .padding(10)
            }
            Divider()
            HStack {
                Button { adding = true } label: { Label("Connect to a Server…", systemImage: "plus") }
                    .disabled(model.settings?.connectionsProblem?.isEmpty == false)
                Spacer()
                PasswordStorageNote(settings: model.settings)
            }
            .padding(10)
        }
        .task {
            await model.refreshConnections()
            await model.refreshSettings()
        }
        .sheet(isPresented: $adding) {
            VStack(spacing: 0) {
                ConnectionForm(model: model) { _ in adding = false }
                Divider()
                HStack { Spacer(); Button("Cancel") { adding = false }.keyboardShortcut(.cancelAction) }.padding(12)
            }
            .frame(width: 460, height: 440)
        }
        .confirmationDialog("Remove the connection “\(removing?.name ?? "")”?",
                            isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } }),
                            presenting: removing) { connection in
            Button("Remove", role: .destructive) { model.deleteConnection(connection.name) }
            Button("Cancel", role: .cancel) {}
        } message: { _ in
            Text("Its saved password is deleted. A connection that a folder still uploads to cannot be removed.")
        }
    }

    private func detail(_ connection: StorageConnection) -> String {
        var text = connection.host ?? connection.type
        if let user = connection.user, !user.isEmpty { text = "\(user) @ \(text)" }
        return text
    }

    private func test(_ connection: StorageConnection) {
        guard let api = model.api else { return }
        testing.insert(connection.name)
        Task {
            tests[connection.name] = (try? await api.testConnection(connection.name)) ?? ConnectionTest(ok: false, error: "The service did not answer.", folders: nil)
            testing.remove(connection.name)
        }
    }
}

// MARK: - Log

struct LogSettings: View {
    @ObservedObject var model: AppModel
    @State private var text = ""

    var body: some View {
        VStack(spacing: 0) {
            ScrollViewReader { proxy in
                ScrollView {
                    Text(text.isEmpty ? "The log is empty." : text)
                        .font(.caption.monospaced())
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(10)
                        .id("end")
                }
                .onChange(of: text) { _, _ in proxy.scrollTo("end", anchor: .bottom) }
            }
            Divider()
            HStack {
                Text("The last lines of the service log").font(.caption).foregroundStyle(.secondary)
                Spacer()
                Button("Refresh") { load() }
                Button("Show Log File in Finder") { model.reveal(model.service.layout.logFile.path) }
            }
            .padding(10)
        }
        .onAppear { load() }
    }

    private func load() {
        let url = model.service.layout.logFile
        Task.detached {
            let content = LogSettings.tail(of: url, bytes: 48 * 1024)
            await MainActor.run { text = content }
        }
    }

    /// The end of a file, starting at a line boundary.
    nonisolated static func tail(of url: URL, bytes: Int) -> String {
        guard let handle = try? FileHandle(forReadingFrom: url) else { return "" }
        defer { try? handle.close() }
        let size = (try? handle.seekToEnd()) ?? 0
        let start = size > UInt64(bytes) ? size - UInt64(bytes) : 0
        try? handle.seek(toOffset: start)
        let data = (try? handle.readToEnd()) ?? Data()
        var content = String(decoding: data, as: UTF8.self)
        if start > 0, let newline = content.firstIndex(of: "\n") {
            content = String(content[content.index(after: newline)...])
        }
        return content
    }
}

/// Says how the passwords of the saved servers are kept.
struct PasswordStorageNote: View {
    var settings: ServiceSettings?

    var body: some View {
        if let settings {
            Label(Self.text(encrypted: settings.connectionsEncrypted),
                  systemImage: settings.connectionsEncrypted ? "lock.fill" : "lock.open")
                .font(.caption).foregroundStyle(.secondary)
                .help(settings.connectionsEncrypted
                      ? "The servers and their passwords are stored encrypted in \(settings.rcloneConfig). The key is in your login keychain, under “Uploady”."
                      : "The servers and their passwords are stored in \(settings.rcloneConfig), readable only by your account, but not encrypted.")
        }
    }

    static func text(encrypted: Bool) -> String {
        encrypted ? "Passwords are encrypted. The key is in your keychain." : "Passwords are saved on this Mac, not encrypted."
    }
}
