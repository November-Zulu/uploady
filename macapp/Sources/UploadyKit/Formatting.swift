// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import Foundation

/// Formatting of the values the interface shows.
public enum Format {
    public static func bytes(_ count: Int64) -> String {
        let formatter = ByteCountFormatter()
        formatter.countStyle = .file
        return formatter.string(fromByteCount: count)
    }

    public static func speed(_ bytesPerSecond: Double) -> String {
        guard bytesPerSecond >= 1 else { return "" }
        return bytes(Int64(bytesPerSecond)) + "/s"
    }

    public static func files(_ count: Int) -> String {
        count == 1 ? "1 file" : "\(count.formatted()) files"
    }

    public static func relative(_ date: Date, now: Date = Date()) -> String {
        let formatter = RelativeDateTimeFormatter()
        formatter.unitsStyle = .abbreviated
        return formatter.localizedString(for: date, relativeTo: now)
    }

    public static func time(_ date: Date) -> String {
        date.formatted(date: .abbreviated, time: .shortened)
    }

    /// Shortens a path under the home directory to start with "~".
    public static func path(_ path: String) -> String {
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        if path == home { return "~" }
        if path.hasPrefix(home + "/") { return "~" + path.dropFirst(home.count) }
        return path
    }

    /// A destination as people read it: "share/folder on nas" for a
    /// connection, the path for a local folder.
    public static func destination(_ destination: String) -> String {
        if destination.hasPrefix("/") || destination.hasPrefix("~") {
            return path(destination)
        }
        guard let colon = destination.firstIndex(of: ":") else { return destination }
        let name = destination[..<colon]
        let rest = destination[destination.index(after: colon)...]
        return rest.isEmpty ? String(name) : "\(rest) on \(name)"
    }

    /// The last component of a path, for titles.
    public static func folderName(_ path: String) -> String {
        URL(fileURLWithPath: path).lastPathComponent
    }

    /// The duration settings of the service ("10s", "1m30s") in words.
    public static func duration(_ text: String) -> String {
        var remaining = Substring(text)
        var parts: [String] = []
        let units: [(String, String)] = [("h", "h"), ("m", "min"), ("s", "s")]
        for (suffix, label) in units {
            if let end = remaining.firstIndex(where: { String($0) == suffix }),
               !(suffix == "m" && remaining[remaining.index(after: end)...].hasPrefix("s")),
               let value = Double(remaining[..<end]), value > 0 {
                parts.append("\(value.formatted()) \(label)")
                remaining = remaining[remaining.index(after: end)...]
            }
        }
        return parts.isEmpty ? text : parts.joined(separator: " ")
    }
}
