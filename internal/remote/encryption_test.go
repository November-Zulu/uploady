// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package remote

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func TestIsEncryptedConfig(t *testing.T) {
	for text, want := range map[string]bool{
		"# Encrypted rclone configuration File\n\nRCLONE_ENCRYPT_V0:\nAAAA\n": true,
		"RCLONE_ENCRYPT_V0:\nAAAA\n":                                          true,
		"[nas]\ntype = smb\n":                                                 false,
		"# RCLONE_ENCRYPT_V0:\n[nas]\n":                                       false,
		"":                                                                    false,
	} {
		if got := isEncryptedConfig([]byte(text)); got != want {
			t.Errorf("isEncryptedConfig(%q) = %v, want %v", text, got, want)
		}
	}
}

// A save that was cut short must not leave an unencrypted copy of the
// connections behind, and must not lose them.
func TestTidyInterruptedSave(t *testing.T) {
	list := func(dir string) []string {
		entries, _ := os.ReadDir(dir)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		return names
	}
	for name, c := range map[string]struct {
		files map[string]string
		want  map[string]string
	}{
		"nothing to do": {
			files: map[string]string{"connections.conf": "new", "other.conf": "x", "connections.conf.bak": "x"},
			want:  map[string]string{"connections.conf": "new", "other.conf": "x", "connections.conf.bak": "x"},
		},
		"ended before the old file was moved": {
			files: map[string]string{"connections.conf": "current", "connections.conf123": "half", "connections.conf.old456": ""},
			want:  map[string]string{"connections.conf": "current"},
		},
		"ended between the two moves": {
			files: map[string]string{"connections.conf123": "new", "connections.conf.old456": "previous"},
			want:  map[string]string{"connections.conf": "previous"},
		},
		"ended before the old file was removed": {
			files: map[string]string{"connections.conf": "new", "connections.conf.old456": "previous, unencrypted"},
			want:  map[string]string{"connections.conf": "new"},
		},
		"no file at all": {
			files: map[string]string{"connections.conf.old456": ""},
			want:  map[string]string{},
		},
	} {
		dir := t.TempDir()
		for file, text := range c.files {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := tidyInterruptedSave(filepath.Join(dir, "connections.conf")); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got := list(dir)
		if len(got) != len(c.want) {
			t.Errorf("%s: left %v, want %v", name, got, c.want)
			continue
		}
		for file, text := range c.want {
			if data, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(data) != text {
				t.Errorf("%s: %s = %q, %v; want %q", name, file, data, err, text)
			}
		}
	}
	if err := tidyInterruptedSave(filepath.Join(t.TempDir(), "missing", "connections.conf")); err != nil {
		t.Errorf("a missing directory: %v", err)
	}
}
