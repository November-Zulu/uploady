// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package fsid captures the identity of a local file so that later
// observations can establish whether it is still the very same, unmodified
// file.
package fsid

import (
	"fmt"
	"os"
)

// Fingerprint identifies one version of one file.
//
// Dev and Ino identify the file object, so a file that was replaced by a
// different one of the same name, size and modification time is detected.
// CtimeNS is the inode change time: the kernel updates it on every write,
// truncate, rename or attribute change and it cannot be set from user space,
// which makes it a far stronger modification signal than the modification
// time alone.
type Fingerprint struct {
	Dev     uint64 `json:"dev"`
	Ino     uint64 `json:"ino"`
	Size    int64  `json:"size"`
	MtimeNS int64  `json:"mtime_ns"`
	CtimeNS int64  `json:"ctime_ns"`
}

// FromFileInfo builds a Fingerprint from the result of a stat call.
func FromFileInfo(fi os.FileInfo) Fingerprint {
	fp := Fingerprint{
		Size:    fi.Size(),
		MtimeNS: fi.ModTime().UnixNano(),
	}
	fillPlatform(&fp, fi)
	return fp
}

// Equal reports whether both fingerprints describe the same unmodified file.
func (f Fingerprint) Equal(o Fingerprint) bool {
	return f == o
}

// SameFile reports whether both fingerprints describe the same file object
// with the same size and modification time, ignoring the inode change time.
// It is used after uploady itself renamed the file, which updates the change
// time.
func (f Fingerprint) SameFile(o Fingerprint) bool {
	return f.Dev == o.Dev && f.Ino == o.Ino && f.Size == o.Size && f.MtimeNS == o.MtimeNS
}

// IsZero reports whether the fingerprint is unset.
func (f Fingerprint) IsZero() bool {
	return f == Fingerprint{}
}

func (f Fingerprint) String() string {
	return fmt.Sprintf("dev=%d ino=%d size=%d mtime=%d ctime=%d", f.Dev, f.Ino, f.Size, f.MtimeNS, f.CtimeNS)
}
