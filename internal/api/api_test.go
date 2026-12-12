// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/engine"
	"github.com/November-Zulu/uploady/internal/journal"
	"github.com/November-Zulu/uploady/internal/manage"
)

const secret = "wJalrXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY"

func startServer(t *testing.T) (*Server, *Client, string) {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "uploady-api-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	cfg, err := config.Parse(`
[service]
state_dir = "` + base + `/state"

[[inbox]]
name = "docs"
source = "` + base + `/inbox"
destination = ":s3,access_key_id=AKIAEXAMPLE,secret_access_key=` + secret + `:bucket/docs"
`)
	if err != nil {
		t.Fatal(err)
	}
	j, err := journal.Open(filepath.Join(base, "state", "journal.db"), 10)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := engine.New(cfg, j, log)
	socket := filepath.Join(base, "s.sock")
	srv, err := Start(eng, manage.New(cfg, "", eng, log), socket, "127.0.0.1:0", log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return srv, NewClient(socket), socket
}

func TestStatusOverUnixSocket(t *testing.T) {
	_, client, socket := startServer(t)

	fi, err := os.Stat(socket)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode = %v (%v), want 0600", fi.Mode().Perm(), err)
	}

	var raw json.RawMessage
	code, err := client.Get("/v1/status", &raw)
	if err != nil || code != http.StatusOK {
		t.Fatalf("GET /v1/status = %d, %v", code, err)
	}
	// Credentials given inline in a destination never appear.
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "AKIAEXAMPLE") {
		t.Errorf("status response leaks credentials: %s", raw)
	}
	var st engine.Status
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Inboxes) != 1 || st.Inboxes[0].Name != "docs" || st.Inboxes[0].Destination != ":s3,…:bucket/docs" {
		t.Errorf("unexpected status: %+v", st)
	}

	// The engine is not running in this test, so it is not healthy.
	var health Health
	code, err = client.Get("/v1/health", &health)
	if err != nil || code != http.StatusServiceUnavailable || health.Status != "degraded" || len(health.Reasons) == 0 {
		t.Errorf("GET /v1/health = %d %+v, %v", code, health, err)
	}

	var history map[string]any
	if code, err := client.Get("/v1/history?limit=5", &history); err != nil || code != http.StatusOK {
		t.Errorf("GET /v1/history = %d, %v", code, err)
	}
	if code, _ := client.Get("/v1/history?limit=0", nil); code != http.StatusBadRequest {
		t.Errorf("GET /v1/history?limit=0 = %d, want 400", code)
	}
	if code, _ := client.Get("/v1/nope", nil); code != http.StatusNotFound {
		t.Errorf("GET /v1/nope = %d, want 404", code)
	}
}

func TestMutatingRequests(t *testing.T) {
	_, client, _ := startServer(t)
	var out map[string]any
	if code, err := client.Post("/v1/reconcile", nil, &out); err != nil || code != http.StatusAccepted {
		t.Errorf("POST /v1/reconcile = %d, %v", code, err)
	}
	if code, err := client.Post("/v1/retry", url.Values{"inbox": {"docs"}}, &out); err != nil || code != http.StatusAccepted {
		t.Errorf("POST /v1/retry = %d, %v", code, err)
	}
	if code, _ := client.Post("/v1/reconcile", url.Values{"inbox": {"unknown"}}, &out); code != http.StatusNotFound {
		t.Errorf("POST /v1/reconcile for an unknown inbox = %d, want 404", code)
	}
	// Reads cannot be used to change anything.
	if code, _ := client.Get("/v1/reconcile", nil); code != http.StatusMethodNotAllowed {
		t.Errorf("GET /v1/reconcile = %d, want 405", code)
	}
}

func TestLoopbackListenerRejectsForgedRequests(t *testing.T) {
	srv, _, _ := startServer(t)
	var tcp string
	for _, addr := range srv.Addrs() {
		if addr.Network() == "tcp" {
			tcp = addr.String()
		}
	}
	if tcp == "" {
		t.Fatal("no TCP listener")
	}
	do := func(method, host string, header bool) int {
		req, err := http.NewRequest(method, "http://"+tcp+"/v1/status", nil)
		if err != nil {
			t.Fatal(err)
		}
		if method == http.MethodPost {
			req.URL.Path = "/v1/reconcile"
		}
		if host != "" {
			req.Host = host
		}
		if header {
			req.Header.Set(RequestHeader, "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := do(http.MethodGet, "", false); code != http.StatusOK {
		t.Errorf("GET via loopback = %d, want 200", code)
	}
	// DNS rebinding: a foreign name that resolves to 127.0.0.1.
	if code := do(http.MethodGet, "attacker.example:7878", false); code != http.StatusForbidden {
		t.Errorf("GET with a foreign Host header = %d, want 403", code)
	}
	// Cross-site request forgery: a web page cannot set the custom header.
	if code := do(http.MethodPost, "", false); code != http.StatusForbidden {
		t.Errorf("POST without the request header = %d, want 403", code)
	}
	// Even a well-formed change is refused on the TCP listener: anybody on
	// the machine can reach a loopback port. Changes go through the unix
	// socket.
	if code := do(http.MethodPost, "", true); code != http.StatusForbidden {
		t.Errorf("POST over TCP = %d, want 403", code)
	}
}
