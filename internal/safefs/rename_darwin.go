// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

//go:build darwin

package safefs

import "golang.org/x/sys/unix"

func renameNoReplace(oldDirFd int, oldName string, newDirFd int, newName string) error {
	return unix.RenameatxNp(oldDirFd, oldName, newDirFd, newName, unix.RENAME_EXCL)
}
