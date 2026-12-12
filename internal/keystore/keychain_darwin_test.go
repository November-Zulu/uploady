// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

//go:build darwin

package keystore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// This test writes to, reads from and deletes from the login Keychain of
// the user running it, under a service name of its own. It runs only when
// UPLOADY_KEYCHAIN_TEST=1.
func TestKeychain(t *testing.T) {
	if os.Getenv("UPLOADY_KEYCHAIN_TEST") != "1" {
		t.Skip("UPLOADY_KEYCHAIN_TEST is not set; skipping the test against the real Keychain")
	}
	store := Keychain(fmt.Sprintf("Uploady-test-%d", os.Getpid()), `connections "key" \ with odd characters`).(keychain)
	t.Cleanup(func() { _ = store.Delete() })

	if _, err := store.Get(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get without an item = %v, want ErrNotFound", err)
	}
	key, err := store.Create()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(); err != nil || got != key {
		t.Fatalf("Get did not return the stored key (%v)", err)
	}
	if _, err := store.Create(); err == nil {
		t.Error("Create replaced an existing item")
	}
	if got, _ := store.Get(); got != key {
		t.Error("the stored key changed")
	}
	if err := store.Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete = %v, want ErrNotFound", err)
	}
}

// fakeTool puts a script in the place of the security tool.
func fakeTool(t *testing.T, script string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "security")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldTool, oldTimeout := securityTool, keychainTimeout
	securityTool = path
	t.Cleanup(func() { securityTool, keychainTimeout = oldTool, oldTimeout })
}

// A Keychain that does not answer, as a locked one may not, must not hold
// up the service for ever.
func TestKeychainCallsEnd(t *testing.T) {
	fakeTool(t, "sleep 30")
	keychainTimeout = 300 * time.Millisecond
	store := Keychain("Uploady-test", "nobody")
	start := time.Now()
	_, err := store.Get()
	if err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("Get with a tool that hangs: %v", err)
	}
	if _, err := store.Create(); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("Create with a tool that hangs: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("the calls took %s", elapsed)
	}
}

// Whatever the tool prints, the key does not end up in an error, which is
// what gets logged.
func TestKeychainErrorsDoNotContainTheKey(t *testing.T) {
	// A tool that repeats what it is given and fails.
	fakeTool(t, `echo "security: unknown command:"; cat; echo "$@" >&2; exit 1`)
	_, err := Keychain("Uploady-test", "nobody").Create()
	if err == nil {
		t.Fatal("Create succeeded with a failing tool")
	}
	if regexp.MustCompile(`[A-Za-z0-9+/]{43}=`).MatchString(err.Error()) {
		t.Errorf("the error contains the key: %v", err)
	}
	if !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("the error does not say what the tool said: %v", err)
	}

	// A tool that fails without a word still yields an error that says
	// something.
	fakeTool(t, "exit 3")
	if _, err := Keychain("Uploady-test", "nobody").Get(); err == nil || strings.HasSuffix(strings.TrimSpace(err.Error()), ":") {
		t.Errorf("Get with a silent failing tool: %v", err)
	}
}
