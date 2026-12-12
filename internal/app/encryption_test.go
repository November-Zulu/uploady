// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package app

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rclone/rclone/fs/config/obscure"

	"github.com/November-Zulu/uploady/internal/api"
)

// running is a daemon started for a test.
type running struct {
	cmd  *exec.Cmd
	done chan error
}

// startDaemon starts the service and waits until its API answers.
func (e *env) startDaemon(extraEnv ...string) *running {
	e.t.Helper()
	fmt.Fprintf(&e.logs, "--- daemon start\n")
	cmd := e.command("", false)
	cmd.Env = append(cmd.Env, extraEnv...)
	if err := cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	r := &running{cmd: cmd, done: make(chan error, 1)}
	go func() { r.done <- cmd.Wait() }()
	client := api.NewClient(e.socket)
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := client.Get("/v1/status", nil); err == nil {
			return r
		}
		select {
		case err := <-r.done:
			e.t.Fatalf("the service exited instead of starting: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			e.t.Fatal("the service did not come up")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (r *running) stop(t *testing.T) {
	t.Helper()
	_ = r.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-r.done:
	case <-time.After(30 * time.Second):
		_ = r.cmd.Process.Kill()
		t.Fatal("the service did not stop")
	}
}

// The saved connections, with their passwords, are encrypted at rest with a
// key that is kept elsewhere. A file from before encryption is encrypted on
// the first start; a file that cannot be decrypted is left alone and
// reported, and the service keeps running.
func TestConnectionsAreEncryptedAtRest(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "uploady-enc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	connections := filepath.Join(base, "connections.conf")
	keyFile := filepath.Join(base, "keys", "key")
	e := newEnv(t, "", fmt.Sprintf("config = %q\nkeychain = true", connections))
	withKey := envKeyFile + "=" + keyFile
	client := api.NewClient(e.socket)

	// A connections file as an installation without encryption wrote it.
	legacy := "[legacy]\ntype = smb\nhost = legacy-host.example\nuser = olduser\npass = " + obscure.MustObscure("legacy-password") + "\n"
	if err := os.WriteFile(connections, []byte(legacy), 0o644); err != nil { // as an old file may be
		t.Fatal(err)
	}

	read := func() []byte {
		t.Helper()
		data, err := os.ReadFile(connections)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	assertEncrypted := func(when string, mustNotContain ...string) {
		t.Helper()
		data := read()
		// rclone writes a comment, a blank line, the header, then one line
		// of base64.
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) != 4 || !strings.HasPrefix(lines[0], "#") || lines[2] != "RCLONE_ENCRYPT_V0:" {
			t.Fatalf("%s: the connections file is not encrypted:\n%s", when, data)
		}
		for _, secret := range mustNotContain {
			if bytes.Contains(data, []byte(secret)) {
				t.Errorf("%s: the connections file contains %q in the clear", when, secret)
			}
		}
		if fi, err := os.Stat(connections); err != nil || fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: the connections file is readable by others (%v)", when, fi.Mode().Perm())
		}
	}
	names := func() (list []string, problem string, encrypted bool) {
		t.Helper()
		var out struct {
			Remotes []struct {
				Name string `json:"name"`
				Host string `json:"host"`
			} `json:"remotes"`
			Encrypted bool   `json:"encrypted"`
			Problem   string `json:"problem"`
		}
		if code, err := client.Get("/v1/remotes", &out); err != nil || code != 200 {
			t.Fatalf("GET /v1/remotes = %d, %v", code, err)
		}
		for _, r := range out.Remotes {
			list = append(list, r.Name+"@"+r.Host)
		}
		return list, out.Problem, out.Encrypted
	}

	// First start: the old file is encrypted in place, nothing is lost.
	daemon := e.startDaemon(withKey)
	assertEncrypted("after the first start", "legacy-host.example", "olduser", "legacy-password")
	list, problem, encrypted := names()
	if fmt.Sprint(list) != "[legacy@legacy-host.example]" || problem != "" || !encrypted {
		t.Fatalf("after migration: %v, problem %q, encrypted %v", list, problem, encrypted)
	}
	key, err := os.ReadFile(keyFile)
	if err != nil || len(bytes.TrimSpace(key)) != 44 {
		t.Fatalf("no 256-bit key was created (%v)", err)
	}
	if bytes.Contains(read(), bytes.TrimSpace(key)) {
		t.Fatal("the key is stored in the file it encrypts")
	}

	// A connection saved now is encrypted from the start.
	const password = "hunter2-very-secret-password"
	var created map[string]any
	code, err := client.Send("POST", "/v1/remotes", map[string]any{"name": "nas", "host": "nas-host.example", "user": "newuser", "password": password}, &created)
	if err != nil || code != 201 {
		t.Fatalf("POST /v1/remotes = %d %v, %v", code, created, err)
	}
	assertEncrypted("after saving a connection", password, "nas-host.example", "newuser", "legacy-host.example")
	daemon.stop(t)

	// It is all there after a restart.
	daemon = e.startDaemon(withKey)
	if list, problem, _ := names(); fmt.Sprint(list) != "[legacy@legacy-host.example nas@nas-host.example]" || problem != "" {
		t.Fatalf("after a restart: %v, problem %q", list, problem)
	}
	daemon.stop(t)
	before := read()

	for _, c := range []struct {
		name   string
		break_ func()
	}{
		{"the key is gone", func() {
			if err := os.Rename(keyFile, keyFile+".away"); err != nil {
				t.Fatal(err)
			}
		}},
		{"the key is not the right one", func() {
			if err := os.WriteFile(keyFile, []byte(strings.Repeat("A", 43)+"=\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		c.break_()
		// The service must start regardless, say what is wrong, refuse to
		// save connections it could not keep, and leave the file alone.
		daemon = e.startDaemon(withKey)
		list, problem, _ := names()
		if len(list) != 0 || !strings.Contains(problem, connections) {
			t.Errorf("%s: connections %v, problem %q", c.name, list, problem)
		}
		var health api.Health
		if code, _ := client.Get("/v1/health", &health); code != 503 || !strings.Contains(strings.Join(health.Reasons, " "), "cannot be unlocked") {
			t.Errorf("%s: health = %d %+v", c.name, code, health)
		}
		var refused map[string]any
		if code, _ := client.Send("POST", "/v1/remotes", map[string]any{"name": "x", "host": "h"}, &refused); code != 409 {
			t.Errorf("%s: saving a connection = %d %v, want 409", c.name, code, refused)
		}
		var attention struct {
			Items []struct {
				Kind string `json:"kind"`
			} `json:"items"`
		}
		if _, err := client.Get("/v1/attention", &attention); err != nil || len(attention.Items) != 1 || attention.Items[0].Kind != "connections-locked" {
			t.Errorf("%s: attention = %+v, %v", c.name, attention, err)
		}
		daemon.stop(t)
		if !bytes.Equal(read(), before) {
			t.Fatalf("%s: the connections file was changed", c.name)
		}
		if _, err := os.Stat(keyFile + ".away"); err != nil {
			t.Fatalf("the original key is gone: %v", err)
		}
	}

	// With the right key back, so are the connections.
	if err := os.Rename(keyFile+".away", keyFile); err != nil {
		t.Fatal(err)
	}
	daemon = e.startDaemon(withKey)
	if list, problem, _ := names(); len(list) != 2 || problem != "" {
		t.Errorf("after restoring the key: %v, problem %q", list, problem)
	}
	daemon.stop(t)
	if strings.Contains(e.logs.String(), password) || strings.Contains(e.logs.String(), string(bytes.TrimSpace(key))) {
		t.Error("the log contains the password or the key")
	}
}

// Commands that only inspect never create a key or rewrite the file.
func TestInspectingDoesNotEncrypt(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "uploady-enc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	connections := filepath.Join(base, "connections.conf")
	keyFile := filepath.Join(base, "key")
	plain := "[nas]\ntype = smb\nhost = nas-host.example\n"
	if err := os.WriteFile(connections, []byte(plain), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, "", fmt.Sprintf("config = %q\nkeychain = true", connections))
	cmd := e.command("", true)
	cmd.Env = append(cmd.Env, envKeyFile+"="+keyFile, "UPLOADY_TEST_INSPECT=1")
	if err := cmd.Run(); err != nil {
		t.Fatalf("inspecting failed: %v", err)
	}
	if data, _ := os.ReadFile(connections); string(data) != plain {
		t.Errorf("inspecting rewrote the connections file:\n%s", data)
	}
	if _, err := os.Stat(keyFile); !os.IsNotExist(err) {
		t.Error("inspecting created a key")
	}
}

// If the connections file is changed behind the running service into
// something its key cannot decrypt, the service must not write the file
// again without encryption, and must not write over it at all: saving,
// changing and removing a connection are refused until the file is one it
// can read again.
func TestUndecryptableFileIsNeverRewrittenInTheClear(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "uploady-enc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	connections := filepath.Join(base, "connections.conf")
	keyFile := filepath.Join(base, "key")
	e := newEnv(t, "", fmt.Sprintf("config = %q\nkeychain = true", connections))
	client := api.NewClient(e.socket)
	daemon := e.startDaemon(envKeyFile + "=" + keyFile)
	defer func() { daemon.stop(t) }()

	const password = "first-secret-password"
	send := func(method, path string, body map[string]any) int {
		t.Helper()
		var out map[string]any
		code, err := client.Send(method, path, body, &out)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return code
	}
	if code := send("POST", "/v1/remotes", map[string]any{"name": "nas", "host": "nas-host.example", "user": "someone", "password": password}); code != 201 {
		t.Fatalf("saving the first connection = %d", code)
	}
	good, err := os.ReadFile(connections)
	if err != nil {
		t.Fatal(err)
	}

	// The same file with its ciphertext damaged: still an encrypted
	// configuration by its header, no longer one this key opens.
	lines := strings.Split(strings.TrimSpace(string(good)), "\n")
	payload := []byte(lines[len(lines)-1])
	for i := 40; i < 60; i++ {
		if payload[i] == 'A' {
			payload[i] = 'B'
		} else {
			payload[i] = 'A'
		}
	}
	lines[len(lines)-1] = string(payload)
	damaged := []byte(strings.Join(lines, "\n") + "\n\n")
	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(connections, damaged, 0o600); err != nil {
		t.Fatal(err)
	}

	type listing struct {
		Remotes []struct {
			Name string `json:"name"`
		} `json:"remotes"`
		Problem string `json:"problem"`
	}
	var list listing
	if _, err := client.Get("/v1/remotes", &list); err != nil {
		t.Fatal(err)
	}
	assertUntouched := func(after string) {
		t.Helper()
		data, err := os.ReadFile(connections)
		if err != nil {
			t.Fatal(err)
		}
		for _, clear := range []string{"nas-host.example", "second-host.example", "changed-host.example", "someone", "[nas]", "type = smb"} {
			if bytes.Contains(data, []byte(clear)) {
				t.Fatalf("after %s the connections file contains %q in the clear:\n%s", after, clear, data)
			}
		}
		if !bytes.Equal(data, damaged) {
			t.Fatalf("after %s the file that could not be read was written over", after)
		}
	}
	if code := send("POST", "/v1/remotes", map[string]any{"name": "second", "host": "second-host.example", "user": "someone", "password": "second-secret"}); code != 409 {
		t.Errorf("saving a connection over an unreadable file = %d, want 409", code)
	}
	assertUntouched("saving a connection")
	if code := send("PATCH", "/v1/remotes/nas", map[string]any{"host": "changed-host.example", "user": "someone"}); code != 409 {
		t.Errorf("changing a connection over an unreadable file = %d, want 409", code)
	}
	assertUntouched("changing a connection")
	if code := send("DELETE", "/v1/remotes/nas", nil); code != 409 {
		t.Errorf("removing a connection over an unreadable file = %d, want 409", code)
	}
	assertUntouched("removing a connection")

	list = listing{}
	if _, err := client.Get("/v1/remotes", &list); err != nil || list.Problem == "" {
		t.Errorf("the problem is not reported: %+v, %v", list, err)
	}
	var health api.Health
	if code, _ := client.Get("/v1/health", &health); code != 503 {
		t.Errorf("health = %d %+v, want 503", code, health)
	}

	// With the file it can read back in place the service carries on,
	// without a restart, and still encrypts.
	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(connections, good, 0o600); err != nil {
		t.Fatal(err)
	}
	list = listing{}
	if _, err := client.Get("/v1/remotes", &list); err != nil || list.Problem != "" || len(list.Remotes) != 1 || list.Remotes[0].Name != "nas" {
		t.Fatalf("after the file was restored: %+v, %v", list, err)
	}
	if code := send("POST", "/v1/remotes", map[string]any{"name": "second", "host": "second-host.example", "user": "someone", "password": "second-secret"}); code != 201 {
		t.Fatalf("saving a connection after the file was restored = %d", code)
	}
	data, _ := os.ReadFile(connections)
	if !strings.Contains(string(data), "RCLONE_ENCRYPT_V0:") || bytes.Contains(data, []byte("second-host.example")) {
		t.Fatalf("after the file was restored a save is not encrypted:\n%s", data)
	}
	if code, _ := client.Get("/v1/health", &health); code != 200 {
		t.Errorf("health after the file was restored = %d %+v", code, health)
	}
}

// A key store that cannot be used, as a locked Keychain cannot, does not
// keep the service from starting: it runs without server connections, says
// why, and offers the restart that makes it try again.
// On a new installation there is no connections file. The very first thing
// asked of the service may be to save a connection: that creates the file,
// encrypted if a key store is in use, and private either way.
func TestFirstConnectionOnANewInstallation(t *testing.T) {
	for _, encrypted := range []bool{true, false} {
		t.Run(fmt.Sprintf("encrypted=%v", encrypted), func(t *testing.T) {
			base, err := os.MkdirTemp("/tmp", "uploady-enc-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(base)
			connections := filepath.Join(base, "connections.conf")
			rclone := fmt.Sprintf("config = %q", connections)
			if encrypted {
				rclone += "\nkeychain = true"
			}
			e := newEnv(t, "", rclone)
			// No pairs yet either: nothing has looked at the connections
			// before the first one is saved.
			config, err := os.ReadFile(e.cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			config, _, found := bytes.Cut(config, []byte("[[inbox]]"))
			if !found {
				t.Fatal("the test configuration has no pair to remove")
			}
			if err := os.WriteFile(e.cfgPath, config, 0o600); err != nil {
				t.Fatal(err)
			}
			client := api.NewClient(e.socket)
			daemon := e.startDaemon(envKeyFile + "=" + filepath.Join(base, "keys", "key"))
			defer daemon.stop(t)

			var created map[string]any
			params := map[string]any{"name": "nas", "host": "first-host.example", "user": "someone", "password": "first-password"}
			if code, err := client.Send("POST", "/v1/remotes", params, &created); err != nil || code != 201 {
				t.Fatalf("saving the first connection = %d %v, %v", code, created, err)
			}
			data, err := os.ReadFile(connections)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(data, []byte("first-password")) {
				t.Error("the password is in the connections file as it was typed")
			}
			if got := bytes.Contains(data, []byte("RCLONE_ENCRYPT_V0:")); got != encrypted {
				t.Errorf("connections file encrypted = %v, want %v", got, encrypted)
			}
			if encrypted && bytes.Contains(data, []byte("first-host.example")) {
				t.Error("the encrypted connections file names the server")
			}
			if fi, err := os.Stat(connections); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("connections file mode = %v, %v, want 0600", fi.Mode().Perm(), err)
			}
			var list struct {
				Remotes []struct {
					Name string `json:"name"`
				} `json:"remotes"`
			}
			if _, err := client.Get("/v1/remotes", &list); err != nil || len(list.Remotes) != 1 || list.Remotes[0].Name != "nas" {
				t.Errorf("connections after saving the first = %+v, %v", list, err)
			}
		})
	}
}

func TestServiceStartsWithoutAUsableKeyStore(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "uploady-enc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	connections := filepath.Join(base, "connections.conf")
	// A directory where the key should be: reading it fails, and not with
	// "there is no key".
	keyFile := filepath.Join(base, "key")
	if err := os.Mkdir(keyFile, 0o700); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, "", fmt.Sprintf("config = %q\nkeychain = true", connections))
	client := api.NewClient(e.socket)
	daemon := e.startDaemon(envKeyFile + "=" + keyFile)

	var list struct {
		Problem string `json:"problem"`
	}
	if _, err := client.Get("/v1/remotes", &list); err != nil || !strings.Contains(list.Problem, "could not be read") {
		t.Errorf("connections = %+v, %v", list, err)
	}
	var refused map[string]any
	if code, _ := client.Send("POST", "/v1/remotes", map[string]any{"name": "x", "host": "h"}, &refused); code != 409 {
		t.Errorf("saving a connection without a key = %d %v, want 409", code, refused)
	}
	if _, err := os.Stat(connections); !os.IsNotExist(err) {
		t.Error("a connections file was written without a key")
	}
	var attention struct {
		Items []struct {
			ID      string   `json:"id"`
			Kind    string   `json:"kind"`
			Actions []string `json:"actions"`
		} `json:"items"`
	}
	if _, err := client.Get("/v1/attention", &attention); err != nil || len(attention.Items) != 1 || fmt.Sprint(attention.Items[0].Actions) != "[restart]" {
		t.Fatalf("attention = %+v, %v", attention, err)
	}
	// The restart ends the process; launchd starts it again.
	var resolved map[string]any
	if code, err := client.Send("POST", "/v1/attention/resolve", map[string]any{"id": attention.Items[0].ID, "action": "restart"}, &resolved); err != nil || code != 200 {
		t.Fatalf("resolving with a restart = %d %v, %v", code, resolved, err)
	}
	select {
	case <-daemon.done:
	case <-time.After(20 * time.Second):
		daemon.stop(t)
		t.Fatal("the service did not exit to be restarted")
	}
}
