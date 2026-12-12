// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import XCTest
@testable import UploadyKit

/// Where the tests find things.
enum TestEnvironment {
    /// The root of the repository.
    static let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()

    /// The service program, built by "make build".
    static var binary: URL { root.appendingPathComponent("bin/uploady") }

    /// A fresh directory with a short path: unix socket paths are limited.
    static func scratch(_ name: String) throws -> URL {
        let url = URL(fileURLWithPath: "/tmp/uploady-\(name)-\(UUID().uuidString.prefix(8))")
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
        return url.resolvingSymlinksInPath()
    }

    /// The SMB test server, from the file named by UPLOADY_SMB_TEST_ENV
    /// (lines SMBTEST_USER, SMBTEST_PASSWORD, SMBTEST_SHARE=//server/share).
    static var smb: (host: String, user: String, password: String, share: String)? {
        guard let path = ProcessInfo.processInfo.environment["UPLOADY_SMB_TEST_ENV"],
              let text = try? String(contentsOfFile: path, encoding: .utf8) else { return nil }
        var values: [String: String] = [:]
        for line in text.split(separator: "\n") {
            let parts = line.split(separator: "=", maxSplits: 1)
            if parts.count == 2 { values[String(parts[0])] = String(parts[1]) }
        }
        guard let location = values["SMBTEST_SHARE"], let user = values["SMBTEST_USER"], let password = values["SMBTEST_PASSWORD"] else { return nil }
        let parts = location.replacingOccurrences(of: "smb:", with: "").split(separator: "/", omittingEmptySubsequences: true)
        guard parts.count >= 2 else { return nil }
        return (String(parts[0]), user, password, String(parts[1]))
    }
}

/// A service started for a test, with its own directories.
final class TestService {
    let base: URL
    let api: UploadyAPI
    private let process = Process()

    init() throws {
        try XCTSkipUnless(FileManager.default.isExecutableFile(atPath: TestEnvironment.binary.path),
                          "the service is not built; run \"make build\" first")
        base = try TestEnvironment.scratch("app")
        let socket = base.appendingPathComponent("s.sock").path
        let config = """
        [service]
        state_dir = "\(base.path)/state"
        status_socket = "\(socket)"
        [rclone]
        config = "\(base.path)/rclone.conf"
        [defaults]
        stable_for = "100ms"
        watch_delay = "50ms"
        retry_min = "100ms"
        retry_max = "300ms"
        probe_interval = "1s"
        """
        let configFile = base.appendingPathComponent("config.toml")
        try Data(config.utf8).write(to: configFile)
        process.executableURL = TestEnvironment.binary
        process.arguments = ["run", "--config", configFile.path]
        process.standardOutput = FileHandle(forWritingAtPath: "/dev/null")
        process.standardError = FileHandle(forWritingAtPath: "/dev/null")
        try process.run()
        api = UploadyAPI(socketPath: socket)
    }

    func waitUntilReady() async throws {
        for _ in 0..<100 {
            if (try? await api.status()) != nil { return }
            try await Task.sleep(nanoseconds: 100_000_000)
        }
        XCTFail("the service did not come up")
    }

    func directory(_ name: String) throws -> String {
        let url = base.appendingPathComponent(name)
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
        return url.path
    }

    func stop() {
        process.terminate()
        process.waitUntilExit()
        try? FileManager.default.removeItem(at: base)
    }
}

func eventually(_ what: String, timeout: TimeInterval = 20, _ condition: () async throws -> Bool) async throws {
    let deadline = Date().addingTimeInterval(timeout)
    while Date() < deadline {
        if try await condition() { return }
        try await Task.sleep(nanoseconds: 100_000_000)
    }
    XCTFail("timed out waiting for \(what)")
}

/// The API client against a real service: everything the app does.
final class LiveServiceTests: XCTestCase {
    var service: TestService!

    override func setUp() async throws {
        service = try TestService()
        try await service.waitUntilReady()
    }

    override func tearDown() {
        service?.stop()
    }

    func testPairLifecycle() async throws {
        let api = service.api
        let source = try service.directory("Scans to file")
        let destination = try service.directory("dest")
        try Data("already here".utf8).write(to: URL(fileURLWithPath: source + "/a.txt"))

        var status = try await api.status()
        XCTAssertTrue(status.inboxes.isEmpty)
        XCTAssertTrue(status.healthy)

        // Preview, as the review step of the add flow does.
        let request = PairRequest(source: source, destination: destination, settings: ["verify": .string("sample")])
        let preview = try await api.previewPair(request)
        XCTAssertEqual(preview.preview?.files, 1)
        XCTAssertEqual(preview.preview?.bytes, 12)
        XCTAssertEqual(preview.preview?.destinationReachable, true)
        XCTAssertEqual(preview.created, false)

        let created = try await api.addPair(request)
        let name = created.pair.name
        XCTAssertEqual(name, "Scans-to-file")
        XCTAssertEqual(created.pair.settings["verify"]?.stringValue, "sample")
        XCTAssertEqual(created.pair.overrides, ["verify"])

        try await eventually("the file to be delivered") {
            FileManager.default.fileExists(atPath: destination + "/a.txt") && !FileManager.default.fileExists(atPath: source + "/a.txt")
        }
        status = try await api.status()
        XCTAssertEqual(status.inboxes.count, 1)
        XCTAssertEqual(status.inboxes[0].source, source)
        try await eventually("the delivery to be counted") { try await api.status().inboxes[0].deliveredFiles == 1 }

        let history = try await api.history()
        XCTAssertEqual(history.count, 1)
        XCTAssertEqual(history[0].file, "a.txt")
        XCTAssertEqual(history[0].verifyMethod, "sample")
        XCTAssertNotNil(history[0].completedAt)

        // Pause, change, resume.
        try await api.setPaused(true, pair: name)
        var pair = try await api.pair(name)
        XCTAssertTrue(pair.paused)
        XCTAssertEqual(pair.status?.condition, .paused)
        _ = try await api.updatePair(name, PairPatch(settings: ["on_conflict": .string("hold"), "verify": .null]))
        pair = try await api.pair(name)
        XCTAssertEqual(pair.settings["on_conflict"]?.stringValue, "hold")
        XCTAssertEqual(pair.settings["verify"]?.stringValue, "strict")
        XCTAssertEqual(pair.overrides, ["on_conflict"])
        XCTAssertTrue(pair.paused, "changing settings must not resume a paused pair")
        try await api.setPaused(false)
        try await api.rescan(pair: name)
        try await api.retry()

        // What the service refuses arrives as reasons for people.
        do {
            _ = try await api.addPair(PairRequest(source: source, destination: destination))
            XCTFail("adding the same folder twice must fail")
        } catch let APIError.rejected(status, _, problems) {
            XCTAssertEqual(status, 400)
            XCTAssertFalse(problems.isEmpty)
        }
        do {
            _ = try await api.pair("no such pair")
            XCTFail("expected an error")
        } catch let APIError.rejected(status, _, _) {
            XCTAssertEqual(status, 404)
        }

        let removal = try await api.removePair(name)
        XCTAssertEqual(removal.result, "removed")
        status = try await api.status()
        XCTAssertTrue(status.inboxes.isEmpty)
    }

    func testSettingsPermissionsAndAttention() async throws {
        let api = service.api
        let source = try service.directory("in")
        let destination = try service.directory("out")
        try Data("there".utf8).write(to: URL(fileURLWithPath: destination + "/clash.txt"))
        try Data("different".utf8).write(to: URL(fileURLWithPath: source + "/clash.txt"))

        var settings = try await api.settings()
        XCTAssertEqual(settings.maxTransfers, 4)
        XCTAssertEqual(settings.bwlimit, "")
        XCTAssertEqual(settings.defaults["stable_for"]?.stringValue, "100ms")
        XCTAssertEqual(settings.backends, "local, smb")
        let result = try await api.updateSettings(SettingsPatch(maxTransfers: 2, bwlimit: "5M", defaults: ["on_conflict": .string("hold")]))
        XCTAssertEqual(result.settings.maxTransfers, 2)
        XCTAssertEqual(result.settings.bwlimit, "5M")
        settings = try await api.settings()
        XCTAssertEqual(settings.defaults["on_conflict"]?.stringValue, "hold")
        _ = try await api.updateSettings(SettingsPatch(bwlimit: ""))
        settings = try await api.settings()
        XCTAssertEqual(settings.bwlimit, "")

        _ = try await api.addPair(PairRequest(name: "p", source: source, destination: destination))
        let permissions = try await api.permissions()
        XCTAssertEqual(permissions.pairs.count, 1)
        XCTAssertTrue(permissions.pairs[0].readable && permissions.pairs[0].writable)
        XCTAssertTrue(["granted", "denied", "unknown"].contains(permissions.fullDiskAccess))
        XCTAssertFalse(permissions.executable.isEmpty)

        // The default "hold" makes the clash an attention item.
        var items: [AttentionItem] = []
        try await eventually("the held file to be listed") {
            items = try await api.attention()
            return items.count == 1
        }
        XCTAssertEqual(items[0].kind, "held")
        XCTAssertEqual(items[0].file, "clash.txt")
        XCTAssertEqual(items[0].actions, ["retry"])
        try FileManager.default.removeItem(atPath: destination + "/clash.txt")
        let resolution = try await api.resolve(items[0], action: "retry")
        XCTAssertFalse(resolution.result.isEmpty)
        try await eventually("the held file to be delivered") {
            (try? String(contentsOfFile: destination + "/clash.txt", encoding: .utf8)) == "different"
        }
    }

    func testEventStreamFollowsChanges() async throws {
        let api = service.api
        let source = try service.directory("in")
        let destination = try service.directory("out")
        final class Box: @unchecked Sendable {
            let lock = NSLock()
            var statuses: [ServiceStatus] = []
            var stop = false
            func add(_ status: ServiceStatus) { lock.lock(); statuses.append(status); lock.unlock() }
            var all: [ServiceStatus] { lock.lock(); defer { lock.unlock() }; return statuses }
        }
        let box = Box()
        let follower = Thread {
            try? api.followStatus(shouldStop: { box.stop }) { box.add($0) }
        }
        follower.start()
        defer { box.stop = true }

        try await eventually("the first snapshot") { !box.all.isEmpty }
        _ = try await api.addPair(PairRequest(name: "live", source: source, destination: destination))
        try await eventually("the new pair in the stream") { box.all.last?.inboxes.first?.name == "live" }
        try Data("x".utf8).write(to: URL(fileURLWithPath: source + "/x.txt"))
        try await eventually("the delivery in the stream") { box.all.last?.inboxes.first?.deliveredFiles == 1 }
        try await api.setPaused(true)
        try await eventually("the pause in the stream") { box.all.last?.allPaused == true }
    }

    /// The whole workflow of the app against a real SMB server.
    func testSMBWorkflow() async throws {
        guard let smb = TestEnvironment.smb else {
            throw XCTSkip("UPLOADY_SMB_TEST_ENV is not set")
        }
        let api = service.api
        let wrong = try await api.testSMB(SMBParams(host: smb.host, user: smb.user, password: smb.password + "x"))
        XCTAssertFalse(wrong.ok)
        XCTAssertFalse((wrong.error ?? "").contains(smb.password))
        let test = try await api.testSMB(SMBParams(host: smb.host, user: smb.user, password: smb.password))
        XCTAssertTrue(test.ok, test.error ?? "")
        XCTAssertTrue(test.folders?.contains(smb.share) ?? false)

        let connection = try await api.createSMB(SMBParams(name: "nas", host: smb.host, user: smb.user, password: smb.password))
        XCTAssertEqual(connection.name, "nas")
        XCTAssertTrue(connection.usable)
        let saved = try await api.connections()
        XCTAssertEqual(saved.map(\.name), ["nas"])
        let saved2 = try await api.testConnection("nas")
        XCTAssertTrue(saved2.ok)

        let shares = try await api.folders(connection: "nas", path: "")
        XCTAssertTrue(shares.contains(smb.share))
        let folder = "\(smb.share)/uploady-test-\(UUID().uuidString.prefix(8))"
        try await api.makeFolder(connection: "nas", path: folder + "/in box")
        let inside = try await api.folders(connection: "nas", path: folder)
        XCTAssertEqual(inside, ["in box"])

        let source = try service.directory("Scans")
        try Data(repeating: 7, count: 300_000).write(to: URL(fileURLWithPath: source + "/scan.pdf"))
        let request = PairRequest(source: source, destination: Destination.remote(connection: "nas", path: folder + "/in box").spec,
                                  settings: ["verify": .string("sample")])
        let preview = try await api.previewPair(request)
        XCTAssertEqual(preview.preview?.files, 1)
        XCTAssertEqual(preview.preview?.destinationReachable, true)
        let created = try await api.addPair(request)
        try await eventually("the file to arrive on the server", timeout: 40) {
            try await api.status().inboxes.first?.deliveredFiles == 1
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: source + "/scan.pdf"))
        let history = try await api.history()
        XCTAssertEqual(history.first?.verifyMethod, "sample")

        // A connection in use cannot be removed.
        do {
            try await api.deleteConnection("nas")
            XCTFail("expected a conflict")
        } catch let APIError.rejected(status, _, _) {
            XCTAssertEqual(status, 409)
        }
        // Clean up on the server: point a throwaway pair at the test folder
        // is not needed; the Go tests purge. Here, remove pair and
        // connection, and leave the (small) test folder to the purge of
        // the Go suite's naming convention.
        _ = try await api.removePair(created.pair.name)
        try await api.deleteConnection("nas")
        let none = try await api.connections()
        XCTAssertTrue(none.isEmpty)
    }
}
