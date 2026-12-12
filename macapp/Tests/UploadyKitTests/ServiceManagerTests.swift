// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import XCTest
@testable import UploadyKit

/// The installer against the real launchd, with a contained installation
/// under its own label, so that it cannot touch a real one.
final class ServiceManagerTests: XCTestCase {
    func testAgentDefinition() throws {
        let layout = ServiceLayout.contained(in: URL(fileURLWithPath: "/tmp/x"), label: "io.github.november-zulu.uploady.agent.test")
        let manager = ServiceManager(layout: layout, bundledBinary: nil)
        let plist = try PropertyListSerialization.propertyList(from: try manager.plistData(), format: nil) as? [String: Any]
        XCTAssertEqual(plist?["Label"] as? String, "io.github.november-zulu.uploady.agent.test")
        XCTAssertEqual(plist?["ProgramArguments"] as? [String], ["/tmp/x/bin/uploady", "run", "--config", "/tmp/x/config.toml"])
        XCTAssertEqual(plist?["KeepAlive"] as? Bool, true)
        XCTAssertEqual(plist?["RunAtLoad"] as? Bool, true)
        XCTAssertEqual(manager.state(), .notInstalled)
        XCTAssertFalse(manager.needsUpdate())
        XCTAssertThrowsError(try manager.install(), "installing without a program to install must fail")
    }

    func testStandardLayout() {
        let layout = ServiceLayout.standard
        if ProcessInfo.processInfo.environment["UPLOADY_APP_ROOT"] == nil {
            XCTAssertEqual(layout.label, "io.github.november-zulu.uploady.agent")
            XCTAssertTrue(layout.plist.path.hasSuffix("Library/LaunchAgents/io.github.november-zulu.uploady.agent.plist"))
            XCTAssertTrue(layout.configFile.path.hasSuffix(".config/uploady/config.toml"))
        }
    }

    func testInstallStartStopUninstall() async throws {
        try XCTSkipUnless(FileManager.default.isExecutableFile(atPath: TestEnvironment.binary.path),
                          "the service is not built; run \"make build\" first")
        let root = try TestEnvironment.scratch("svc")
        let label = "io.github.november-zulu.uploady.agent.test-\(ProcessInfo.processInfo.processIdentifier)"
        let layout = ServiceLayout.contained(in: root, label: label)
        let manager = ServiceManager(layout: layout, bundledBinary: TestEnvironment.binary)
        addTeardownBlock {
            manager.uninstall()
            try? FileManager.default.removeItem(at: root)
        }
        // A contained installation needs its state inside the directory.
        try Data("[service]\nstate_dir = \"\(root.path)/state\"\n[rclone]\nconfig = \"\(root.path)/rclone.conf\"\n".utf8)
            .write(to: layout.configFile)

        XCTAssertEqual(manager.state(), .notInstalled)
        try manager.install()
        XCTAssertTrue(manager.isInstalled)
        XCTAssertFalse(manager.needsUpdate())
        XCTAssertNotNil(manager.installedVersion())
        // The existing configuration was kept.
        XCTAssertTrue(try String(contentsOf: layout.configFile, encoding: .utf8).contains("state_dir"))

        let socket = manager.socketPath()
        XCTAssertEqual(socket, root.path + "/state/uploady.sock")
        let api = UploadyAPI(socketPath: socket)
        try await eventually("the installed service to answer") { (try? await api.status()) != nil }
        XCTAssertEqual(manager.state(), .running)

        // launchd restarts it when asked, and it answers again.
        let before = try await api.status().startedAt
        try manager.restart()
        try await eventually("the service to come back after a restart") {
            guard let status = try? await api.status() else { return false }
            return status.startedAt > before
        }

        // A different program in the app is an update.
        let other = root.appendingPathComponent("other")
        try Data("#!/bin/sh\nexit 0\n".utf8).write(to: other)
        XCTAssertTrue(ServiceManager(layout: layout, bundledBinary: other).needsUpdate())

        manager.stop()
        try await eventually("the service to stop") { manager.state() == .stopped }
        do {
            _ = try await api.status()
            XCTFail("the stopped service still answers")
        } catch {
            XCTAssertEqual(error as? APIError, .notRunning)
        }
        try manager.start()
        try await eventually("the service to start again") { (try? await api.status()) != nil }

        manager.uninstall()
        XCTAssertEqual(manager.state(), .notInstalled)
        XCTAssertFalse(FileManager.default.fileExists(atPath: layout.plist.path))
        // Configuration and state survive an uninstall.
        XCTAssertTrue(FileManager.default.fileExists(atPath: layout.configFile.path))
    }

    /// A new installation keeps the passwords of saved servers encrypted,
    /// with the key in the login keychain, and the background service can
    /// read that key again by itself after a restart.
    func testNewInstallEncryptsSavedPasswords() async throws {
        try XCTSkipUnless(FileManager.default.isExecutableFile(atPath: TestEnvironment.binary.path),
                          "the service is not built; run \"make build\" first")
        let root = try TestEnvironment.scratch("enc")
        let label = "io.github.november-zulu.uploady.agent.test-enc-\(ProcessInfo.processInfo.processIdentifier)"
        let layout = ServiceLayout.contained(in: root, label: label)
        let manager = ServiceManager(layout: layout, bundledBinary: TestEnvironment.binary)
        let connections = manager.connectionsFile
        let keychainItem = ["-s", "Uploady", "-a", connections.path]
        addTeardownBlock {
            manager.uninstall()
            _ = ServiceManager.run("/usr/bin/security", ["delete-generic-password"] + keychainItem)
            try? FileManager.default.removeItem(at: root)
        }
        // What a new installation gets, with its state kept inside the
        // test directory.
        let initial = manager.initialConfiguration()
        XCTAssertTrue(initial.contains("keychain = true"))
        XCTAssertTrue(initial.contains("config = \"\(connections.path)\""))
        let config = initial.replacingOccurrences(of: "[service]\n", with: "[service]\nstate_dir = \"\(root.path)/state\"\n")
        XCTAssertTrue(config.contains("state_dir"))
        try Data(config.utf8).write(to: layout.configFile)

        try manager.install()
        let api = UploadyAPI(socketPath: manager.socketPath())
        try await eventually("the installed service to answer") { (try? await api.status()) != nil }

        var settings = try await api.settings()
        XCTAssertTrue(settings.connectionsEncrypted)
        XCTAssertNil(settings.connectionsProblem)
        XCTAssertEqual(settings.rcloneConfig, connections.path)

        let password = "a-password-that-must-not-be-on-disk"
        _ = try await api.createSMB(SMBParams(name: "nas", host: "nas-host.example", user: "someone", password: password))
        let stored = try String(contentsOf: connections, encoding: .utf8)
        XCTAssertTrue(stored.contains("RCLONE_ENCRYPT_V0:"), "the connections file is not encrypted")
        for secret in [password, "nas-host.example", "someone"] {
            XCTAssertFalse(stored.contains(secret), "the connections file contains \(secret)")
        }
        // Everything that says something about the user's servers and
        // files is private.
        func mode(_ url: URL) throws -> Int {
            ((try FileManager.default.attributesOfItem(atPath: url.path))[.posixPermissions] as? NSNumber)?.intValue ?? -1
        }
        XCTAssertEqual(try mode(connections), 0o600)
        XCTAssertEqual(try mode(layout.configFile), 0o600)
        XCTAssertEqual(try mode(layout.logFile), 0o600)
        XCTAssertEqual(try mode(layout.configFile.deletingLastPathComponent()), 0o700)
        // The key is in the keychain (asked for without its value).
        XCTAssertEqual(ServiceManager.run("/usr/bin/security", ["find-generic-password"] + keychainItem).status, 0)
        // Nothing of it is in the configuration or the log.
        let log = (try? String(contentsOf: layout.logFile, encoding: .utf8)) ?? ""
        XCTAssertFalse(log.contains(password))
        XCTAssertFalse(try String(contentsOf: layout.configFile, encoding: .utf8).contains(password))

        // After a restart the service unlocks the file by itself.
        let before = try await api.status().startedAt
        try manager.restart()
        try await eventually("the service to come back after a restart") {
            guard let status = try? await api.status() else { return false }
            return status.startedAt > before
        }
        let list = try await api.connections()
        XCTAssertEqual(list.map(\.name), ["nas"])
        XCTAssertEqual(list.first?.host, "nas-host.example")
        settings = try await api.settings()
        XCTAssertTrue(settings.connectionsEncrypted)
        XCTAssertNil(settings.connectionsProblem)
    }
}
