// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package fsid

import "os"

// On platforms without a known stat layout only size and modification time
// are available.
func fillPlatform(_ *Fingerprint, _ os.FileInfo) {}
