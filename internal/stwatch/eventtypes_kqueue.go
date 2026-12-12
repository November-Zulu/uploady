// Copyright (C) 2016 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at http://mozilla.org/MPL/2.0/.

// Adapted for uploady from Syncthing v2.2.0,
// lib/fs/basicfs_watch_eventtypes_kqueue.go (package renamed).

//go:build dragonfly || freebsd || netbsd || openbsd

package stwatch

import "github.com/syncthing/notify"

const (
	// NoteAttrib is not only required for permissions, but also mod. time changes
	subEventMask  = notify.NoteDelete | notify.NoteWrite | notify.NoteRename | notify.Create | notify.NoteAttrib | notify.NoteExtend
	permEventMask = 0
	rmEventMask   = notify.NoteDelete | notify.NoteRename
)

func reachedMaxUserWatches(_ error) bool {
	return false
}
