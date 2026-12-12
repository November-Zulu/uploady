// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import XCTest
@testable import UploadyKit

final class ModelTests: XCTestCase {
    func testDatesAsGoWritesThem() throws {
        struct Wrapper: Decodable { var at: Date }
        for text in [
            "2026-12-12T15:28:17Z",
            "2026-12-12T15:28:17.5Z",
            "2026-12-12T15:28:17.388+10:30",
            "2026-12-12T15:28:17.388123456+10:30",
            "2026-12-12T15:28:17.388123-08:00",
        ] {
            let decoded = try UploadyJSON.decoder.decode(Wrapper.self, from: Data("{\"at\": \"\(text)\"}".utf8))
            let components = Calendar(identifier: .gregorian).dateComponents(in: TimeZone(identifier: "UTC")!, from: decoded.at)
            XCTAssertEqual(components.year, 2026, text)
            XCTAssertEqual(components.second, 17, text)
        }
        XCTAssertThrowsError(try UploadyJSON.decoder.decode(Wrapper.self, from: Data("{\"at\": \"yesterday\"}".utf8)))
    }

    func testSettingValuesKeepTheirKeysAndTypes() throws {
        let json = #"{"stable_for": "10s", "watch": true, "transfers": 2, "exclude": ["*.iso", "a b"], "gone": null}"#
        let decoded = try UploadyJSON.decoder.decode([String: JSONValue].self, from: Data(json.utf8))
        // Setting names must arrive exactly as the service spells them.
        XCTAssertEqual(decoded["stable_for"]?.stringValue, "10s")
        XCTAssertEqual(decoded["watch"]?.boolValue, true)
        XCTAssertEqual(decoded["transfers"]?.intValue, 2)
        XCTAssertEqual(decoded["exclude"]?.stringsValue, ["*.iso", "a b"])
        XCTAssertEqual(decoded["gone"], .null)

        let encoded = try UploadyJSON.encoder.encode(["transfers": JSONValue.number(3), "verify": .string("sample"), "x": .null])
        let text = String(decoding: encoded, as: UTF8.self)
        XCTAssertTrue(text.contains("\"transfers\":3"), text)
        XCTAssertTrue(text.contains("\"verify\":\"sample\""), text)
        XCTAssertTrue(text.contains("\"x\":null"), text)
    }

    func testPatchesLeaveOutWhatIsNotChanged() throws {
        let pause = String(decoding: try UploadyJSON.encoder.encode(PairPatch(paused: true)), as: UTF8.self)
        XCTAssertEqual(pause, #"{"paused":true}"#)
        // A null setting means "restore the default" and must be sent.
        let reset = String(decoding: try UploadyJSON.encoder.encode(PairPatch(settings: ["verify": .null])), as: UTF8.self)
        XCTAssertEqual(reset, #"{"settings":{"verify":null}}"#)
        let limit = String(decoding: try UploadyJSON.encoder.encode(SettingsPatch(bwlimit: "")), as: UTF8.self)
        XCTAssertEqual(limit, #"{"bwlimit":""}"#)
    }

    func testConditions() {
        var inbox = SampleData.status.inboxes[1]
        XCTAssertEqual(inbox.condition, .idle)
        inbox.queued = 2
        XCTAssertEqual(inbox.condition, .waiting)
        inbox.active = 1
        XCTAssertEqual(inbox.condition, .transferring)
        inbox.held = 1
        XCTAssertEqual(inbox.condition, .needsAttention)
        inbox.destinationOnline = false
        XCTAssertEqual(inbox.condition, .connecting)
        inbox.destinationError = "no route"
        XCTAssertEqual(inbox.condition, .offline)
        inbox.paused = true
        XCTAssertEqual(inbox.condition, .paused)
        inbox.sourceError = "gone"
        XCTAssertEqual(inbox.condition, .sourceUnavailable)
        XCTAssertEqual(inbox.pending, 4)
    }

    func testFormatting() {
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        XCTAssertEqual(Format.path(home + "/Documents/Scans"), "~/Documents/Scans")
        XCTAssertEqual(Format.path("/Volumes/Archive"), "/Volumes/Archive")
        XCTAssertEqual(Format.destination("nas:share/folder"), "share/folder on nas")
        XCTAssertEqual(Format.destination("nas:"), "nas")
        XCTAssertEqual(Format.destination("/Volumes/Archive/x"), "/Volumes/Archive/x")
        XCTAssertEqual(Format.files(1), "1 file")
        XCTAssertEqual(Format.files(2), "2 files")
        XCTAssertEqual(Format.duration("10s"), "10 s")
        XCTAssertEqual(Format.duration("1m0s"), "1 min")
        XCTAssertEqual(Format.duration("1m30s"), "1 min 30 s")
        XCTAssertEqual(Format.duration("2h0m0s"), "2 h")
        XCTAssertEqual(Format.duration("500ms"), "500ms")
        XCTAssertEqual(Format.speed(0), "")
        XCTAssertEqual(Destination.remote(connection: "nas", path: "share/a b").spec, "nas:share/a b")
        XCTAssertEqual(Destination.local("/mnt/x").spec, "/mnt/x")
    }

    func testHTTPResponseParsing() throws {
        let response = try UnixHTTP.parse(Data("HTTP/1.0 409 Conflict\r\nContent-Type: application/json\r\n\r\n{\"error\":\"taken\"}".utf8))
        XCTAssertEqual(response.status, 409)
        XCTAssertEqual(String(decoding: response.body, as: UTF8.self), #"{"error":"taken"}"#)
        XCTAssertThrowsError(try UnixHTTP.parse(Data("garbage".utf8)))
    }

    func testNotRunningIsRecognised() async {
        let api = UploadyAPI(socketPath: "/tmp/uploady-no-such-socket-\(UUID().uuidString).sock")
        do {
            _ = try await api.status()
            XCTFail("expected an error")
        } catch {
            XCTAssertEqual(error as? APIError, .notRunning)
        }
    }

    /// A server gets the spot check only in place of the built-in default:
    /// a default somebody chose in Settings is kept.
    func testInitialVerification() {
        XCTAssertEqual(VerifyMode.initial(forServer: true, configured: nil), .sample)
        XCTAssertEqual(VerifyMode.initial(forServer: true, configured: "strict"), .sample)
        XCTAssertEqual(VerifyMode.initial(forServer: true, configured: "download"), .download)
        XCTAssertEqual(VerifyMode.initial(forServer: true, configured: "size"), .size)
        XCTAssertEqual(VerifyMode.initial(forServer: false, configured: nil), .strict)
        XCTAssertEqual(VerifyMode.initial(forServer: false, configured: "strict"), .strict)
        XCTAssertEqual(VerifyMode.initial(forServer: false, configured: "sample"), .sample)
    }
}
