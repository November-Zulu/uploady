// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package api

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rclone/rclone/fs/operations"

	"github.com/November-Zulu/uploady/internal/remote"
)

// smbTarget reads the SMB test server from the file named by
// UPLOADY_SMB_TEST_ENV (see internal/remote/smb_test.go). Nothing from it is
// printed.
func smbTarget(t *testing.T) (host, user, pass, share string) {
	t.Helper()
	path := os.Getenv("UPLOADY_SMB_TEST_ENV")
	if path == "" {
		t.Skip("UPLOADY_SMB_TEST_ENV is not set; skipping tests against a real SMB server")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	values := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if key, value, ok := strings.Cut(strings.TrimSpace(sc.Text()), "="); ok {
			values[strings.TrimPrefix(key, "export ")] = strings.Trim(value, `"'`)
		}
	}
	location := strings.TrimPrefix(strings.ReplaceAll(values["SMBTEST_SHARE"], `\`, "/"), "smb:")
	host, share, _ = strings.Cut(strings.TrimPrefix(location, "//"), "/")
	if h := values["SMBTEST_HOST"]; h != "" {
		host = h
	}
	return host, values["SMBTEST_USER"], values["SMBTEST_PASSWORD"], strings.Trim(share, "/")
}

// The complete workflow of the app against a real server, through the API
// only: test the settings, save the connection, browse to the share, create
// a folder, preview and create the pair, and see a file arrive.
func TestSMBWorkflowThroughAPI(t *testing.T) {
	host, user, pass, share := smbTarget(t)
	s := startService(t)
	const conn = "api-smb-workflow"
	_ = remote.DeleteConnection(conn)
	defer remote.DeleteConnection(conn)

	// 1. Test the settings before saving anything.
	out := s.expect(200, "POST", "/v1/remotes/test", map[string]any{"host": host, "user": user, "password": pass})
	if out["ok"] != true || !strings.Contains(fmt.Sprint(out["folders"]), share) {
		t.Fatalf("testing the settings failed: ok=%v error=%v", out["ok"], out["error"])
	}
	out = s.expect(200, "POST", "/v1/remotes/test", map[string]any{"host": host, "user": user, "password": pass + "x"})
	if out["ok"] != false || strings.Contains(fmt.Sprint(out), pass) {
		t.Errorf("a wrong password: ok=%v", out["ok"])
	}

	// 2. Save the connection and browse it.
	s.expect(201, "POST", "/v1/remotes", map[string]any{"name": conn, "host": host, "user": user, "password": pass})
	out = s.expect(200, "GET", "/v1/remotes/"+conn+"/folders", nil)
	if !strings.Contains(fmt.Sprint(out["folders"]), share) {
		t.Fatalf("the share is not listed at the top of the connection")
	}
	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	folder := share + "/uploady-test-" + hex.EncodeToString(nonce[:])
	s.expect(201, "POST", "/v1/remotes/"+conn+"/folders", map[string]any{"path": folder + "/inbox"})
	defer func() {
		// Remove what this test created on the server.
		if d, err := remote.Open(t.Context(), conn+":"+folder); err == nil {
			_ = operations.Purge(t.Context(), d.Fs(), "")
		}
	}()
	out = s.expect(200, "GET", "/v1/remotes/"+conn+"/folders?path="+folder, nil)
	if fmt.Sprint(out["folders"]) != "[inbox]" {
		t.Errorf("folders in the new folder = %v", out["folders"])
	}

	// 3. Preview, then create the pair with the spot check as verification.
	src := s.dir("Scans")
	s.write(filepath.Join(src, "sub/first.pdf"), strings.Repeat("first document ", 5000))
	request := map[string]any{"source": src, "destination": conn + ":" + folder + "/inbox", "settings": map[string]any{"verify": "sample"}}
	out = s.expect(200, "POST", "/v1/inboxes?dry_run=true", request)
	preview := out["preview"].(map[string]any)
	if preview["files"] != float64(1) || preview["destination_reachable"] != true {
		t.Fatalf("unexpected preview: %v", preview)
	}
	out = s.expect(201, "POST", "/v1/inboxes", request)
	name := out["pair"].(map[string]any)["name"].(string)

	// 4. The file arrives and its source goes; a second one follows.
	s.waitFor("the first file to be delivered", func() bool { return !exists(filepath.Join(src, "sub/first.pdf")) })
	s.write(filepath.Join(src, "second.txt"), "second")
	s.waitFor("the second file to be delivered", func() bool {
		st := s.expect(200, "GET", "/v1/inboxes/"+name, nil)["status"].(map[string]any)
		return st["delivered_files"] == float64(2) && !exists(filepath.Join(src, "second.txt"))
	})
	out = s.expect(200, "GET", "/v1/remotes/"+conn+"/folders?path="+folder+"/inbox", nil)
	if fmt.Sprint(out["folders"]) != "[sub]" {
		t.Errorf("the directory structure did not arrive: %v", out["folders"])
	}
	history := s.expect(200, "GET", "/v1/history?limit=5", nil)["transfers"].([]any)
	if len(history) != 2 {
		t.Fatalf("history has %d entries, want 2", len(history))
	}
	for _, raw := range history {
		if method := raw.(map[string]any)["verify_method"]; method != "sample" {
			t.Errorf("verified by %v, want sample", method)
		}
	}
	if health := s.expect(200, "GET", "/v1/health", nil); health["status"] != "ok" {
		t.Errorf("health = %v", health)
	}

	// 5. The connection is in use; after removing the pair it can go.
	s.expect(409, "DELETE", "/v1/remotes/"+conn, nil)
	s.expect(200, "DELETE", "/v1/inboxes/"+name, nil)
	s.expect(200, "DELETE", "/v1/remotes/"+conn, nil)

	// Nothing of the password is in the configuration or the log.
	if strings.Contains(s.configText(), pass) || strings.Contains(s.logs.String(), pass) {
		t.Error("the password appears in the configuration file or the log")
	}
}
