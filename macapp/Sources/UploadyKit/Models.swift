// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import Foundation

// The data the uploady service exchanges through its API. The property names
// follow Swift conventions; CodingKeys map them onto the JSON of the
// service. Keys are spelled out rather than converted automatically,
// because automatic conversion would also rewrite the keys of the settings
// dictionaries, which are setting names.

/// A JSON value of a kind that is not known in advance: the value of a
/// setting.
public enum JSONValue: Codable, Equatable, Sendable {
    case string(String)
    case bool(Bool)
    case number(Double)
    case strings([String])
    case null

    public init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() {
            self = .null
        } else if let value = try? container.decode(Bool.self) {
            self = .bool(value)
        } else if let value = try? container.decode(Double.self) {
            self = .number(value)
        } else if let value = try? container.decode(String.self) {
            self = .string(value)
        } else if let value = try? container.decode([String].self) {
            self = .strings(value)
        } else {
            throw DecodingError.dataCorruptedError(in: container, debugDescription: "unsupported JSON value")
        }
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        switch self {
        case .string(let value): try container.encode(value)
        case .bool(let value): try container.encode(value)
        case .number(let value):
            if value == value.rounded(), abs(value) < 1e15 {
                try container.encode(Int64(value))
            } else {
                try container.encode(value)
            }
        case .strings(let value): try container.encode(value)
        case .null: try container.encodeNil()
        }
    }

    public var stringValue: String? {
        if case .string(let value) = self { return value }
        return nil
    }

    public var boolValue: Bool? {
        if case .bool(let value) = self { return value }
        return nil
    }

    public var intValue: Int? {
        if case .number(let value) = self { return Int(value) }
        return nil
    }

    public var stringsValue: [String]? {
        if case .strings(let value) = self { return value }
        return nil
    }
}

// MARK: - Status

public struct ServiceStatus: Codable, Equatable, Sendable {
    public var version: String
    public var startedAt: Date
    public var uptimeSeconds: Int
    public var healthy: Bool
    public var reasons: [String]?
    public var maxTransfers: Int
    public var totals: Totals
    public var inboxes: [InboxStatus]

    enum CodingKeys: String, CodingKey {
        case version, healthy, reasons, totals, inboxes
        case startedAt = "started_at"
        case uptimeSeconds = "uptime_seconds"
        case maxTransfers = "max_transfers"
    }

    /// True if every pair is paused (and there is at least one).
    public var allPaused: Bool { !inboxes.isEmpty && inboxes.allSatisfy(\.paused) }
    public var anyPaused: Bool { inboxes.contains(where: \.paused) }
    public var anyOffline: Bool { inboxes.contains { !$0.destinationOnline && $0.destinationError != nil } }
}

public struct Totals: Codable, Equatable, Sendable {
    public var queueDepth: Int
    public var settling: Int
    public var queued: Int
    public var active: Int
    public var retrying: Int
    public var held: Int
    public var waitingForDestination: Int
    public var speedBytesPerSecond: Double
    public var deliveredFiles: Int
    public var deliveredBytes: Int64
    public var failedAttempts: Int
    public var integrityFailures: Int
    public var lifetimeDeliveredFiles: Int
    public var lifetimeDeliveredBytes: Int64

    enum CodingKeys: String, CodingKey {
        case settling, queued, active, retrying, held
        case queueDepth = "queue_depth"
        case waitingForDestination = "waiting_for_destination"
        case speedBytesPerSecond = "speed_bytes_per_second"
        case deliveredFiles = "delivered_files"
        case deliveredBytes = "delivered_bytes"
        case failedAttempts = "failed_attempts"
        case integrityFailures = "integrity_failures"
        case lifetimeDeliveredFiles = "lifetime_delivered_files"
        case lifetimeDeliveredBytes = "lifetime_delivered_bytes"
    }
}

public struct InboxStatus: Codable, Equatable, Identifiable, Sendable {
    public var id: String { name }
    public var name: String
    public var source: String
    public var destination: String
    public var paused: Bool
    public var sourceError: String?
    public var destinationOnline: Bool
    public var destinationError: String?
    public var offlineSince: Date?
    public var watcher: String
    public var watcherError: String?
    public var scans: Int
    public var lastScan: Date?
    public var scanProblems: Int
    public var quarantineOrphans: Int
    public var rescuedFiles: Int
    public var settling: Int
    public var queued: Int
    public var active: Int
    public var retrying: Int
    public var held: Int
    public var waitingForDestination: Int
    public var speedBytesPerSecond: Double
    public var deliveredFiles: Int
    public var deliveredBytes: Int64
    public var alreadyPresent: Int
    public var conflicts: Int
    public var failedAttempts: Int
    public var integrityFailures: Int
    public var transfers: [Transfer]?
    public var errors: [FileError]?

    enum CodingKeys: String, CodingKey {
        case name, source, destination, paused, watcher, scans, settling, queued, active, retrying, held, conflicts, transfers, errors
        case sourceError = "source_error"
        case destinationOnline = "destination_online"
        case destinationError = "destination_error"
        case offlineSince = "offline_since"
        case watcherError = "watcher_error"
        case lastScan = "last_scan"
        case scanProblems = "scan_problems"
        case quarantineOrphans = "quarantine_orphans"
        case rescuedFiles = "rescued_files"
        case waitingForDestination = "waiting_for_destination"
        case speedBytesPerSecond = "speed_bytes_per_second"
        case deliveredFiles = "delivered_files"
        case deliveredBytes = "delivered_bytes"
        case alreadyPresent = "already_present"
        case failedAttempts = "failed_attempts"
        case integrityFailures = "integrity_failures"
    }

    /// Files known and not yet delivered.
    public var pending: Int { settling + queued + active + retrying + held + waitingForDestination }

    /// What state the pair is in, for display.
    public var condition: PairCondition {
        if sourceError != nil { return .sourceUnavailable }
        if paused { return .paused }
        if !destinationOnline { return destinationError == nil ? .connecting : .offline }
        if held > 0 || quarantineOrphans > 0 || rescuedFiles > 0 || scanProblems > 0 { return .needsAttention }
        if active > 0 { return .transferring }
        if pending > 0 { return .waiting }
        return .idle
    }
}

public enum PairCondition: Equatable, Sendable {
    case idle, waiting, transferring, paused, connecting, offline, sourceUnavailable, needsAttention

    public var label: String {
        switch self {
        case .idle: return "Up to date"
        case .waiting: return "Waiting"
        case .transferring: return "Uploading"
        case .paused: return "Paused"
        case .connecting: return "Connecting"
        case .offline: return "Destination offline"
        case .sourceUnavailable: return "Folder unavailable"
        case .needsAttention: return "Needs attention"
        }
    }
}

public struct Transfer: Codable, Equatable, Identifiable, Sendable {
    public var id: String { file }
    public var file: String
    public var size: Int64
    public var stage: String
    public var startedAt: Date
    public var bytes: Int64
    public var percent: Int
    public var speedBytesPerSecond: Double

    enum CodingKeys: String, CodingKey {
        case file, size, stage, bytes, percent
        case startedAt = "started_at"
        case speedBytesPerSecond = "speed_bytes_per_second"
    }

    public var stageLabel: String {
        switch stage {
        case "hashing": return "Reading"
        case "checking-destination": return "Checking destination"
        case "uploading": return "Uploading"
        case "verifying": return "Verifying"
        case "committing": return "Finishing"
        default: return "Waiting"
        }
    }
}

public struct FileError: Codable, Equatable, Identifiable, Sendable {
    public var id: String { file }
    public var file: String
    public var errorClass: String
    public var error: String
    public var attempts: Int
    public var held: Bool
    public var nextRetry: Date?

    enum CodingKeys: String, CodingKey {
        case file, error, attempts, held
        case errorClass = "class"
        case nextRetry = "next_retry"
    }
}

// MARK: - Pairs

public struct Pair: Codable, Equatable, Identifiable, Sendable {
    public var id: String { name }
    public var name: String
    public var source: String
    public var destination: String
    public var paused: Bool
    public var settings: [String: JSONValue]
    public var overrides: [String]
    public var status: InboxStatus?
}

public struct PairRequest: Codable, Sendable {
    public var name: String?
    public var source: String
    public var destination: String
    public var paused: Bool
    public var settings: [String: JSONValue]?

    public init(name: String? = nil, source: String, destination: String, paused: Bool = false, settings: [String: JSONValue]? = nil) {
        self.name = name
        self.source = source
        self.destination = destination
        self.paused = paused
        self.settings = settings
    }
}

public struct PairPatch: Codable, Sendable {
    public var destination: String?
    public var paused: Bool?
    public var settings: [String: JSONValue]?

    public init(destination: String? = nil, paused: Bool? = nil, settings: [String: JSONValue]? = nil) {
        self.destination = destination
        self.paused = paused
        self.settings = settings
    }

    // Absent fields must be left out, not sent as null: a null setting
    // means "restore the default".
    public func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encodeIfPresent(destination, forKey: .destination)
        try container.encodeIfPresent(paused, forKey: .paused)
        try container.encodeIfPresent(settings, forKey: .settings)
    }
}

public struct Preview: Codable, Equatable, Sendable {
    public var files: Int
    public var bytes: Int64
    public var excluded: Int
    public var skippedSpecial: Int
    public var examples: [String]?
    public var destinationReachable: Bool
    public var destinationError: String?

    enum CodingKeys: String, CodingKey {
        case files, bytes, excluded, examples
        case skippedSpecial = "skipped_special"
        case destinationReachable = "destination_reachable"
        case destinationError = "destination_error"
    }
}

public struct PairResult: Codable, Sendable {
    public var pair: Pair
    public var created: Bool?
    public var warnings: [String]?
    public var preview: Preview?
}

public struct RemovalResult: Codable, Sendable {
    public var result: String
    public var leftover: [String]?
}

// MARK: - Settings

public struct ServiceSettings: Codable, Equatable, Sendable {
    public var maxTransfers: Int
    public var bwlimit: String
    public var defaults: [String: JSONValue]
    public var configFile: String
    public var stateDir: String
    public var rcloneConfig: String
    public var backends: String
    public var version: String
    /// True if the saved connections, with their passwords, are encrypted
    /// on disk.
    public var connectionsEncrypted: Bool
    /// Why the saved connections cannot be used, if they cannot.
    public var connectionsProblem: String?

    public init(maxTransfers: Int, bwlimit: String, defaults: [String: JSONValue], configFile: String, stateDir: String,
                rcloneConfig: String, backends: String, version: String,
                connectionsEncrypted: Bool = false, connectionsProblem: String? = nil) {
        self.maxTransfers = maxTransfers
        self.bwlimit = bwlimit
        self.defaults = defaults
        self.configFile = configFile
        self.stateDir = stateDir
        self.rcloneConfig = rcloneConfig
        self.backends = backends
        self.version = version
        self.connectionsEncrypted = connectionsEncrypted
        self.connectionsProblem = connectionsProblem
    }

    enum CodingKeys: String, CodingKey {
        case bwlimit, defaults, backends, version
        case maxTransfers = "max_transfers"
        case configFile = "config_file"
        case stateDir = "state_dir"
        case rcloneConfig = "rclone_config"
        case connectionsEncrypted = "connections_encrypted"
        case connectionsProblem = "connections_problem"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        maxTransfers = try c.decode(Int.self, forKey: .maxTransfers)
        bwlimit = try c.decode(String.self, forKey: .bwlimit)
        defaults = try c.decode([String: JSONValue].self, forKey: .defaults)
        configFile = try c.decode(String.self, forKey: .configFile)
        stateDir = try c.decode(String.self, forKey: .stateDir)
        rcloneConfig = try c.decode(String.self, forKey: .rcloneConfig)
        backends = try c.decode(String.self, forKey: .backends)
        version = try c.decode(String.self, forKey: .version)
        connectionsEncrypted = try c.decodeIfPresent(Bool.self, forKey: .connectionsEncrypted) ?? false
        connectionsProblem = try c.decodeIfPresent(String.self, forKey: .connectionsProblem)
    }
}

struct SettingsEnvelope: Codable {
    var settings: ServiceSettings
}

public struct SettingsPatch: Codable, Sendable {
    public var maxTransfers: Int?
    public var bwlimit: String?
    public var defaults: [String: JSONValue]?

    public init(maxTransfers: Int? = nil, bwlimit: String? = nil, defaults: [String: JSONValue]? = nil) {
        self.maxTransfers = maxTransfers
        self.bwlimit = bwlimit
        self.defaults = defaults
    }

    enum CodingKeys: String, CodingKey {
        case bwlimit, defaults
        case maxTransfers = "max_transfers"
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encodeIfPresent(maxTransfers, forKey: .maxTransfers)
        try container.encodeIfPresent(bwlimit, forKey: .bwlimit)
        try container.encodeIfPresent(defaults, forKey: .defaults)
    }
}

public struct SettingsResult: Codable, Sendable {
    public var settings: ServiceSettings
    public var restartRequired: [String]?

    enum CodingKeys: String, CodingKey {
        case settings
        case restartRequired = "restart_required"
    }
}

// MARK: - Connections

public struct StorageConnection: Codable, Equatable, Identifiable, Hashable, Sendable {
    public var id: String { name }
    public var name: String
    public var type: String
    public var host: String?
    public var user: String?
    public var domain: String?
    public var port: String?
    public var usable: Bool
}

struct ConnectionsEnvelope: Codable {
    var remotes: [StorageConnection]
}

struct ConnectionEnvelope: Codable {
    var remote: StorageConnection
}

public struct SMBParams: Codable, Equatable, Sendable {
    public var name: String?
    public var host: String
    public var user: String?
    public var password: String?
    public var domain: String?
    public var port: String?

    public init(name: String? = nil, host: String, user: String? = nil, password: String? = nil, domain: String? = nil, port: String? = nil) {
        self.name = name
        self.host = host
        self.user = user
        self.password = password
        self.domain = domain
        self.port = port
    }
}

public struct ConnectionTest: Codable, Equatable, Sendable {
    public var ok: Bool
    public var error: String?
    public var folders: [String]?
}

struct FoldersEnvelope: Codable {
    var folders: [String]
}

// MARK: - Attention, permissions, history

public struct AttentionItem: Codable, Equatable, Identifiable, Sendable {
    public var id: String
    public var pair: String
    public var kind: String
    public var title: String
    public var detail: String
    public var file: String?
    public var path: String?
    public var actions: [String]

    public func actionLabel(_ action: String) -> String {
        switch action {
        case "retry": return "Retry Now"
        case "restore": return "Move Back into Folder"
        case "rescan": return "Scan Now"
        case "restart": return "Restart the Service"
        default: return action.capitalized
        }
    }
}

struct AttentionEnvelope: Codable {
    var items: [AttentionItem]
}

public struct Resolution: Codable, Sendable {
    public var result: String
    public var restoredAs: String?

    enum CodingKeys: String, CodingKey {
        case result
        case restoredAs = "restored_as"
    }
}

public struct Permissions: Codable, Equatable, Sendable {
    public var fullDiskAccess: String
    public var executable: String
    public var pairs: [PairAccess]

    enum CodingKeys: String, CodingKey {
        case executable, pairs
        case fullDiskAccess = "full_disk_access"
    }
}

public struct PairAccess: Codable, Equatable, Identifiable, Sendable {
    public var id: String { pair }
    public var pair: String
    public var source: String
    public var readable: Bool
    public var writable: Bool
    public var protected: Bool?
    public var error: String?
}

public struct HistoryRecord: Codable, Equatable, Identifiable, Sendable {
    public var id: String { "\(inbox)/\(file)/\(completedAt?.timeIntervalSince1970 ?? 0)" }
    public var inbox: String
    public var file: String
    public var size: Int64
    public var destName: String?
    public var conflict: Bool?
    public var existing: Bool?
    public var verifyMethod: String?
    public var completedAt: Date?

    enum CodingKeys: String, CodingKey {
        case inbox, size, conflict, existing
        case file = "rel"
        case destName = "dest_name"
        case verifyMethod = "verify_method"
        case completedAt = "completed_at"
    }
}

struct HistoryEnvelope: Codable {
    var transfers: [HistoryRecord]
}

/// The body of an error response.
struct APIErrorBody: Codable {
    var error: String
    var problems: [String]?
}

// MARK: - Coding

public enum UploadyJSON {
    /// A decoder for the responses of the service. Go writes times in
    /// RFC 3339 with as many fractional digits as it needs, or none.
    public static let decoder: JSONDecoder = {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .custom { decoder in
            let container = try decoder.singleValueContainer()
            let text = try container.decode(String.self)
            if let date = parseDate(text) {
                return date
            }
            throw DecodingError.dataCorruptedError(in: container, debugDescription: "not an RFC 3339 time: \(text)")
        }
        return decoder
    }()

    public static let encoder = JSONEncoder()

    static func parseDate(_ text: String) -> Date? {
        let withFraction = ISO8601DateFormatter()
        withFraction.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let date = withFraction.date(from: text) {
            return date
        }
        let plain = ISO8601DateFormatter()
        plain.formatOptions = [.withInternetDateTime]
        if let date = plain.date(from: text) {
            return date
        }
        // More than three fractional digits: cut them down to three.
        if let dot = text.firstIndex(of: "."),
           let zone = text[dot...].firstIndex(where: { $0 == "Z" || $0 == "+" || $0 == "-" }) {
            let fraction = text[text.index(after: dot)..<zone].prefix(3)
            return withFraction.date(from: text[..<dot] + "." + fraction + text[zone...])
        }
        return nil
    }
}
