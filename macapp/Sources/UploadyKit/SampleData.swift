// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import Foundation

/// Sample data, for rendering the interface without a running service.
public enum SampleData {
    static let home = FileManager.default.homeDirectoryForCurrentUser.path

    static func inbox(_ name: String, _ source: String, _ destination: String, change: (inout InboxStatus) -> Void = { _ in }) -> InboxStatus {
        var inbox = InboxStatus(
            name: name, source: home + "/" + source, destination: destination, paused: false,
            sourceError: nil, destinationOnline: true, destinationError: nil, offlineSince: nil,
            watcher: "watching", watcherError: nil, scans: 12, lastScan: Date().addingTimeInterval(-90),
            scanProblems: 0, quarantineOrphans: 0, rescuedFiles: 0,
            settling: 0, queued: 0, active: 0, retrying: 0, held: 0, waitingForDestination: 0,
            speedBytesPerSecond: 0, deliveredFiles: 0, deliveredBytes: 0, alreadyPresent: 0, conflicts: 0,
            failedAttempts: 0, integrityFailures: 0, transfers: nil, errors: nil
        )
        change(&inbox)
        return inbox
    }

    public static var status: ServiceStatus {
        let inboxes = [
            inbox("Scans", "Documents/Scans", "office-nas:documents/scans") {
                $0.active = 1
                $0.queued = 3
                $0.deliveredFiles = 214
                $0.deliveredBytes = 1_840_000_000
                $0.speedBytesPerSecond = 11_400_000
                $0.transfers = [Transfer(file: "2026/Contract signed.pdf", size: 48_200_000, stage: "uploading",
                                         startedAt: Date().addingTimeInterval(-4), bytes: 17_800_000, percent: 37, speedBytesPerSecond: 11_400_000)]
            },
            inbox("Camera", "Pictures/Camera Import", "office-nas:media/camera") {
                $0.deliveredFiles = 1873
                $0.deliveredBytes = 61_200_000_000
            },
            inbox("Invoices", "Desktop/Invoices", "/Volumes/Archive/Invoices") {
                $0.paused = true
                $0.queued = 12
                $0.deliveredFiles = 40
                $0.deliveredBytes = 9_300_000
            },
            inbox("Renders", "Movies/Renders", "studio:projects/renders") {
                $0.destinationOnline = false
                $0.destinationError = "dial tcp 10.0.4.12:445: connect: no route to host"
                $0.waitingForDestination = 2
                $0.offlineSince = Date().addingTimeInterval(-1300)
            },
            inbox("Reports", "Documents/Reports", "office-nas:documents/reports") {
                $0.held = 1
                $0.deliveredFiles = 57
                $0.deliveredBytes = 112_000_000
            },
        ]
        let totals = Totals(
            queueDepth: 19, settling: 0, queued: 15, active: 1, retrying: 0, held: 1, waitingForDestination: 2,
            speedBytesPerSecond: 11_400_000, deliveredFiles: 2184, deliveredBytes: 63_161_300_000,
            failedAttempts: 2, integrityFailures: 0, lifetimeDeliveredFiles: 9412, lifetimeDeliveredBytes: 412_000_000_000
        )
        return ServiceStatus(version: "v1.0.0", startedAt: Date().addingTimeInterval(-86_400 * 3), uptimeSeconds: 86_400 * 3,
                             healthy: false, reasons: nil, maxTransfers: 4, totals: totals, inboxes: inboxes)
    }

    public static var attention: [AttentionItem] {
        [
            AttentionItem(id: "1", pair: "Reports", kind: "held", title: "File is held back",
                          detail: "A different file already exists at the destination as “Q3 summary.xlsx” and this folder is set to keep such files here. Resolve it at the destination, then retry.",
                          file: "Q3 summary.xlsx", path: home + "/Documents/Reports/Q3 summary.xlsx", actions: ["retry"]),
            AttentionItem(id: "2", pair: "Renders", kind: "destination-unreachable", title: "Destination cannot be reached",
                          detail: "dial tcp 10.0.4.12:445: connect: no route to host. Files wait in the source folder and are delivered when it is back.",
                          file: nil, path: nil, actions: []),
            AttentionItem(id: "3", pair: "Scans", kind: "rescued", title: "A changed file was kept aside",
                          detail: "This source file changed in the instant it was being removed and could not be put back because a new file had taken its name. It is intact. Restoring moves it back into the folder so that it is uploaded.",
                          file: ".uploady/rescued/3f9a-notes.txt", path: home + "/Documents/Scans/.uploady/rescued/3f9a-notes.txt", actions: ["restore"]),
        ]
    }

    public static var connections: [StorageConnection] {
        [
            StorageConnection(name: "office-nas", type: "smb", host: "nas.office.example", user: "scanner", domain: nil, port: nil, usable: true),
            StorageConnection(name: "studio", type: "smb", host: "10.0.4.12", user: "render", domain: "STUDIO", port: nil, usable: true),
        ]
    }

    public static var settings: ServiceSettings {
        ServiceSettings(
            maxTransfers: 4, bwlimit: "5M",
            defaults: ["verify": .string("strict"), "on_conflict": .string("rename"), "stable_for": .string("10s")],
            configFile: home + "/.config/uploady/config.toml", stateDir: home + "/Library/Application Support/uploady",
            rcloneConfig: home + "/.config/uploady/connections.conf", backends: "local, smb", version: "v1.0.0",
            connectionsEncrypted: true
        )
    }

    public static var permissions: Permissions {
        Permissions(fullDiskAccess: "denied", executable: home + "/Library/Application Support/uploady/bin/uploady", pairs: [
            PairAccess(pair: "Scans", source: home + "/Documents/Scans", readable: false, writable: false, protected: true, error: "operation not permitted"),
            PairAccess(pair: "Camera", source: home + "/Pictures/Camera Import", readable: true, writable: true, protected: nil, error: nil),
            PairAccess(pair: "Renders", source: home + "/Movies/Renders", readable: true, writable: true, protected: nil, error: nil),
        ])
    }

    public static var history: [HistoryRecord] {
        let names = ["2026/Contract signed.pdf", "IMG_4410.CR3", "IMG_4409.CR3", "Invoice 2291.pdf", "final_v3.mov", "Q2 summary.xlsx", "IMG_4408.CR3", "notes.txt"]
        return names.enumerated().map { index, name in
            HistoryRecord(inbox: ["Scans", "Camera", "Camera", "Invoices", "Renders", "Reports", "Camera", "Scans"][index], file: name,
                          size: [48_200_000, 31_400_000, 30_900_000, 182_000, 2_840_000_000, 412_000, 31_100_000, 2_100][index],
                          destName: index == 5 ? "Q2 summary.conflict-3fa9c1d2e4b1.xlsx" : name, conflict: index == 5 ? true : nil,
                          existing: index == 7 ? true : nil, verifyMethod: "sample", completedAt: Date().addingTimeInterval(Double(-index) * 1900 - 60))
        }
    }

    public static var preview: PairResult {
        PairResult(
            pair: Pair(name: "Scans", source: home + "/Documents/Scans", destination: "office-nas:documents/scans", paused: false,
                       settings: [:], overrides: [], status: nil),
            created: false, warnings: nil,
            preview: Preview(files: 312, bytes: 1_240_000_000, excluded: 2, skippedSpecial: 0, examples: nil, destinationReachable: true, destinationError: nil)
        )
    }

    /// A model filled with sample data and not connected to anything.
    @MainActor
    public static func model(link: Link = .connected, empty: Bool = false) -> AppModel {
        let model = AppModel(live: false)
        model.link = link
        guard link == .connected else { return model }
        var status = SampleData.status
        if empty {
            status.inboxes = []
            status.healthy = true
        } else {
            model.attention = attention
            model.history = history
        }
        model.status = status
        model.connections = connections
        model.settings = settings
        model.permissions = permissions
        return model
    }
}
