// Copyright (C) 2016 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at http://mozilla.org/MPL/2.0/.

// Adapted for uploady from Syncthing v2.2.0, lib/fs/filesystem.go (Event,
// EventType, ErrWatchNotSupported) and lib/fs/basicfs.go
// (WatchEventOutsideRootError).

// Package stwatch provides native, recursive filesystem watching and event
// aggregation. It is a minimal adaptation of the corresponding parts of
// Syncthing (https://syncthing.net), which are licensed under the MPL-2.0.
// See the header of each file for its upstream origin and the changes made.
package stwatch

import (
	"errors"
	"fmt"
)

// Event is a filesystem event for a path relative to the watched root.
type Event struct {
	Name string
	Type EventType
}

// EventType distinguishes removals from all other changes.
type EventType int

const (
	NonRemove EventType = 1 + iota
	Remove
	Mixed // Should probably not be necessary to be used in filesystem interface implementation
)

// Merge returns Mixed, except if evType and other are the same and not Mixed.
func (evType EventType) Merge(other EventType) EventType {
	return evType | other
}

func (evType EventType) String() string {
	switch evType {
	case NonRemove:
		return "non-remove"
	case Remove:
		return "remove"
	case Mixed:
		return "mixed"
	default:
		panic("bug: Unknown event type")
	}
}

// ErrWatchNotSupported is returned by Watch when native watching is not
// available on this platform or in this build.
var ErrWatchNotSupported = errors.New("watching is not supported")

// EventOutsideRootError is sent on the error channel when the notification
// backend reports a path outside the watched root.
type EventOutsideRootError struct{ msg string }

func (e *EventOutsideRootError) Error() string {
	return e.msg
}

// IgnoreFunc reports whether the path rel (relative to the watched root,
// using OS path separators) is ignored, and whether, if it is a directory,
// the whole subtree below it can be skipped.
type IgnoreFunc func(rel string) (ignored, skipDir bool)

// Debug, if set before any watch is started, receives debug output.
var Debug func(msg string)

func debugln(args ...any) {
	if Debug != nil {
		Debug(fmt.Sprintln(args...))
	}
}

func debugf(format string, args ...any) {
	if Debug != nil {
		Debug(fmt.Sprintf(format, args...))
	}
}
