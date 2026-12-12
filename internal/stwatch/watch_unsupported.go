// Copyright (C) 2016 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at http://mozilla.org/MPL/2.0/.

// Adapted for uploady from Syncthing v2.2.0, lib/fs/basicfs_watch_unsupported.go.

//go:build !(linux || (darwin && cgo && !ios) || dragonfly || freebsd || netbsd || openbsd)

package stwatch

import "context"

// Supported reports whether native filesystem watching is available in this
// build.
const Supported = false

// Watch is not available on this platform or in this build (on macOS the
// FSEvents backend requires cgo).
func Watch(_ context.Context, _ string, _ IgnoreFunc, _ bool) (<-chan Event, <-chan error, error) {
	return nil, nil, ErrWatchNotSupported
}
