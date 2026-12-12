// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import SwiftUI

/// The main window: the folders, the transfers, and what needs attention.
public struct MainWindow: View {
    @ObservedObject var model: AppModel

    public init(model: AppModel) {
        self.model = model
    }

    public var body: some View {
        Group {
            if model.isConnected {
                NavigationSplitView {
                    List(selection: Binding(get: { model.section }, set: { model.section = $0 ?? .folders })) {
                        Label("Folders", systemImage: "folder").tag(MainSection.folders)
                        Label("Transfers", systemImage: "list.bullet").tag(MainSection.transfers)
                        Label("Needs Attention", systemImage: "exclamationmark.triangle")
                            .badge(model.attention.count)
                            .tag(MainSection.attention)
                    }
                    .navigationSplitViewColumnWidth(min: 180, ideal: 200, max: 250)
                    .safeAreaInset(edge: .bottom, spacing: 0) {
                        SidebarStatus(model: model)
                    }
                } detail: {
                    switch model.section {
                    case .folders: FoldersView(model: model)
                    case .transfers: TransfersView(model: model)
                    case .attention: AttentionView(model: model)
                    }
                }
            } else {
                SetupView(model: model)
            }
        }
        .frame(minWidth: 780, minHeight: 480)
        .sheet(isPresented: $model.showAddPair) {
            AddPairFlow(model: model).tint(Brand.primary)
        }
        .alert(Brand.name, isPresented: Binding(get: { model.alert != nil }, set: { if !$0 { model.alert = nil } })) {
            Button("OK") { model.alert = nil }
        } message: {
            Text(model.alert ?? "")
        }
    }
}

/// The foot of the sidebar: the app, and the state of the service.
struct SidebarStatus: View {
    @ObservedObject var model: AppModel

    private var color: Color {
        switch model.menuBarState {
        case .idle: return Brand.accent
        case .active: return Brand.primary
        case .paused: return Brand.paused
        case .problem: return Brand.error
        }
    }

    var body: some View {
        VStack(spacing: 0) {
            Divider()
            HStack(spacing: 9) {
                AppIconView(size: 28)
                VStack(alignment: .leading, spacing: 1) {
                    Text(Brand.name).font(.callout.weight(.semibold))
                    HStack(spacing: 5) {
                        Circle().fill(color).frame(width: 7, height: 7)
                        Text(model.stateWord).font(.caption).foregroundStyle(.secondary)
                    }
                }
                Spacer(minLength: 0)
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 10)
        }
    }
}

/// Shown while there is no connection to the service: first-run setup, or
/// a stopped or unresponsive service.
struct SetupView: View {
    @ObservedObject var model: AppModel

    var body: some View {
        VStack(spacing: 14) {
            AppIconView(size: 112)
            switch model.link {
            case .unknown:
                ProgressView()
                Text("Connecting to the Uploady service…").foregroundStyle(.secondary)
            case .notInstalled:
                Text("Welcome to \(Brand.name)").font(.largeTitle.bold())
                Text("Drop files into a folder and Uploady uploads them, then removes them from this Mac once they have safely arrived. The uploading is done by a small background service that starts when you log in and keeps running when this window is closed.")
                    .multilineTextAlignment(.center)
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: 470)
                Button("Install and Start") { model.installService() }
                    .buttonStyle(.borderedProminent)
                    .controlSize(.large)
                    .padding(.top, 6)
                    .disabled(model.busy || model.service.bundledBinary == nil)
                if model.service.bundledBinary == nil {
                    Text("The service program is missing from this copy of the app.").font(.callout).foregroundStyle(.red)
                }
            case .stopped:
                Text("Uploads are stopped").font(.title.bold())
                Text("Nothing is uploaded while the background service is not running.")
                    .foregroundStyle(.secondary)
                Button("Start") { model.startService() }
                    .buttonStyle(.borderedProminent)
                    .controlSize(.large)
                    .disabled(model.busy)
            case .unreachable(let message):
                Text("The service is not answering").font(.title.bold())
                Text(message).foregroundStyle(.secondary).multilineTextAlignment(.center).frame(maxWidth: 460)
                Button("Restart the Service") { model.restartService() }
                    .buttonStyle(.borderedProminent)
                    .disabled(model.busy)
            case .connected:
                EmptyView()
            }
            if model.busy {
                ProgressView().controlSize(.small)
            }
        }
        .padding(40)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Color(nsColor: .windowBackgroundColor))
        .tint(Brand.primary)
    }
}

// MARK: - Folders

struct FoldersView: View {
    @ObservedObject var model: AppModel
    @State private var removing: InboxStatus?
    @State private var editing: InboxStatus?
    @State private var dropTargeted = false

    var body: some View {
        Group {
            if model.inboxes.isEmpty {
                ContentUnavailableView {
                    Label("No Folders Yet", systemImage: "folder.badge.plus")
                } description: {
                    Text("Add a folder on this Mac and say where its files should go. Files you put into it are uploaded and then removed from the folder.\n\nYou can also drop a folder here.")
                } actions: {
                    Button("Add Folder…") { model.showAddPair = true }
                        .buttonStyle(.borderedProminent)
                }
            } else {
                ScrollView {
                    LazyVStack(spacing: 12) {
                        ForEach(model.inboxes) { inbox in
                            PairRow(model: model, inbox: inbox, onEdit: { editing = inbox }, onRemove: { removing = inbox })
                        }
                    }
                    .padding(16)
                }
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Color(nsColor: .windowBackgroundColor))
        .overlay {
            if dropTargeted {
                RoundedRectangle(cornerRadius: 12, style: .continuous)
                    .strokeBorder(Brand.primary, style: StrokeStyle(lineWidth: 3, dash: [8]))
                    .padding(8)
            }
        }
        .dropDestination(for: URL.self) { urls, _ in
            guard let folder = urls.first(where: { $0.hasDirectoryPath }) else { return false }
            model.pendingSource = folder.path
            model.showAddPair = true
            return true
        } isTargeted: { dropTargeted = $0 }
        .navigationTitle("Folders")
        .navigationSubtitle(model.summary)
        .toolbar {
            ToolbarItemGroup {
                if let status = model.status, !status.inboxes.isEmpty {
                    if status.allPaused {
                        Button { model.setPaused(false) } label: { Label("Resume Uploads", systemImage: "play.fill") }
                            .help("Resume all folders")
                    } else {
                        Button { model.setPaused(true) } label: { Label("Pause Uploads", systemImage: "pause.fill") }
                            .help("Pause all folders")
                    }
                    Button { model.rescan() } label: { Label("Scan Now", systemImage: "arrow.clockwise") }
                        .help("Look for new files in all folders now")
                }
                Button { model.showAddPair = true } label: { Label("Add Folder", systemImage: "plus") }
                    .help("Add a folder to upload from")
            }
        }
        .confirmationDialog(
            "Stop uploading from “\(Format.folderName(removing?.source ?? ""))”?",
            isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } }),
            presenting: removing
        ) { inbox in
            Button("Remove", role: .destructive) { model.removePair(inbox.name) }
            Button("Cancel", role: .cancel) {}
        } message: { inbox in
            Text(inbox.active > 0
                ? "The upload in progress is finished first. Files that are still in the folder stay there; nothing is deleted."
                : "Files that are still in the folder stay there; nothing is deleted. What was already uploaded stays at the destination.")
        }
        .sheet(item: $editing) { inbox in
            EditPairView(model: model, name: inbox.name).tint(Brand.primary)
        }
    }
}

/// A rounded panel, as the cards on the branding sheet: a surface a little
/// lighter than the window, a hairline border and a soft shadow.
struct Card<Content: View>: View {
    @ViewBuilder var content: Content

    var body: some View {
        content
            .padding(14)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 12, style: .continuous))
            .overlay(RoundedRectangle(cornerRadius: 12, style: .continuous).strokeBorder(Color(nsColor: .separatorColor).opacity(0.6)))
            .shadow(color: .black.opacity(0.06), radius: 3, y: 1)
    }
}

/// The icon Finder shows for a path.
struct FinderIcon: View {
    var path: String
    var size: CGFloat = 36

    var body: some View {
        // A folder that is not there (yet, or any more) still gets the
        // icon of a folder rather than of an unknown document.
        Image(nsImage: FileManager.default.fileExists(atPath: path) ? NSWorkspace.shared.icon(forFile: path) : NSWorkspace.shared.icon(for: .folder))
            .resizable()
            .interpolation(.high)
            .frame(width: size, height: size)
    }
}

struct PairRow: View {
    @ObservedObject var model: AppModel
    var inbox: InboxStatus
    var onEdit: () -> Void
    var onRemove: () -> Void

    var body: some View {
        Card {
            HStack(alignment: .top, spacing: 12) {
                FinderIcon(path: inbox.source)
                    .opacity(inbox.paused ? 0.55 : 1)
                VStack(alignment: .leading, spacing: 5) {
                    HStack {
                        Text(Format.folderName(inbox.source)).font(.headline)
                        Spacer()
                        ConditionBadge(condition: inbox.condition)
                    }
                    RouteLabel(source: inbox.source, destination: inbox.destination)
                    if let problem = inbox.sourceError ?? (inbox.destinationOnline ? nil : inbox.destinationError) {
                        Text(problem).font(.callout).foregroundStyle(Brand.error).lineLimit(2)
                    }
                    ForEach(inbox.transfers ?? []) { transfer in
                        TransferLine(transfer: transfer).padding(.top, 2)
                    }
                    HStack(spacing: 14) {
                        if inbox.pending - inbox.active > 0 {
                            Text("\(Format.files(inbox.pending - inbox.active)) waiting")
                        }
                        if inbox.deliveredFiles > 0 {
                            Text("\(Format.files(inbox.deliveredFiles)) uploaded (\(Format.bytes(inbox.deliveredBytes)))")
                        }
                        if inbox.held + inbox.retrying > 0 {
                            Text("\(inbox.held + inbox.retrying) with problems").foregroundStyle(Brand.error)
                        }
                    }
                    .font(.caption)
                    .foregroundStyle(.secondary)
                }
                Menu {
                    if inbox.paused {
                        Button("Resume") { model.setPaused(false, pair: inbox.name) }
                    } else {
                        Button("Pause") { model.setPaused(true, pair: inbox.name) }
                    }
                    Button("Scan Now") { model.rescan(pair: inbox.name) }
                    if inbox.retrying + inbox.held > 0 {
                        Button("Retry Failed Files") { model.retry(pair: inbox.name) }
                    }
                    Divider()
                    Button("Show in Finder") { model.openFolder(inbox.source) }
                    Button("Edit…", action: onEdit)
                    Divider()
                    Button("Remove…", role: .destructive, action: onRemove)
                } label: {
                    Image(systemName: "ellipsis.circle").font(.title3)
                }
                .menuStyle(.borderlessButton)
                .menuIndicator(.hidden)
                .fixedSize()
                .foregroundStyle(.secondary)
            }
        }
        .contextMenu {
            Button(inbox.paused ? "Resume" : "Pause") { model.setPaused(!inbox.paused, pair: inbox.name) }
            Button("Scan Now") { model.rescan(pair: inbox.name) }
            Button("Show in Finder") { model.openFolder(inbox.source) }
            Button("Edit…", action: onEdit)
            Divider()
            Button("Remove…", role: .destructive, action: onRemove)
        }
    }
}

struct TransferLine: View {
    var transfer: Transfer

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            HStack {
                Text(transfer.file).lineLimit(1).truncationMode(.middle)
                Spacer()
                Text(detail).foregroundStyle(.secondary).monospacedDigit()
            }
            .font(.caption)
            if transfer.stage == "uploading" {
                ProgressView(value: Double(min(max(transfer.percent, 0), 100)), total: 100)
                    .controlSize(.small)
                    .tint(Brand.primary)
            } else {
                ProgressView().progressViewStyle(.linear).controlSize(.small).tint(Brand.teal)
            }
        }
    }

    private var detail: String {
        var parts = [transfer.stageLabel, Format.bytes(transfer.size)]
        if transfer.stage == "uploading" {
            parts.insert("\(transfer.percent)%", at: 1)
            let speed = Format.speed(transfer.speedBytesPerSecond)
            if !speed.isEmpty { parts.append(speed) }
        }
        return parts.joined(separator: " · ")
    }
}

/// Changing how an existing pair behaves.
struct EditPairView: View {
    @ObservedObject var model: AppModel
    var name: String
    @Environment(\.dismiss) private var dismiss
    @State private var pair: Pair?
    @State private var verify = VerifyMode.strict
    @State private var conflict = ConflictPolicy.rename
    @State private var stableFor = "10s"
    @State private var failure: String?
    @State private var saving = false

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            if let pair {
                Text(Format.folderName(pair.source)).font(.title2.bold())
                RouteLabel(source: pair.source, destination: pair.destination)
                Form {
                    PairOptions(verify: $verify, conflict: $conflict, stableFor: $stableFor)
                }
                .formStyle(.grouped)
                .scrollDisabled(true)
                if let failure {
                    Callout(kind: .problem, text: failure)
                }
            } else {
                ProgressView().frame(maxWidth: .infinity, minHeight: 200)
            }
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Save") { save() }
                    .keyboardShortcut(.defaultAction)
                    .disabled(pair == nil || saving)
            }
        }
        .padding(20)
        .frame(width: 520)
        .task {
            guard let api = model.api, let loaded = try? await api.pair(name) else { return }
            pair = loaded
            verify = VerifyMode(rawValue: loaded.settings["verify"]?.stringValue ?? "") ?? .strict
            conflict = ConflictPolicy(rawValue: loaded.settings["on_conflict"]?.stringValue ?? "") ?? .rename
            stableFor = loaded.settings["stable_for"]?.stringValue ?? "10s"
        }
    }

    private func save() {
        guard let api = model.api else { return }
        saving = true
        Task {
            do {
                let patch = PairPatch(settings: [
                    "verify": .string(verify.rawValue),
                    "on_conflict": .string(conflict.rawValue),
                    "stable_for": .string(stableFor),
                ])
                _ = try await api.updatePair(name, patch)
                dismiss()
            } catch {
                failure = error.localizedDescription
            }
            saving = false
        }
    }
}

/// The options of a pair that are worth showing: used when adding and when
/// editing.
struct PairOptions: View {
    @Binding var verify: VerifyMode
    @Binding var conflict: ConflictPolicy
    @Binding var stableFor: String

    static let waits: [(label: String, value: String)] = [
        ("1 second (files are renamed into place when complete)", "1s"),
        ("10 seconds", "10s"), ("30 seconds", "30s"), ("1 minute", "1m0s"), ("5 minutes", "5m0s"),
    ]

    var body: some View {
        Section {
            Picker("Check each upload by", selection: $verify) {
                ForEach(VerifyMode.allCases) { Text($0.title).tag($0) }
            }
            Text(verify.explanation).font(.caption).foregroundStyle(.secondary)
        }
        Section {
            Picker("If a different file of the same name is already there", selection: $conflict) {
                ForEach(ConflictPolicy.allCases) { Text($0.title).tag($0) }
            }
            Text("An existing file is never overwritten.").font(.caption).foregroundStyle(.secondary)
        }
        Section {
            Picker("Upload a file once it has been unchanged for", selection: $stableFor) {
                ForEach(Self.waits, id: \.value) { Text($0.label).tag($0.value) }
                if !Self.waits.contains(where: { $0.value == stableFor }) {
                    Text(Format.duration(stableFor)).tag(stableFor)
                }
            }
            Text("Choose longer than the longest pause of whatever writes the files: a file that stops growing for this long is taken as finished.")
                .font(.caption).foregroundStyle(.secondary)
        }
    }
}

// MARK: - Needs attention

struct AttentionView: View {
    @ObservedObject var model: AppModel

    var body: some View {
        Group {
            if model.attention.isEmpty {
                ContentUnavailableView("Nothing Needs Attention", systemImage: "checkmark.circle",
                                       description: Text("Problems Uploady cannot solve by itself are listed here."))
            } else {
                ScrollView {
                    LazyVStack(spacing: 12) {
                        ForEach(model.attention) { item in
                            Card {
                                VStack(alignment: .leading, spacing: 6) {
                                    HStack {
                                        Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(Brand.paused)
                                        Text(item.title).font(.headline)
                                        Spacer()
                                        Text(item.pair).font(.callout).foregroundStyle(.secondary)
                                    }
                                    if let file = item.file {
                                        Text(file).font(.callout.monospaced()).lineLimit(1).truncationMode(.middle)
                                    }
                                    Text(item.detail).font(.callout).foregroundStyle(.secondary)
                                        .fixedSize(horizontal: false, vertical: true)
                                    HStack {
                                        ForEach(item.actions, id: \.self) { action in
                                            Button(item.actionLabel(action)) { model.resolve(item, action: action) }
                                        }
                                        if let path = item.path {
                                            Button("Show in Finder") { model.reveal(path) }
                                        }
                                    }
                                    .padding(.top, 2)
                                }
                            }
                        }
                    }
                    .padding(16)
                }
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Color(nsColor: .windowBackgroundColor))
        .navigationTitle("Needs Attention")
        .navigationSubtitle(model.attention.isEmpty ? "" : "\(model.attention.count) item(s)")
        .task { await model.refreshAttention() }
    }
}

// MARK: - Transfers

/// What is uploading now, and what has been uploaded.
struct TransfersView: View {
    @ObservedObject var model: AppModel
    @State private var search = ""

    private var records: [HistoryRecord] {
        guard !search.isEmpty else { return model.history }
        return model.history.filter {
            $0.file.localizedCaseInsensitiveContains(search) || $0.inbox.localizedCaseInsensitiveContains(search)
        }
    }

    var body: some View {
        VStack(spacing: 0) {
            let active = model.inboxes.flatMap { $0.transfers ?? [] }
            if !active.isEmpty {
                VStack(alignment: .leading, spacing: 8) {
                    Text("Uploading Now").font(.headline)
                    ForEach(active) { TransferLine(transfer: $0) }
                }
                .padding(16)
                Divider()
            }
            if model.history.isEmpty {
                ContentUnavailableView("Nothing Uploaded Yet", systemImage: "arrow.up.circle",
                                       description: Text("Files appear here once they have arrived and been removed from their folder."))
            } else {
                Table(records) {
                    TableColumn("Uploaded") { record in
                        Text(record.completedAt.map(Format.time) ?? "")
                    }
                    .width(min: 110, ideal: 150)
                    TableColumn("File") { record in
                        Text(record.file).lineLimit(1).truncationMode(.middle).help(record.destName ?? record.file)
                    }
                    .width(min: 160, ideal: 230)
                    TableColumn("Folder", value: \.inbox).width(min: 70, ideal: 90)
                    TableColumn("Size") { record in
                        Text(Format.bytes(record.size))
                    }
                    .width(min: 60, ideal: 70)
                    TableColumn("Note") { record in
                        Text(note(record)).foregroundStyle(.secondary)
                    }
                    .width(min: 90, ideal: 130)
                }
                .searchable(text: $search, prompt: "File or folder")
            }
        }
        .navigationTitle("Transfers")
        .navigationSubtitle(model.status.map { "\(Format.files($0.totals.lifetimeDeliveredFiles)), \(Format.bytes($0.totals.lifetimeDeliveredBytes)) in total" } ?? "")
        .task(id: model.status?.totals.lifetimeDeliveredFiles) { await model.refreshHistory() }
    }

    private func note(_ record: HistoryRecord) -> String {
        var notes: [String] = []
        if record.existing == true { notes.append("was already there") }
        if record.conflict == true, let name = record.destName {
            notes.append("saved as \(Format.folderName(name))")
        }
        return notes.joined(separator: ", ")
    }
}
