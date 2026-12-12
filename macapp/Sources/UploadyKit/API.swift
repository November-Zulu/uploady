// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import Darwin
import Foundation

/// An error talking to the uploady service.
public enum APIError: Error, LocalizedError, Equatable {
    /// Nothing is listening on the socket: the service is not running.
    case notRunning
    /// The service answered with an error. `problems` lists the reasons,
    /// worded for people.
    case rejected(status: Int, message: String, problems: [String])
    case transport(String)

    public var errorDescription: String? {
        switch self {
        case .notRunning:
            return "The uploady service is not running."
        case .rejected(_, let message, let problems):
            return problems.isEmpty ? message : problems.joined(separator: "\n")
        case .transport(let message):
            return message
        }
    }
}

/// HTTP over a unix domain socket, as much of it as the API needs.
///
/// Requests are sent as HTTP/1.0: the service then answers without chunked
/// encoding and closes the connection, so a response is simply everything
/// up to the end of the stream.
enum UnixHTTP {
    struct Response {
        var status: Int
        var body: Data
    }

    static func connect(to path: String, receiveTimeout: Int) throws -> Int32 {
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else {
            throw APIError.transport("socket: \(String(cString: strerror(errno)))")
        }
        var address = sockaddr_un()
        address.sun_family = sa_family_t(AF_UNIX)
        let capacity = MemoryLayout.size(ofValue: address.sun_path)
        let bytes = Array(path.utf8)
        guard bytes.count < capacity else {
            close(fd)
            throw APIError.transport("the socket path is too long: \(path)")
        }
        withUnsafeMutableBytes(of: &address.sun_path) { buffer in
            buffer.copyBytes(from: bytes)
        }
        let length = socklen_t(MemoryLayout<sockaddr_un>.size)
        let result = withUnsafePointer(to: &address) { pointer in
            pointer.withMemoryRebound(to: sockaddr.self, capacity: 1) { Darwin.connect(fd, $0, length) }
        }
        guard result == 0 else {
            let code = errno
            close(fd)
            if code == ENOENT || code == ECONNREFUSED {
                throw APIError.notRunning
            }
            throw APIError.transport("connect: \(String(cString: strerror(code)))")
        }
        var timeout = timeval(tv_sec: receiveTimeout, tv_usec: 0)
        setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &timeout, socklen_t(MemoryLayout<timeval>.size))
        var noSigPipe: Int32 = 1
        setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &noSigPipe, socklen_t(MemoryLayout<Int32>.size))
        return fd
    }

    static func writeAll(_ fd: Int32, _ data: Data) throws {
        try data.withUnsafeBytes { (buffer: UnsafeRawBufferPointer) in
            var offset = 0
            while offset < buffer.count {
                let written = write(fd, buffer.baseAddress! + offset, buffer.count - offset)
                if written < 0 {
                    if errno == EINTR { continue }
                    throw APIError.transport("write: \(String(cString: strerror(errno)))")
                }
                offset += written
            }
        }
    }

    static func head(method: String, path: String, bodyLength: Int?) -> Data {
        var head = "\(method) \(path) HTTP/1.0\r\nHost: uploady\r\nX-Uploady-Request: 1\r\nAccept: application/json\r\n"
        if let bodyLength {
            head += "Content-Type: application/json\r\nContent-Length: \(bodyLength)\r\n"
        }
        head += "\r\n"
        return Data(head.utf8)
    }

    /// Sends one request and returns the complete response.
    static func request(socket path: String, method: String, path requestPath: String, body: Data?, timeout: Int = 150) throws -> Response {
        let fd = try connect(to: path, receiveTimeout: timeout)
        defer { close(fd) }
        try writeAll(fd, head(method: method, path: requestPath, bodyLength: body?.count))
        if let body {
            try writeAll(fd, body)
        }
        var received = Data()
        var buffer = [UInt8](repeating: 0, count: 64 * 1024)
        while true {
            let count = read(fd, &buffer, buffer.count)
            if count > 0 {
                received.append(buffer, count: count)
            } else if count == 0 {
                break
            } else if errno == EINTR {
                continue
            } else if errno == EAGAIN || errno == EWOULDBLOCK {
                throw APIError.transport("the service did not answer in time")
            } else {
                throw APIError.transport("read: \(String(cString: strerror(errno)))")
            }
        }
        return try parse(received)
    }

    static func parse(_ data: Data) throws -> Response {
        guard let separator = data.range(of: Data("\r\n\r\n".utf8)) else {
            throw APIError.transport("malformed response from the service")
        }
        let head = String(decoding: data[data.startIndex..<separator.lowerBound], as: UTF8.self)
        let statusLine = head.split(separator: "\r\n", maxSplits: 1).first.map(String.init) ?? ""
        let parts = statusLine.split(separator: " ")
        guard parts.count >= 2, let status = Int(parts[1]) else {
            throw APIError.transport("malformed response from the service")
        }
        return Response(status: status, body: Data(data[separator.upperBound...]))
    }

    /// Follows the event stream until it ends or `shouldStop` returns true.
    /// `onData` receives the payload of every event.
    static func stream(socket path: String, path requestPath: String, shouldStop: () -> Bool, onData: (Data) -> Void) throws {
        // The service sends a keep-alive every 15 s; a silence much longer
        // than that means the connection is dead.
        let fd = try connect(to: path, receiveTimeout: 45)
        defer { close(fd) }
        try writeAll(fd, head(method: "GET", path: requestPath, bodyLength: nil))
        var pending = Data()
        var buffer = [UInt8](repeating: 0, count: 64 * 1024)
        var headerDone = false
        while !shouldStop() {
            let count = read(fd, &buffer, buffer.count)
            if count == 0 {
                return
            }
            if count < 0 {
                if errno == EINTR { continue }
                throw APIError.transport("the event stream was interrupted")
            }
            pending.append(buffer, count: count)
            if !headerDone {
                guard let separator = pending.range(of: Data("\r\n\r\n".utf8)) else { continue }
                let head = String(decoding: pending[pending.startIndex..<separator.lowerBound], as: UTF8.self)
                guard head.hasPrefix("HTTP/1.") && head.split(separator: " ").dropFirst().first == "200" else {
                    throw APIError.transport("the service refused the event stream")
                }
                pending = Data(pending[separator.upperBound...])
                headerDone = true
            }
            // Events are separated by a blank line; each data line starts
            // with "data: ".
            while let newline = pending.firstIndex(of: UInt8(ascii: "\n")) {
                let line = pending[pending.startIndex..<newline]
                pending = Data(pending[pending.index(after: newline)...])
                let prefix = Data("data: ".utf8)
                if line.starts(with: prefix) {
                    onData(Data(line.dropFirst(prefix.count)))
                }
            }
        }
    }
}

/// The API of the uploady service. Every method is one request.
public final class UploadyAPI: @unchecked Sendable {
    public let socketPath: String

    public init(socketPath: String) {
        self.socketPath = socketPath
    }

    // MARK: Plumbing

    private func perform(_ method: String, _ path: String, body: Data? = nil) async throws -> Data {
        let socketPath = self.socketPath
        return try await withCheckedThrowingContinuation { continuation in
            DispatchQueue.global(qos: .userInitiated).async {
                do {
                    let response = try UnixHTTP.request(socket: socketPath, method: method, path: path, body: body)
                    guard response.status < 400 else {
                        let decoded = try? UploadyJSON.decoder.decode(APIErrorBody.self, from: response.body)
                        throw APIError.rejected(
                            status: response.status,
                            message: decoded?.error ?? "The service answered with status \(response.status).",
                            problems: decoded?.problems ?? []
                        )
                    }
                    continuation.resume(returning: response.body)
                } catch {
                    continuation.resume(throwing: error)
                }
            }
        }
    }

    private func get<T: Decodable>(_ path: String, as type: T.Type = T.self) async throws -> T {
        try UploadyJSON.decoder.decode(T.self, from: try await perform("GET", path))
    }

    private func send<T: Decodable>(_ method: String, _ path: String, as type: T.Type = T.self) async throws -> T {
        try UploadyJSON.decoder.decode(T.self, from: try await perform(method, path))
    }

    private func send<B: Encodable, T: Decodable>(_ method: String, _ path: String, body: B, as type: T.Type = T.self) async throws -> T {
        let data = try UploadyJSON.encoder.encode(body)
        return try UploadyJSON.decoder.decode(T.self, from: try await perform(method, path, body: data))
    }

    private func escape(_ component: String) -> String {
        var allowed = CharacterSet.urlPathAllowed
        allowed.remove(charactersIn: "/?#")
        return component.addingPercentEncoding(withAllowedCharacters: allowed) ?? component
    }

    private func query(_ value: String) -> String {
        var allowed = CharacterSet.urlQueryAllowed
        allowed.remove(charactersIn: "&+=?#")
        return value.addingPercentEncoding(withAllowedCharacters: allowed) ?? value
    }

    struct Empty: Codable {}
    struct Ignored: Decodable {
        init(from decoder: Decoder) throws {}
    }

    // MARK: Status

    public func status() async throws -> ServiceStatus { try await get("/v1/status") }

    public func history(limit: Int = 200) async throws -> [HistoryRecord] {
        try await get("/v1/history?limit=\(limit)", as: HistoryEnvelope.self).transfers
    }

    /// Follows the status of the service. Returns when the stream ends;
    /// throws if it cannot be opened or breaks.
    public func followStatus(shouldStop: @escaping @Sendable () -> Bool, onStatus: @escaping @Sendable (ServiceStatus) -> Void) throws {
        try UnixHTTP.stream(socket: socketPath, path: "/v1/events", shouldStop: shouldStop) { data in
            if let status = try? UploadyJSON.decoder.decode(ServiceStatus.self, from: data) {
                onStatus(status)
            }
        }
    }

    // MARK: Pairs

    public func pair(_ name: String) async throws -> Pair { try await get("/v1/inboxes/\(escape(name))") }

    /// Checks a pair without creating it and reports what it would start
    /// with.
    public func previewPair(_ request: PairRequest) async throws -> PairResult {
        try await send("POST", "/v1/inboxes?dry_run=true", body: request)
    }

    public func addPair(_ request: PairRequest) async throws -> PairResult {
        try await send("POST", "/v1/inboxes", body: request)
    }

    public func updatePair(_ name: String, _ patch: PairPatch) async throws -> PairResult {
        try await send("PATCH", "/v1/inboxes/\(escape(name))", body: patch)
    }

    public func removePair(_ name: String) async throws -> RemovalResult {
        try await send("DELETE", "/v1/inboxes/\(escape(name))")
    }

    public func setPaused(_ paused: Bool, pair name: String? = nil) async throws {
        let action = paused ? "pause" : "resume"
        let path = name.map { "/v1/inboxes/\(escape($0))/\(action)" } ?? "/v1/\(action)"
        _ = try await send("POST", path, as: Ignored.self)
    }

    public func rescan(pair name: String? = nil) async throws {
        let path = name.map { "/v1/inboxes/\(escape($0))/reconcile" } ?? "/v1/reconcile"
        _ = try await send("POST", path, as: Ignored.self)
    }

    public func retry(pair name: String? = nil) async throws {
        let path = name.map { "/v1/inboxes/\(escape($0))/retry" } ?? "/v1/retry"
        _ = try await send("POST", path, as: Ignored.self)
    }

    // MARK: Settings

    public func settings() async throws -> ServiceSettings {
        try await get("/v1/settings", as: SettingsEnvelope.self).settings
    }

    public func updateSettings(_ patch: SettingsPatch) async throws -> SettingsResult {
        try await send("PATCH", "/v1/settings", body: patch)
    }

    // MARK: Connections

    public func connections() async throws -> [StorageConnection] {
        try await get("/v1/remotes", as: ConnectionsEnvelope.self).remotes
    }

    /// Tests settings that are not saved; on success lists the shares.
    public func testSMB(_ params: SMBParams) async throws -> ConnectionTest {
        try await send("POST", "/v1/remotes/test", body: params)
    }

    public func createSMB(_ params: SMBParams) async throws -> StorageConnection {
        try await send("POST", "/v1/remotes", body: params, as: ConnectionEnvelope.self).remote
    }

    public func deleteConnection(_ name: String) async throws {
        _ = try await send("DELETE", "/v1/remotes/\(escape(name))", as: Ignored.self)
    }

    public func testConnection(_ name: String) async throws -> ConnectionTest {
        try await send("POST", "/v1/remotes/\(escape(name))/test")
    }

    public func folders(connection name: String, path: String) async throws -> [String] {
        try await get("/v1/remotes/\(escape(name))/folders?path=\(query(path))", as: FoldersEnvelope.self).folders
    }

    public func makeFolder(connection name: String, path: String) async throws {
        _ = try await send("POST", "/v1/remotes/\(escape(name))/folders", body: ["path": path], as: Ignored.self)
    }

    // MARK: Attention, permissions, service

    public func attention() async throws -> [AttentionItem] {
        try await get("/v1/attention", as: AttentionEnvelope.self).items
    }

    public func resolve(_ item: AttentionItem, action: String) async throws -> Resolution {
        try await send("POST", "/v1/attention/resolve", body: ["id": item.id, "action": action])
    }

    public func permissions() async throws -> Permissions { try await get("/v1/permissions") }

    public func restartService() async throws {
        _ = try await send("POST", "/v1/service/restart", as: Ignored.self)
    }
}
