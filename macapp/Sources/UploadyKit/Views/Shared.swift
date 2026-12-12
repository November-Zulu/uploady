// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import SwiftUI

/// The pill that says what state a pair is in, in the colours of the
/// status icons on the branding sheet.
struct ConditionBadge: View {
    var condition: PairCondition

    var color: Color {
        switch condition {
        case .idle: return Brand.accent
        case .waiting, .connecting: return Color(nsColor: .secondaryLabelColor)
        case .transferring: return Brand.primary
        case .paused: return Brand.paused
        case .offline, .sourceUnavailable, .needsAttention: return Brand.error
        }
    }

    var body: some View {
        HStack(spacing: 5) {
            Circle().fill(color).frame(width: 7, height: 7)
            Text(condition.label).font(.caption.weight(.medium))
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 3)
        .foregroundStyle(color)
        .background(color.opacity(0.13), in: Capsule())
    }
}

/// A source and a destination, side by side with an arrow.
struct RouteLabel: View {
    var source: String
    var destination: String

    var body: some View {
        HStack(spacing: 6) {
            Text(Format.path(source)).lineLimit(1).truncationMode(.middle)
            Image(systemName: "arrow.right").font(.caption).foregroundStyle(.tertiary)
            Text(Format.destination(destination)).lineLimit(1).truncationMode(.middle)
        }
        .font(.callout)
        .foregroundStyle(.secondary)
    }
}

/// A note with an icon: a warning, a problem or a confirmation.
struct Callout: View {
    enum Kind { case info, warning, problem, good }
    var kind: Kind
    var text: String

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Image(systemName: symbol).foregroundStyle(color)
            Text(text).fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
        }
        .font(.callout)
        .padding(10)
        .background(color.opacity(0.1), in: RoundedRectangle(cornerRadius: 8))
    }

    private var symbol: String {
        switch kind {
        case .info: return "info.circle.fill"
        case .warning: return "exclamationmark.triangle.fill"
        case .problem: return "xmark.octagon.fill"
        case .good: return "checkmark.circle.fill"
        }
    }

    private var color: Color {
        switch kind {
        case .info: return Brand.primary
        case .warning: return Brand.paused
        case .problem: return Brand.error
        case .good: return Brand.accent
        }
    }
}

/// The verification modes, worded for people.
enum VerifyMode: String, CaseIterable, Identifiable {
    case strict, download, sample, size
    var id: String { rawValue }

    /// The check a new folder starts with. It is the default from
    /// Settings, except that for a server the built-in default, which
    /// would read every file back in full there, gives way to the spot
    /// check. A default somebody chose, stricter or not, is kept.
    static func initial(forServer: Bool, configured: String?) -> VerifyMode {
        let configured = VerifyMode(rawValue: configured ?? "") ?? .strict
        return forServer && configured == .strict ? .sample : configured
    }

    var title: String {
        switch self {
        case .strict: return "Checksum, or full comparison"
        case .download: return "Always read back and compare"
        case .sample: return "Spot check"
        case .size: return "Size and timestamp only"
        }
    }

    var explanation: String {
        switch self {
        case .strict:
            return "Compares checksums. Where the destination has none (SMB servers), every file is read back in full."
        case .download:
            return "Reads every uploaded file back and compares it. Slowest, and certain."
        case .sample:
            return "Compares size, timestamp, and the start, end and a few random blocks of each file; small files in full. Fast. Would not notice damage confined to an unsampled part of a large file."
        case .size:
            return "Compares size and timestamp. Catches missing and cut-off files, not damaged content."
        }
    }
}

enum ConflictPolicy: String, CaseIterable, Identifiable {
    case rename, hold
    var id: String { rawValue }

    var title: String {
        switch self {
        case .rename: return "Upload next to it under another name"
        case .hold: return "Keep the file here and tell me"
        }
    }
}
