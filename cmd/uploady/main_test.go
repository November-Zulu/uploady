// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setup creates an inbox, a destination and a configuration.
func setup(t *testing.T) (cfgPath, src, dst string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src, dst = filepath.Join(base, "inbox"), filepath.Join(base, "dest")
	for _, dir := range []string{src, dst} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfgPath = filepath.Join(base, "config.toml")
	text := fmt.Sprintf(`
[service]
state_dir = %q
status_socket = "/tmp/uploady-cli-test-does-not-exist.sock"
[rclone]
config = "/dev/null"
[[inbox]]
name = "cli"
source = %q
destination = %q
`, filepath.Join(base, "state"), src, dst)
	if err := os.WriteFile(cfgPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath, src, dst
}

func exec(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestUsageAndVersion(t *testing.T) {
	if code, _, stderr := exec(); code != exitUsage || !strings.Contains(stderr, "Usage:") {
		t.Errorf("no arguments: code %d, stderr %q", code, stderr)
	}
	if code, _, stderr := exec("frobnicate"); code != exitUsage || !strings.Contains(stderr, "unknown command") {
		t.Errorf("unknown command: code %d, stderr %q", code, stderr)
	}
	if code, stdout, _ := exec("help"); code != exitOK || !strings.Contains(stdout, "dry-run") {
		t.Errorf("help: code %d", code)
	}
	code, stdout, _ := exec("version")
	if code != exitOK || !strings.Contains(stdout, "uploady") || !strings.Contains(stdout, "Syncthing") {
		t.Errorf("version: code %d, output %q", code, stdout)
	}
	if code, _, _ := exec("validate", "--no-such-flag"); code != exitUsage {
		t.Errorf("bad flag: code %d, want %d", code, exitUsage)
	}
}

func TestValidate(t *testing.T) {
	cfgPath, src, _ := setup(t)
	code, stdout, stderr := exec("validate", "--config", cfgPath, "--probe")
	if code != exitOK || !strings.Contains(stdout, "configuration is valid") {
		t.Fatalf("validate: code %d\n%s\n%s", code, stdout, stderr)
	}

	// A missing source directory is an error.
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ = exec("validate", "--config", cfgPath)
	if code != exitError || !strings.Contains(stdout, "source directory") {
		t.Errorf("validate with a missing source: code %d, output %q", code, stdout)
	}

	// A broken configuration file is reported with all its problems.
	bad := filepath.Join(filepath.Dir(cfgPath), "bad.toml")
	write(t, bad, "[[inbox]]\nname = \"x\"\nsource = \"/a\"\ndestination = \"r:\"\nverify = \"nope\"\ntransfers = 0\n")
	code, _, stderr = exec("validate", "--config", bad)
	if code != exitError || !strings.Contains(stderr, "verify") || !strings.Contains(stderr, "transfers") {
		t.Errorf("validate of a broken file: code %d, stderr %q", code, stderr)
	}
	if code, _, stderr := exec("validate", "--config", "/does/not/exist.toml"); code != exitError || stderr == "" {
		t.Errorf("validate of a missing file: code %d", code)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	cfgPath, src, dst := setup(t)
	write(t, filepath.Join(src, "new.txt"), "new")
	write(t, filepath.Join(src, "sub", "same.txt"), "same")
	write(t, filepath.Join(src, "clash.txt"), "incoming")
	write(t, filepath.Join(src, "skipped.tmp"), "temporary")
	write(t, filepath.Join(dst, "sub", "same.txt"), "same")
	write(t, filepath.Join(dst, "clash.txt"), "already there")

	code, stdout, stderr := exec("dry-run", "--config", cfgPath)
	if code != exitOK {
		t.Fatalf("dry-run: code %d\n%s\n%s", code, stdout, stderr)
	}
	for _, want := range []string{
		"upload ", "new.txt",
		"already-present", "sub/same.txt",
		"upload-as-conflict-copy", "clash.conflict-",
		"3 file(s)", "1 excluded",
		"nothing was transferred or deleted",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("dry-run output does not contain %q:\n%s", want, stdout)
		}
	}
	// Nothing was touched: no upload, no deletion, no state.
	for _, name := range []string{"new.txt", "sub/same.txt", "clash.txt", "skipped.tmp"} {
		if _, err := os.Stat(filepath.Join(src, name)); err != nil {
			t.Errorf("dry-run removed %s", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dst, "new.txt")); !os.IsNotExist(err) {
		t.Error("dry-run uploaded a file")
	}
	if data, _ := os.ReadFile(filepath.Join(dst, "clash.txt")); string(data) != "already there" {
		t.Error("dry-run changed a destination file")
	}
	if _, err := os.Stat(filepath.Join(src, ".uploady")); !os.IsNotExist(err) {
		t.Error("dry-run created state inside the inbox")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(cfgPath), "state")); !os.IsNotExist(err) {
		t.Error("dry-run created the state directory")
	}

	code, stdout, _ = exec("dry-run", "--config", cfgPath, "--offline", "--json")
	if code != exitOK || !strings.Contains(stdout, `"action": "would-transfer"`) {
		t.Errorf("offline dry-run: code %d\n%s", code, stdout)
	}
	if code, _, stderr := exec("dry-run", "--config", cfgPath, "--inbox", "nope"); code != exitError || !strings.Contains(stderr, "no inbox named") {
		t.Errorf("dry-run of an unknown inbox: code %d", code)
	}
}

func TestClientCommandsWithoutService(t *testing.T) {
	cfgPath, _, _ := setup(t)
	for _, cmd := range []string{"status", "history", "reconcile", "retry"} {
		code, _, stderr := exec(cmd, "--config", cfgPath)
		if code != exitError || !strings.Contains(stderr, "not running") {
			t.Errorf("%s without a running service: code %d, stderr %q", cmd, code, stderr)
		}
	}
}
