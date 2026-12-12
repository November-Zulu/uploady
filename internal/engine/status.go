// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package engine

import (
	"time"

	"github.com/November-Zulu/uploady/internal/remote"
)

// Status is a snapshot of the whole service, as served by the status API.
type Status struct {
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
	UptimeS   int64     `json:"uptime_seconds"`
	// Healthy is true when every inbox can read its source and reach its
	// destination, and nothing needs manual attention.
	Healthy bool     `json:"healthy"`
	Reasons []string `json:"reasons,omitempty"`

	MaxTransfers int           `json:"max_transfers"`
	Totals       Totals        `json:"totals"`
	Inboxes      []InboxStatus `json:"inboxes"`
}

// Totals aggregates all inboxes.
type Totals struct {
	// QueueDepth is the number of files known and not yet delivered.
	QueueDepth int `json:"queue_depth"`
	Settling   int `json:"settling"`
	Queued     int `json:"queued"`
	Active     int `json:"active"`
	Retrying   int `json:"retrying"`
	Held       int `json:"held"`
	// WaitingOnline is the number of files queued for an unreachable
	// destination.
	WaitingOnline int `json:"waiting_for_destination"`

	// SpeedBps is the current upload throughput in bytes per second.
	SpeedBps float64 `json:"speed_bytes_per_second"`

	// Since the service started.
	Delivered         int64 `json:"delivered_files"`
	DeliveredBytes    int64 `json:"delivered_bytes"`
	Failures          int64 `json:"failed_attempts"`
	IntegrityFailures int64 `json:"integrity_failures"`

	// Over the lifetime of the journal.
	LifetimeFiles int64 `json:"lifetime_delivered_files"`
	LifetimeBytes int64 `json:"lifetime_delivered_bytes"`
}

// InboxStatus describes one inbox.
type InboxStatus struct {
	Name        string `json:"name"`
	Source      string `json:"source"`
	Destination string `json:"destination"`

	// Paused inboxes find and count their files but start no transfers.
	Paused bool `json:"paused"`

	// SourceError is set while the source directory cannot be used.
	SourceError string `json:"source_error,omitempty"`

	Online           bool       `json:"destination_online"`
	DestinationError string     `json:"destination_error,omitempty"`
	OfflineSince     *time.Time `json:"offline_since,omitempty"`

	Watcher      string `json:"watcher"`
	WatcherError string `json:"watcher_error,omitempty"`

	Scans          int64      `json:"scans"`
	LastScan       *time.Time `json:"last_scan,omitempty"`
	LastScanMillis int64      `json:"last_scan_ms"`
	// SkippedSpecial counts symbolic links and other non-regular files
	// seen, and ignored, by the last scan.
	SkippedSpecial int `json:"skipped_special"`
	// ScanProblems counts the entries the last scan could not read, or
	// whose names cannot be transferred (they are not valid UTF-8). These
	// files stay in the inbox.
	ScanProblems       int      `json:"scan_problems"`
	ScanProblemSamples []string `json:"scan_problem_samples,omitempty"`
	// Orphans counts unknown files in the commit quarantine. Any value
	// other than zero needs manual attention.
	Orphans int `json:"quarantine_orphans"`
	// Rescued counts source files kept aside in .uploady/rescued because
	// they changed while being removed and could not be put back. They
	// need manual attention too.
	Rescued int `json:"rescued_files"`

	Settling      int `json:"settling"`
	Queued        int `json:"queued"`
	Active        int `json:"active"`
	Retrying      int `json:"retrying"`
	Held          int `json:"held"`
	WaitingOnline int `json:"waiting_for_destination"`

	SpeedBps float64 `json:"speed_bytes_per_second"`

	Delivered         int64 `json:"delivered_files"`
	DeliveredBytes    int64 `json:"delivered_bytes"`
	AlreadyPresent    int64 `json:"already_present"`
	Conflicts         int64 `json:"conflicts"`
	Failures          int64 `json:"failed_attempts"`
	IntegrityFailures int64 `json:"integrity_failures"`
	ChangedDuring     int64 `json:"changed_during_transfer"`

	Transfers []Transfer  `json:"transfers,omitempty"`
	Errors    []FileError `json:"errors,omitempty"`
}

// Transfer is a file being processed right now.
type Transfer struct {
	File      string    `json:"file"`
	Size      int64     `json:"size"`
	Stage     string    `json:"stage"`
	StartedAt time.Time `json:"started_at"`
	Bytes     int64     `json:"bytes"`
	Percent   int       `json:"percent"`
	SpeedBps  float64   `json:"speed_bytes_per_second"`
}

// FileError is a file whose last attempt failed.
type FileError struct {
	File      string     `json:"file"`
	Class     string     `json:"class"`
	Error     string     `json:"error"`
	Attempts  int        `json:"attempts"`
	Held      bool       `json:"held"`
	NextRetry *time.Time `json:"next_retry,omitempty"`
}

// maxListed bounds the per-inbox lists in a status snapshot.
const maxListed = 100

// snapshot fills st from the running inbox.
func (i *Inbox) snapshot(st *InboxStatus) {
	st.Rescued = len(i.stranded().Rescued)

	// rclone's statistics provide the progress of the uploads in flight.
	stats := remote.Stats(i.statsGroup())
	st.SpeedBps = stats.SpeedBps

	i.mu.Lock()
	defer i.mu.Unlock()
	st.Online = i.online
	st.DestinationError = i.destErr
	if !i.offlineSince.IsZero() {
		t := i.offlineSince
		st.OfflineSince = &t
	}
	st.Watcher, st.WatcherError = i.watchState, i.watchErr
	st.Scans = i.scans
	if !i.lastScan.IsZero() {
		t := i.lastScan
		st.LastScan = &t
	}
	st.LastScanMillis = i.lastScanDur.Milliseconds()
	st.SkippedSpecial = i.specials
	st.ScanProblems = i.problems
	st.ScanProblemSamples = append([]string(nil), i.problemSamples...)
	st.Orphans = i.orphans

	st.Delivered += i.stats.delivered
	st.DeliveredBytes += i.stats.deliveredBytes
	st.AlreadyPresent += i.stats.existing
	st.Conflicts += i.stats.conflicts
	st.Failures += i.stats.failures
	st.IntegrityFailures += i.stats.integrityFailures
	st.ChangedDuring += i.stats.changedDuring

	for rel, en := range i.files {
		switch en.phase {
		case phaseSettling:
			st.Settling++
		case phaseQueued:
			st.Queued++
		case phaseActive:
			st.Active++
			if len(st.Transfers) < maxListed {
				tr := Transfer{File: rel, Size: en.fp.Size, Stage: en.stage, StartedAt: en.started}
				if p, ok := stats.Transfers[rel]; ok && en.stage == StageUploading {
					tr.Bytes, tr.Percent, tr.SpeedBps = p.Bytes, p.Percent, p.SpeedBps
				}
				st.Transfers = append(st.Transfers, tr)
			}
		case phaseBackoff:
			switch {
			case en.waitOnline:
				st.WaitingOnline++
			case en.held:
				st.Held++
			default:
				st.Retrying++
			}
			if len(st.Errors) < maxListed && !en.waitOnline {
				fe := FileError{File: rel, Class: en.class, Error: en.lastErr, Attempts: en.attempts, Held: en.held}
				if !en.nextTry.IsZero() {
					t := en.nextTry
					fe.NextRetry = &t
				}
				st.Errors = append(st.Errors, fe)
			}
		}
	}
}
