// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package keystore

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNewKeyIs256RandomBits(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		key, err := NewKey()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := base64.StdEncoding.DecodeString(key)
		if err != nil || len(raw) != 32 {
			t.Fatalf("key is not 32 bytes of base64: %q (%v)", key, err)
		}
		if seen[key] {
			t.Fatal("the same key was generated twice")
		}
		seen[key] = true
	}
}

func TestFileStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "key")
	store := File(path)
	if _, err := store.Get(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get without a key = %v, want ErrNotFound", err)
	}
	key, err := store.Create()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(); err != nil || got != key {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("key file mode = %v (%v), want 0600", fi.Mode().Perm(), err)
	}
	// A key that exists is never replaced.
	if _, err := store.Create(); err == nil {
		t.Error("Create replaced an existing key")
	}
	if got, _ := store.Get(); got != key {
		t.Error("the key changed")
	}
}
