// Copyright (C) 2016 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at http://mozilla.org/MPL/2.0/.

// Adapted for uploady from Syncthing v2.2.0,
// lib/fs/basicfs_watch_eventtypes_darwin.go (package renamed).

//go:build darwin && cgo && !ios

package stwatch

import "github.com/syncthing/notify"

const (
	subEventMask = notify.Create | notify.Remove | notify.Write | notify.Rename | notify.FSEventsInodeMetaMod | notify.FSEventsXattrMod
	// FSEventsChangeOwner fires on permission change
	permEventMask = notify.FSEventsChangeOwner
	rmEventMask   = notify.Remove | notify.Rename
)

func reachedMaxUserWatches(_ error) bool {
	return false
}
