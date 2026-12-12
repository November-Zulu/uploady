// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package fsid

import (
	"os"
	"syscall"
)

func fillPlatform(fp *Fingerprint, fi os.FileInfo) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		fp.Dev = uint64(st.Dev)
		fp.Ino = uint64(st.Ino)
		fp.CtimeNS = int64(st.Ctimespec.Sec)*1e9 + int64(st.Ctimespec.Nsec)
	}
}
