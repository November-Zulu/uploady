// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import AppKit
import SwiftUI

/// Where the files of a pair go.
public enum Destination: Equatable {
    /// A folder on this Mac or on a mounted volume.
    case local(String)
    /// A folder on a saved connection. `path` starts with the share.
    case remote(connection: String, path: String)

    /// The destination as the service wants it.
    public var spec: String {
        switch self {
        case .local(let path): return path
        case .remote(let connection, let path): return "\(connection):\(path)"
        }
    }

    public var isRemote: Bool {
        if case .remote = self { return true }
        return false
    }
}

enum FolderPicker {
    /// Asks for a folder with the standard dialog.
    @MainActor
    static func choose(message: String, allowCreate: Bool) -> String? {
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.allowsMultipleSelection = false
        panel.canCreateDirectories = allowCreate
        panel.message = message
        panel.prompt = "Choose"
        return panel.runModal() == .OK ? panel.url?.path : nil
    }
}

/// Adding a pair: choose the folder, choose where its files go (connecting
/// to a server on the way if need be), review, create.
public struct AddPairFlow: View {
    public enum Step: Int, CaseIterable {
        case source, destination, review

        var title: String {
            switch self {
            case .source: return "Folder"
            case .destination: return "Destination"
            case .review: return "Review"
            }
        }
    }

    @ObservedObject var model: AppModel
    @Environment(\.dismiss) private var dismiss

    @State var step: Step
    @State var source: String
    @State var destination: Destination?
    @State var browsing: DestinationChoice
    @State var check: PairResult?
    @State var problems: [String] = []
    @State private var checking = false
    @State private var creating = false
    @State private var startPaused = false
    @State private var verify = VerifyMode.strict
    @State private var conflict = ConflictPolicy.rename
    @State private var stableFor = "10s"

    /// The initial values exist so that every step can be shown on its own.
    public init(model: AppModel, step: Step = .source, source: String = "", destination: Destination? = nil,
                browsing: DestinationChoice = .none, check: PairResult? = nil) {
        self.model = model
        _step = State(initialValue: step)
        _source = State(initialValue: source)
        _destination = State(initialValue: destination)
        _browsing = State(initialValue: browsing)
        _check = State(initialValue: check)
        if destination?.isRemote == true {
            _verify = State(initialValue: .sample)
        }
    }

    public var body: some View {
        VStack(spacing: 0) {
            StepHeader(current: step)
            Divider()
            Group {
                switch step {
                case .source: sourceStep
                case .destination:
                    DestinationStep(model: model, choice: $browsing, destination: $destination)
                case .review: reviewStep
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
            Divider()
            footer
        }
        .frame(width: 640, height: 560)
        .onAppear {
            if let dropped = model.pendingSource {
                source = dropped
                model.pendingSource = nil
            }
            if let defaults = model.settings?.defaults {
                conflict = ConflictPolicy(rawValue: defaults["on_conflict"]?.stringValue ?? "") ?? .rename
                stableFor = defaults["stable_for"]?.stringValue ?? "10s"
            }
        }
        .onChange(of: destination) { _, new in
            // Servers without checksums would otherwise read every file
            // back in full; the spot check is the default for them.
            verify = VerifyMode.initial(forServer: new?.isRemote == true, configured: model.settings?.defaults["verify"]?.stringValue)
            check = nil
        }
    }

    // MARK: Step 1

    /// A reason the chosen folder cannot be used, known without asking the
    /// service.
    private var sourceProblem: String? {
        guard !source.isEmpty else { return nil }
        let path = URL(fileURLWithPath: source).standardizedFileURL.path
        for inbox in model.inboxes {
            if inbox.source == path {
                return "This folder is already set up."
            }
            if path.hasPrefix(inbox.source + "/") || inbox.source.hasPrefix(path + "/") {
                return "This folder overlaps “\(Format.folderName(inbox.source))”, which is already set up. Folders cannot contain each other."
            }
        }
        return nil
    }

    private var sourceStep: some View {
        VStack(spacing: 16) {
            Spacer()
            if source.isEmpty {
                Image(systemName: "folder.badge.plus")
                    .font(.system(size: 54, weight: .light))
                    .foregroundStyle(Brand.gradient)
            } else {
                FinderIcon(path: source, size: 72)
            }
            if source.isEmpty {
                Text("Which folder should Uploady upload from?").font(.title3.bold())
                Text("Drop a folder here, or choose one.").foregroundStyle(.secondary)
            } else {
                Text(Format.folderName(source)).font(.title3.bold())
                Text(Format.path(source)).foregroundStyle(.secondary).textSelection(.enabled)
            }
            Button(source.isEmpty ? "Choose Folder…" : "Choose Another…") {
                if let chosen = FolderPicker.choose(message: "Choose the folder to upload from", allowCreate: true) {
                    source = chosen
                    check = nil
                }
            }
            .controlSize(.large)
            if let sourceProblem {
                Callout(kind: .problem, text: sourceProblem).frame(maxWidth: 460)
            } else {
                Callout(kind: .info, text: "Files put into this folder are uploaded and then removed from it. It works like an outbox, not like a synced folder: nothing is copied back.")
                    .frame(maxWidth: 460)
            }
            Spacer()
        }
        .padding(24)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .dropDestination(for: URL.self) { urls, _ in
            guard let folder = urls.first(where: { $0.hasDirectoryPath }) else { return false }
            source = folder.path
            check = nil
            return true
        }
    }

    // MARK: Step 3

    private var request: PairRequest {
        var settings: [String: JSONValue] = [:]
        let defaults = model.settings?.defaults ?? [:]
        // Only what differs from the defaults is written into the pair.
        if defaults["verify"]?.stringValue != verify.rawValue { settings["verify"] = .string(verify.rawValue) }
        if defaults["on_conflict"]?.stringValue != conflict.rawValue { settings["on_conflict"] = .string(conflict.rawValue) }
        if defaults["stable_for"]?.stringValue != stableFor { settings["stable_for"] = .string(stableFor) }
        return PairRequest(source: source, destination: destination?.spec ?? "", paused: startPaused,
                           settings: settings.isEmpty ? nil : settings)
    }

    private var reviewStep: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 14) {
                VStack(alignment: .leading, spacing: 6) {
                    Label(Format.path(source), systemImage: "folder.fill")
                    Image(systemName: "arrow.down").foregroundStyle(.tertiary).padding(.leading, 4)
                    Label(Format.destination(destination?.spec ?? ""), systemImage: destination?.isRemote == true ? "server.rack" : "externaldrive")
                }
                .font(.body.weight(.medium))
                .padding(12)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(.quaternary.opacity(0.5), in: RoundedRectangle(cornerRadius: 10))

                if checking {
                    HStack { ProgressView().controlSize(.small); Text("Checking the folder and the destination…").foregroundStyle(.secondary) }
                }
                ForEach(problems, id: \.self) { Callout(kind: .problem, text: $0) }
                if let preview = check?.preview {
                    if preview.files > 0 {
                        Callout(kind: .warning, text: "\(Format.files(preview.files)) (\(Format.bytes(preview.bytes))) \(preview.files == 1 ? "is" : "are") in this folder now. \(preview.files == 1 ? "It" : "They") will be uploaded and then removed from this Mac"
                            + (startPaused ? " once you resume the folder." : " as soon as you create this."))
                    } else {
                        Callout(kind: .info, text: "The folder is empty. Files you put into it will be uploaded and then removed from it.")
                    }
                    if preview.destinationReachable {
                        Callout(kind: .good, text: "The destination can be reached.")
                    } else {
                        Callout(kind: .warning, text: "The destination cannot be reached right now" + (preview.destinationError.map { ": \($0)" } ?? ".") + " You can create this anyway; files wait until it is reachable.")
                    }
                    if preview.excluded > 0 {
                        Text("\(Format.files(preview.excluded)) in the folder \(preview.excluded == 1 ? "is" : "are") temporary or system files and will be left alone.")
                            .font(.caption).foregroundStyle(.secondary)
                    }
                }
                ForEach(check?.warnings ?? [], id: \.self) { Callout(kind: .warning, text: $0) }

                Form {
                    PairOptions(verify: $verify, conflict: $conflict, stableFor: $stableFor)
                    Section {
                        Toggle("Start paused", isOn: $startPaused)
                        Text("Nothing is uploaded until you resume the folder.").font(.caption).foregroundStyle(.secondary)
                    }
                }
                .formStyle(.grouped)
                .scrollDisabled(true)
                .padding(.horizontal, -20)
            }
            .padding(20)
        }
        .task(id: step) {
            if step == .review, check == nil { await runCheck() }
        }
    }

    private func runCheck() async {
        guard let api = model.api else { return }
        checking = true
        problems = []
        do {
            check = try await api.previewPair(request)
        } catch let APIError.rejected(_, message, reasons) {
            problems = reasons.isEmpty ? [message] : reasons
        } catch {
            problems = [error.localizedDescription]
        }
        checking = false
    }

    private func create() {
        guard let api = model.api else { return }
        creating = true
        Task {
            do {
                _ = try await api.addPair(request)
                dismiss()
            } catch let APIError.rejected(_, message, reasons) {
                problems = reasons.isEmpty ? [message] : reasons
            } catch {
                problems = [error.localizedDescription]
            }
            creating = false
        }
    }

    // MARK: Footer

    private var canContinue: Bool {
        switch step {
        case .source: return !source.isEmpty && sourceProblem == nil
        case .destination: return destination != nil
        case .review: return check != nil && problems.isEmpty && !checking && !creating
        }
    }

    private var footer: some View {
        HStack {
            Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction)
            Spacer()
            if step != .source {
                Button("Back") {
                    problems = []
                    step = Step(rawValue: step.rawValue - 1) ?? .source
                }
            }
            if step == .review {
                Button(startPaused ? "Create Paused" : "Create") { create() }
                    .keyboardShortcut(.defaultAction)
                    .disabled(!canContinue)
            } else {
                Button("Continue") { step = Step(rawValue: step.rawValue + 1) ?? .review }
                    .keyboardShortcut(.defaultAction)
                    .disabled(!canContinue)
            }
        }
        .padding(14)
    }
}

/// The three steps, with the current one marked.
struct StepHeader: View {
    var current: AddPairFlow.Step

    var body: some View {
        HStack(spacing: 10) {
            ForEach(AddPairFlow.Step.allCases, id: \.rawValue) { step in
                HStack(spacing: 6) {
                    ZStack {
                        Circle().fill(step.rawValue <= current.rawValue ? AnyShapeStyle(Brand.gradient) : AnyShapeStyle(Color.secondary.opacity(0.25)))
                            .frame(width: 22, height: 22)
                        if step.rawValue < current.rawValue {
                            Image(systemName: "checkmark").font(.caption.bold()).foregroundStyle(.white)
                        } else {
                            Text("\(step.rawValue + 1)").font(.caption.bold())
                                .foregroundStyle(step == current ? .white : .secondary)
                        }
                    }
                    Text(step.title)
                        .font(.callout.weight(step == current ? .semibold : .regular))
                        .foregroundStyle(step == current ? .primary : .secondary)
                }
                if step != .review {
                    Rectangle().fill(.quaternary).frame(height: 1).frame(maxWidth: 60)
                }
            }
        }
        .padding(.vertical, 14)
        .frame(maxWidth: .infinity)
    }
}

// MARK: - Step 2: the destination

/// What the destination step is showing.
public enum DestinationChoice: Hashable {
    case none
    case local
    case connection(String)
    case newConnection
}

struct DestinationStep: View {
    @ObservedObject var model: AppModel
    @Binding var choice: DestinationChoice
    @Binding var destination: Destination?

    private var servers: [StorageConnection] { model.connections.filter { $0.usable } }

    var body: some View {
        HStack(spacing: 0) {
            // The kinds of destination.
            List(selection: Binding<DestinationChoice?>(get: { choice == .none ? nil : choice }, set: { select($0 ?? .none) })) {
                Section("On this Mac") {
                    Label("Folder or mounted drive", systemImage: "externaldrive").tag(DestinationChoice.local)
                }
                Section("On a server") {
                    ForEach(servers) { connection in
                        Label {
                            VStack(alignment: .leading) {
                                Text(connection.name)
                                Text(connection.host ?? connection.type).font(.caption).foregroundStyle(.secondary)
                            }
                        } icon: {
                            Image(systemName: "server.rack")
                        }
                        .tag(DestinationChoice.connection(connection.name))
                    }
                    Label("Connect to a Server…", systemImage: "plus.circle").tag(DestinationChoice.newConnection)
                }
            }
            .listStyle(.sidebar)
            .frame(width: 220)
            Divider()
            Group {
                switch choice {
                case .none:
                    ContentUnavailableView("Where should the files go?", systemImage: "arrow.right.circle",
                                           description: Text("Choose a folder on this Mac or a mounted drive, or a folder on a server."))
                case .local:
                    localDetail
                case .connection(let name):
                    RemoteBrowser(model: model, connection: name, destination: $destination)
                        .id(name)
                case .newConnection:
                    ConnectionForm(model: model) { created in
                        choice = .connection(created.name)
                    }
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
        .task { await model.refreshConnections() }
    }

    private func select(_ new: DestinationChoice) {
        guard new != choice else { return }
        choice = new
        // A destination chosen under another kind no longer applies.
        switch (new, destination) {
        case (.local, .local): break
        case (.connection(let name), .remote(let connection, _)) where name == connection: break
        default: destination = nil
        }
    }

    private var localDetail: some View {
        VStack(spacing: 14) {
            Spacer()
            Image(systemName: "externaldrive").font(.system(size: 44, weight: .light)).foregroundStyle(.tint)
            if case .local(let path) = destination {
                Text(Format.folderName(path)).font(.title3.bold())
                Text(Format.path(path)).foregroundStyle(.secondary).textSelection(.enabled)
            } else {
                Text("A folder on this Mac or a mounted drive").font(.title3.bold())
            }
            Button(destination == nil ? "Choose Folder…" : "Choose Another…") {
                if let chosen = FolderPicker.choose(message: "Choose where the files should go", allowCreate: true) {
                    destination = .local(chosen)
                }
            }
            .controlSize(.large)
            Text("For a drive that is not always connected, choose a folder inside it rather than the drive itself: Uploady then knows when the drive is missing.")
                .font(.callout).foregroundStyle(.secondary).multilineTextAlignment(.center).frame(maxWidth: 340)
            Spacer()
        }
        .padding(20)
    }
}

/// Browsing the folders of a connection and choosing one. At the top of an
/// SMB connection are its shares; a destination has to be inside a share.
struct RemoteBrowser: View {
    @ObservedObject var model: AppModel
    var connection: String
    @Binding var destination: Destination?

    @State private var path: [String] = []
    @State private var folders: [String] = []
    @State private var loading = false
    @State private var failure: String?
    @State private var newFolder = ""
    @State private var namingFolder = false

    private var joined: String { path.joined(separator: "/") }

    var body: some View {
        VStack(spacing: 0) {
            // Where we are.
            HStack(spacing: 4) {
                Button { go(to: []) } label: { Label(connection, systemImage: "server.rack") }
                    .buttonStyle(.plain)
                    .foregroundStyle(path.isEmpty ? .primary : .secondary)
                ForEach(Array(path.enumerated()), id: \.offset) { index, name in
                    Image(systemName: "chevron.right").font(.caption2).foregroundStyle(.tertiary)
                    Button(name) { go(to: Array(path.prefix(index + 1))) }
                        .buttonStyle(.plain)
                        .foregroundStyle(index == path.count - 1 ? .primary : .secondary)
                        .lineLimit(1)
                }
                Spacer()
                if loading { ProgressView().controlSize(.small) }
            }
            .font(.callout.weight(.medium))
            .padding(.horizontal, 12)
            .padding(.vertical, 9)
            Divider()

            if let failure {
                VStack(spacing: 10) {
                    Callout(kind: .problem, text: failure)
                    Button("Try Again") { Task { await load() } }
                }
                .padding(16)
                Spacer()
            } else if folders.isEmpty && !loading {
                ContentUnavailableView(path.isEmpty ? "No Shares" : "No Folders Inside", systemImage: "folder",
                                       description: Text(path.isEmpty ? "This server does not offer any shares to this user." : "You can choose this folder, or create one in it."))
            } else {
                List(folders, id: \.self) { name in
                    Button { go(to: path + [name]) } label: {
                        HStack {
                            Image(systemName: path.isEmpty ? "externaldrive.connected.to.line.below" : "folder").foregroundStyle(.tint)
                            Text(name)
                            Spacer()
                            Image(systemName: "chevron.right").font(.caption).foregroundStyle(.tertiary)
                        }
                        .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                }
                .listStyle(.inset)
            }
            Divider()
            HStack {
                Button { namingFolder = true } label: { Label("New Folder…", systemImage: "folder.badge.plus") }
                    .disabled(path.isEmpty)
                    .help(path.isEmpty ? "Open a share first" : "Create a folder here")
                Spacer()
                if path.isEmpty {
                    Text("Open a share to choose a folder in it.").font(.callout).foregroundStyle(.secondary)
                } else {
                    Label("Files go to \(joined)", systemImage: "checkmark.circle.fill")
                        .font(.callout).foregroundStyle(.green).lineLimit(1).truncationMode(.middle)
                }
            }
            .padding(10)
        }
        .task { await load() }
        .alert("New Folder", isPresented: $namingFolder) {
            TextField("Name", text: $newFolder)
            Button("Create") { createFolder() }
            Button("Cancel", role: .cancel) { newFolder = "" }
        } message: {
            Text("Create a folder in \(joined)")
        }
    }

    private func go(to newPath: [String]) {
        path = newPath
        // Being inside a share is a valid choice in itself.
        destination = newPath.isEmpty ? nil : .remote(connection: connection, path: newPath.joined(separator: "/"))
        Task { await load() }
    }

    private func load() async {
        guard let api = model.api else { return }
        loading = true
        failure = nil
        do {
            folders = try await api.folders(connection: connection, path: joined)
        } catch {
            folders = []
            failure = error.localizedDescription
        }
        loading = false
    }

    private func createFolder() {
        let name = newFolder.trimmingCharacters(in: .whitespaces)
        newFolder = ""
        guard !name.isEmpty, !name.contains("/"), let api = model.api else { return }
        Task {
            do {
                try await api.makeFolder(connection: connection, path: joined + "/" + name)
                go(to: path + [name])
            } catch {
                failure = error.localizedDescription
            }
        }
    }
}

/// Connecting to a server: the settings are tested before they are saved.
struct ConnectionForm: View {
    @ObservedObject var model: AppModel
    var onCreated: (StorageConnection) -> Void

    @State private var host = ""
    @State private var user = ""
    @State private var password = ""
    @State private var domain = ""
    @State private var name = ""
    @State private var working = false
    @State private var failure: String?

    /// The name the connection gets unless one is typed: the server.
    private var effectiveName: String {
        let typed = name.trimmingCharacters(in: .whitespaces)
        if !typed.isEmpty { return typed }
        let base = host.trimmingCharacters(in: .whitespaces)
        var candidate = base
        var counter = 2
        while model.connections.contains(where: { $0.name == candidate }) {
            candidate = "\(base)-\(counter)"
            counter += 1
        }
        return candidate
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Connect to a Server").font(.title3.bold())
            Text("A Windows file server, a NAS or another Mac sharing files over SMB.")
                .font(.callout).foregroundStyle(.secondary)
            Form {
                TextField("Server", text: $host, prompt: Text("nas.local or 192.168.1.20"))
                    .autocorrectionDisabled()
                TextField("User name", text: $user).autocorrectionDisabled()
                SecureField("Password", text: $password)
                TextField("Domain", text: $domain, prompt: Text("optional"))
                TextField("Name", text: $name, prompt: Text(host.isEmpty ? "what to call this connection" : effectiveName))
            }
            .formStyle(.grouped)
            .scrollDisabled(true)
            .padding(.horizontal, -20)
            if let failure {
                Callout(kind: .problem, text: failure)
            }
            HStack {
                if let settings = model.settings {
                    PasswordStorageNote(settings: settings)
                } else {
                    Text("The password is saved on this Mac for the background service.")
                        .font(.caption).foregroundStyle(.secondary)
                }
                Spacer()
                if working { ProgressView().controlSize(.small) }
                Button("Connect") { connect() }
                    .keyboardShortcut(.defaultAction)
                    .disabled(host.trimmingCharacters(in: .whitespaces).isEmpty || working)
            }
            Spacer()
        }
        .padding(20)
    }

    private func connect() {
        guard let api = model.api else { return }
        // People paste addresses: accept smb://server/share and \\server\share.
        var server = host.trimmingCharacters(in: .whitespaces)
        for prefix in ["smb://", "//", "\\\\"] where server.hasPrefix(prefix) {
            server = String(server.dropFirst(prefix.count))
        }
        server = String(server.split(whereSeparator: { $0 == "/" || $0 == "\\" }).first ?? "")
        host = server
        let params = SMBParams(
            name: effectiveName, host: server,
            user: user.isEmpty ? nil : user, password: password.isEmpty ? nil : password,
            domain: domain.isEmpty ? nil : domain
        )
        working = true
        failure = nil
        Task {
            do {
                let test = try await api.testSMB(params)
                if test.ok {
                    let created = try await api.createSMB(params)
                    await model.refreshConnections()
                    // The password is with the service now; do not keep it
                    // in the form.
                    password = ""
                    onCreated(created)
                } else {
                    failure = "Could not connect: " + (test.error ?? "unknown error")
                }
            } catch {
                failure = error.localizedDescription
            }
            working = false
        }
    }
}
