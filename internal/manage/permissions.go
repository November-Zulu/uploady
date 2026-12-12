// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package manage

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

// Full Disk Access states.
const (
	AccessGranted       = "granted"
	AccessDenied        = "denied"
	AccessUnknown       = "unknown"
	AccessNotApplicable = "not-applicable"
)

// Permissions reports what the service process is allowed to access. On
// macOS the privacy protection is per program: it is this process, not
// whoever asks, that needs the access, which is why the check lives here.
type Permissions struct {
	// FullDiskAccess is granted, denied, unknown or not-applicable (on
	// systems without such a protection).
	FullDiskAccess string `json:"full_disk_access"`
	// Executable is the program the access has to be granted to.
	Executable string `json:"executable"`
	// Pairs reports, per pair, whether its source folder can be used.
	Pairs []PairAccess `json:"pairs"`
}

// PairAccess says whether the service can use the source folder of a pair.
type PairAccess struct {
	Pair     string `json:"pair"`
	Source   string `json:"source"`
	Readable bool   `json:"readable"`
	Writable bool   `json:"writable"`
	// Protected is set when access was refused by the privacy protection
	// of the system rather than by file permissions.
	Protected bool   `json:"protected,omitempty"`
	Error     string `json:"error,omitempty"`
}

// fullDiskAccess probes locations that macOS only lets a program with Full
// Disk Access read. There is no official way to ask; trying is the
// established method. The first location that exists decides.
func fullDiskAccess() string {
	if runtime.GOOS != "darwin" {
		return AccessNotApplicable
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return AccessUnknown
	}
	probes := []string{
		filepath.Join(home, "Library", "Application Support", "com.apple.TCC", "TCC.db"),
		filepath.Join(home, "Library", "Safari", "Bookmarks.plist"),
		filepath.Join(home, "Library", "Safari", "CloudTabs.db"),
		"/Library/Application Support/com.apple.TCC/TCC.db",
	}
	for _, probe := range probes {
		f, err := os.Open(probe)
		switch {
		case err == nil:
			_ = f.Close()
			return AccessGranted
		case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EACCES):
			return AccessDenied
		case errors.Is(err, fs.ErrNotExist):
			continue
		}
	}
	return AccessUnknown
}

// Permissions checks the access of the service process.
func (m *Manager) Permissions() Permissions {
	p := Permissions{FullDiskAccess: fullDiskAccess(), Pairs: []PairAccess{}}
	p.Executable, _ = os.Executable()
	m.mu.Lock()
	inboxes := append(m.cfg.Inboxes[:0:0], m.cfg.Inboxes...)
	m.mu.Unlock()
	for _, in := range inboxes {
		access := PairAccess{Pair: in.Name, Source: in.Source}
		// Listing the folder is what the privacy protection intercepts;
		// permission bits alone would look fine.
		dir, err := os.Open(in.Source)
		if err == nil {
			_, err = dir.Readdirnames(1)
			_ = dir.Close()
			if errors.Is(err, io.EOF) {
				err = nil // an empty folder
			}
		}
		access.Readable = err == nil
		if err != nil {
			access.Error = err.Error()
			// EPERM on a folder whose permission bits allow access is the
			// signature of the privacy protection.
			access.Protected = errors.Is(err, syscall.EPERM) && unix.Access(in.Source, unix.R_OK|unix.X_OK) == nil
		}
		access.Writable = access.Readable && unix.Access(in.Source, unix.W_OK) == nil
		p.Pairs = append(p.Pairs, access)
	}
	return p
}
