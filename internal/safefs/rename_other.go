// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

//go:build unix && !darwin && !linux

package safefs

import "golang.org/x/sys/unix"

// No atomic no-replace rename is available; callers fall back.
func renameNoReplace(int, string, int, string) error {
	return unix.ENOTSUP
}
