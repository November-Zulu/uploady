// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import CryptoKit
import Foundation

/// Where the pieces of the background service live on this Mac.
public struct ServiceLayout: Equatable, Sendable {
    /// The launchd label of the service.
    public var label: String
    /// The installed service program. It lives outside the app bundle so
    /// that moving or updating the app does not move the program macOS
    /// privacy permissions were granted to.
    public var binary: URL
    public var configFile: URL
    public var plist: URL
    public var logFile: URL

    public init(label: String, binary: URL, configFile: URL, plist: URL, logFile: URL) {
        self.label = label
        self.binary = binary
        self.configFile = configFile
        self.plist = plist
        self.logFile = logFile
    }

    public static var standard: ServiceLayout {
        // For development and testing, UPLOADY_APP_ROOT keeps a complete,
        // separate installation under one directory, with its own launchd
        // label, so that it cannot interfere with the real one. The
        // configuration there has to set state_dir.
        if let root = ProcessInfo.processInfo.environment["UPLOADY_APP_ROOT"], !root.isEmpty {
            return ServiceLayout.contained(in: URL(fileURLWithPath: root), label: "io.github.november-zulu.uploady.agent.dev")
        }
        let home = FileManager.default.homeDirectoryForCurrentUser
        let label = "io.github.november-zulu.uploady.agent"
        return ServiceLayout(
            label: label,
            binary: home.appendingPathComponent("Library/Application Support/uploady/bin/uploady"),
            configFile: home.appendingPathComponent(".config/uploady/config.toml"),
            plist: home.appendingPathComponent("Library/LaunchAgents/\(label).plist"),
            logFile: home.appendingPathComponent("Library/Logs/uploady/uploady.log")
        )
    }
}

extension ServiceLayout {
    /// A layout with everything below one directory.
    public static func contained(in root: URL, label: String) -> ServiceLayout {
        ServiceLayout(
            label: label,
            binary: root.appendingPathComponent("bin/uploady"),
            configFile: root.appendingPathComponent("config.toml"),
            plist: root.appendingPathComponent("\(label).plist"),
            logFile: root.appendingPathComponent("uploady.log")
        )
    }
}

public enum ServiceState: Equatable, Sendable {
    /// The service has never been set up on this Mac.
    case notInstalled
    /// Installed, but not loaded or not running.
    case stopped
    case running
}

public struct ServiceError: Error, LocalizedError {
    public var message: String
    public var errorDescription: String? { message }
}

/// Installs, updates, starts and stops the background service.
///
/// The service is a launchd agent of the user: it starts at login, is
/// restarted if it exits, and keeps running when the app is closed.
public struct ServiceManager: Sendable {
    public let layout: ServiceLayout
    /// The service program shipped inside the app.
    public let bundledBinary: URL?

    public init(layout: ServiceLayout = .standard, bundledBinary: URL? = ServiceManager.findBundledBinary()) {
        self.layout = layout
        self.bundledBinary = bundledBinary
    }

    /// Looks for the service program: inside the app bundle, or, when the
    /// app is run from the source tree, where `make build` puts it.
    public static func findBundledBinary() -> URL? {
        if let override = ProcessInfo.processInfo.environment["UPLOADY_BIN"], FileManager.default.isExecutableFile(atPath: override) {
            return URL(fileURLWithPath: override)
        }
        if let bundled = Bundle.main.url(forResource: "uploady", withExtension: nil) {
            return bundled
        }
        var directory = URL(fileURLWithPath: CommandLine.arguments[0]).resolvingSymlinksInPath().deletingLastPathComponent()
        for _ in 0..<9 {
            let candidate = directory.appendingPathComponent("bin/uploady")
            if FileManager.default.isExecutableFile(atPath: candidate.path) {
                return candidate
            }
            directory.deleteLastPathComponent()
        }
        return nil
    }

    private var domain: String { "gui/\(getuid())" }
    private var target: String { "\(domain)/\(layout.label)" }

    // MARK: State

    public var isInstalled: Bool {
        FileManager.default.fileExists(atPath: layout.plist.path) && FileManager.default.isExecutableFile(atPath: layout.binary.path)
    }

    public func state() -> ServiceState {
        guard isInstalled else { return .notInstalled }
        let result = Self.run("/bin/launchctl", ["print", target])
        if result.status == 0 && result.output.contains("state = running") {
            return .running
        }
        return .stopped
    }

    /// True if the app carries a different service program than the one
    /// installed.
    public func needsUpdate() -> Bool {
        guard let bundledBinary, isInstalled,
              let bundled = Self.digest(of: bundledBinary), let installed = Self.digest(of: layout.binary) else {
            return false
        }
        return bundled != installed
    }

    static func digest(of url: URL) -> String? {
        guard let data = try? Data(contentsOf: url, options: .mappedIfSafe) else { return nil }
        return SHA256.hash(data: data).map { String(format: "%02x", $0) }.joined()
    }

    public func installedVersion() -> String? {
        guard FileManager.default.isExecutableFile(atPath: layout.binary.path) else { return nil }
        let result = Self.run(layout.binary.path, ["version"])
        guard result.status == 0, let line = result.output.split(separator: "\n").first else { return nil }
        // "uploady v1.2.3 (go1.27, darwin/arm64)"
        let parts = line.split(separator: " ")
        return parts.count >= 2 ? String(parts[1]) : nil
    }

    /// The socket of the service, as the service itself derives it from
    /// its configuration.
    public func socketPath() -> String {
        let fallback = FileManager.default.homeDirectoryForCurrentUser
            .appendingPathComponent("Library/Application Support/uploady/uploady.sock").path
        let binary = FileManager.default.isExecutableFile(atPath: layout.binary.path) ? layout.binary : bundledBinary
        guard let binary else { return fallback }
        let result = Self.run(binary.path, ["paths", "--config", layout.configFile.path])
        guard result.status == 0, let data = result.output.data(using: .utf8),
              let paths = try? JSONDecoder().decode([String: String].self, from: data),
              let socket = paths["socket"], socket != "off" else {
            return fallback
        }
        return socket
    }

    // MARK: Installing

    /// The file the service keeps the server connections in, passwords
    /// included. It is encrypted; its key is in the login keychain.
    public var connectionsFile: URL {
        layout.configFile.deletingLastPathComponent().appendingPathComponent("connections.conf")
    }

    /// The configuration a new installation starts with.
    func initialConfiguration() -> String {
        """
        # uploady configuration.
        #
        # The uploady app changes this file when you add, change or remove pairs
        # and settings. Comments and anything you add by hand are kept.

        [service]
        log_level = "info"

        [rclone]
        # The connections to your servers, with their passwords. The file is
        # encrypted with a key that is kept in your login keychain.
        config = "\(Self.tomlEscaped(connectionsFile.path))"
        keychain = true

        """
    }

    static func tomlEscaped(_ text: String) -> String {
        text.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"")
    }

    /// The launchd agent definition.
    public func plistData() throws -> Data {
        let plist: [String: Any] = [
            "Label": layout.label,
            "ProgramArguments": [layout.binary.path, "run", "--config", layout.configFile.path],
            // Start at login and restart whenever it exits: the service
            // resumes where it was after any kind of termination.
            "RunAtLoad": true,
            "KeepAlive": true,
            "ThrottleInterval": 10,
            // Time for transfers in flight to finish on logout.
            "ExitTimeOut": 90,
            "ProcessType": "Background",
            "LowPriorityIO": true,
            "Nice": 10,
            "StandardOutPath": layout.logFile.path,
            "StandardErrorPath": layout.logFile.path,
        ]
        return try PropertyListSerialization.data(fromPropertyList: plist, format: .xml, options: 0)
    }

    /// Installs or updates the service program and its agent definition,
    /// creates a configuration if there is none, and (re)starts the service.
    public func install() throws {
        guard let bundledBinary else {
            throw ServiceError(message: "The service program is missing from the app. Build it with \"make build\".")
        }
        let files = FileManager.default
        for directory in [layout.binary, layout.configFile, layout.plist, layout.logFile].map({ $0.deletingLastPathComponent() }) {
            try files.createDirectory(at: directory, withIntermediateDirectories: true)
        }
        // Replace the program by rename, so that a running service is
        // never handed a half-written file.
        let staged = layout.binary.appendingPathExtension("new")
        try? files.removeItem(at: staged)
        try files.copyItem(at: bundledBinary, to: staged)
        try files.setAttributes([.posixPermissions: 0o755], ofItemAtPath: staged.path)
        if rename(staged.path, layout.binary.path) != 0 {
            throw ServiceError(message: "Could not install the service program: \(String(cString: strerror(errno)))")
        }
        // The configuration, the connections beside it and the log are
        // nobody else's business: the folders are private, and the files
        // are private from the moment they exist.
        for directory in [layout.configFile, layout.logFile].map({ $0.deletingLastPathComponent() }) {
            try files.setAttributes([.posixPermissions: 0o700], ofItemAtPath: directory.path)
        }
        if !files.fileExists(atPath: layout.configFile.path) {
            let staged = layout.configFile.appendingPathExtension("new")
            try? files.removeItem(at: staged)
            guard files.createFile(atPath: staged.path, contents: Data(initialConfiguration().utf8), attributes: [.posixPermissions: 0o600]) else {
                throw ServiceError(message: "Could not write the configuration to \(layout.configFile.path).")
            }
            if rename(staged.path, layout.configFile.path) != 0 {
                throw ServiceError(message: "Could not write the configuration: \(String(cString: strerror(errno)))")
            }
        } else {
            // One written by an earlier version, or by hand.
            try? files.setAttributes([.posixPermissions: 0o600], ofItemAtPath: layout.configFile.path)
        }
        // launchd creates the log readable by everyone unless it exists.
        if !files.fileExists(atPath: layout.logFile.path) {
            _ = files.createFile(atPath: layout.logFile.path, contents: nil, attributes: [.posixPermissions: 0o600])
        } else {
            try? files.setAttributes([.posixPermissions: 0o600], ofItemAtPath: layout.logFile.path)
        }
        try plistData().write(to: layout.plist, options: .atomic)
        try restartAgent()
    }

    /// Loads the agent, replacing a loaded one.
    private func restartAgent() throws {
        _ = Self.run("/bin/launchctl", ["bootout", target])
        // launchd needs a moment to let go of the old instance.
        var result = Self.run("/bin/launchctl", ["bootstrap", domain, layout.plist.path])
        for _ in 0..<10 where result.status != 0 {
            Thread.sleep(forTimeInterval: 0.5)
            result = Self.run("/bin/launchctl", ["bootstrap", domain, layout.plist.path])
        }
        guard result.status == 0 else {
            throw ServiceError(message: "The service could not be started: \(result.output.trimmingCharacters(in: .whitespacesAndNewlines))")
        }
    }

    public func start() throws {
        guard isInstalled else { throw ServiceError(message: "The service is not installed.") }
        if state() == .running { return }
        try restartAgent()
    }

    /// Stops the service. It stays installed, and starts again at the next
    /// login or when started from the app.
    public func stop() {
        _ = Self.run("/bin/launchctl", ["bootout", target])
    }

    public func restart() throws {
        guard isInstalled else { throw ServiceError(message: "The service is not installed.") }
        let result = Self.run("/bin/launchctl", ["kickstart", "-k", target])
        if result.status != 0 {
            try restartAgent()
        }
    }

    /// Stops the service and removes the program and the agent definition.
    /// The configuration, the transfer journal and the log are kept.
    public func uninstall() {
        stop()
        try? FileManager.default.removeItem(at: layout.plist)
        try? FileManager.default.removeItem(at: layout.binary)
    }

    // MARK: Running tools

    public static func run(_ tool: String, _ arguments: [String]) -> (status: Int32, output: String) {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: tool)
        process.arguments = arguments
        let pipe = Pipe()
        process.standardOutput = pipe
        process.standardError = pipe
        do {
            try process.run()
        } catch {
            return (-1, error.localizedDescription)
        }
        let data = pipe.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()
        return (process.terminationStatus, String(decoding: data, as: UTF8.self))
    }
}
