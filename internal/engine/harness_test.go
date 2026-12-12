// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	rcfs "github.com/rclone/rclone/fs"

	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/journal"
	"github.com/November-Zulu/uploady/internal/remote"
	"github.com/November-Zulu/uploady/internal/testutil"
)

// harness runs a real engine against temporary directories. The destination
// is rclone's local backend wrapped in a fault injecting filesystem, so the
// complete production code path runs, including rclone's upload logic.
type harness struct {
	t        *testing.T
	src, dst string
	state    string
	settings map[string]string
	service  map[string]string
	fault    *testutil.FaultFs
	logs     *syncBuffer
	text     string // configuration the engine was last started with

	cfg    *config.Config
	j      *journal.Journal
	eng    *Engine
	cancel context.CancelFunc
	done   chan struct{}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// prepare creates the directories and the destination but does not start
// the engine. settings override the [defaults] of the configuration.
func prepare(t *testing.T, settings map[string]string) *harness {
	t.Helper()
	return prepareWith(t, settings, false)
}

// preparePlain is prepare with the destination being rclone's local backend
// as it is, without the fault injecting wrapper. The destination directory
// is <base>/mnt/dest, so that tests can make the "volume" <base>/mnt
// disappear.
func preparePlain(t *testing.T, settings map[string]string) *harness {
	t.Helper()
	return prepareWith(t, settings, true)
}

func prepareWith(t *testing.T, settings map[string]string, plain bool) *harness {
	t.Helper()
	if err := remote.Init(remote.Options{ConfigFile: os.DevNull}); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	// Resolve symlinks (/var -> /private/var on macOS) so that paths
	// compare equal.
	base, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{
		t:     t,
		src:   filepath.Join(base, "inbox"),
		dst:   filepath.Join(base, "dest"),
		state: filepath.Join(base, "state"),
		logs:  &syncBuffer{},
		settings: map[string]string{
			"stable_for":      `"150ms"`,
			"watch_delay":     `"50ms"`,
			"rescan_interval": `"1h"`,
			"retry_min":       `"100ms"`,
			"retry_max":       `"400ms"`,
			"probe_interval":  `"1s"`,
		},
		service: map[string]string{
			"max_transfers":  "4",
			"shutdown_grace": `"10s"`,
		},
	}
	for k, v := range settings {
		if strings.HasPrefix(k, "service.") {
			h.service[strings.TrimPrefix(k, "service.")] = v
		} else {
			h.settings[k] = v
		}
	}
	if plain {
		h.dst = filepath.Join(base, "mnt", "dest")
	}
	for _, dir := range []string{h.src, h.dst, h.state} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	prevOpener := remote.Opener
	if !plain {
		inner, err := rcfs.NewFs(context.Background(), h.dst)
		if err != nil {
			t.Fatal(err)
		}
		h.fault = testutil.NewFaultFs(inner)
		remote.Opener = func(context.Context, string) (rcfs.Fs, error) { return h.fault, nil }
	}
	t.Cleanup(func() {
		h.stop()
		remote.Opener = prevOpener
		// Make everything removable again for TempDir's cleanup.
		_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
		if t.Failed() {
			t.Logf("service log:\n%s", h.logs.String())
		}
	})
	return h
}

// start prepares and starts an engine.
func start(t *testing.T, settings map[string]string) *harness {
	t.Helper()
	h := prepare(t, settings)
	h.start()
	return h
}

func (h *harness) configText() string {
	var b strings.Builder
	fmt.Fprintf(&b, "[service]\nstate_dir = %q\nstatus_socket = \"off\"\n", h.state)
	for _, k := range sortedKeys(h.service) {
		fmt.Fprintf(&b, "%s = %s\n", k, h.service[k])
	}
	b.WriteString("[rclone]\nconfig = \"/dev/null\"\n[defaults]\n")
	for _, k := range sortedKeys(h.settings) {
		fmt.Fprintf(&b, "%s = %s\n", k, h.settings[k])
	}
	fmt.Fprintf(&b, "[[inbox]]\nname = \"test\"\nsource = %q\ndestination = %q\n", h.src, h.dst)
	return b.String()
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (h *harness) start() {
	h.t.Helper()
	h.startText(h.configText())
}

// startText starts the engine with the given configuration text.
func (h *harness) startText(text string) {
	h.t.Helper()
	h.text = text
	cfg, err := config.Parse(text)
	if err != nil {
		h.t.Fatalf("config: %v\n%s", err, text)
	}
	h.cfg = cfg
	h.j, err = journal.Open(filepath.Join(h.state, "journal.db"), cfg.Service.HistoryLimit)
	if err != nil {
		h.t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.eng = New(cfg, h.j, log)
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.done = make(chan struct{})
	go func() {
		defer close(h.done)
		_ = h.eng.Run(ctx)
	}()
}

// stop shuts the engine down gracefully and waits for it.
func (h *harness) stop() {
	if h.cancel == nil {
		return
	}
	h.cancel()
	select {
	case <-h.done:
	case <-time.After(30 * time.Second):
		h.t.Error("engine did not stop within 30s")
	}
	h.cancel = nil
	_ = h.j.Close()
}

func (h *harness) restart() {
	h.t.Helper()
	h.stop()
	h.startText(h.text)
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// write creates a file in the inbox.
func (h *harness) write(rel string, data []byte) {
	h.t.Helper()
	writeFileAt(h.t, filepath.Join(h.src, filepath.FromSlash(rel)), data)
}

// writeAtomic submits a file the recommended way: written under a
// temporary, excluded name and renamed into place.
func (h *harness) writeAtomic(rel string, data []byte) {
	h.t.Helper()
	path := filepath.Join(h.src, filepath.FromSlash(rel))
	writeFileAt(h.t, path+".tmp", data)
	if err := os.Rename(path+".tmp", path); err != nil {
		h.t.Fatal(err)
	}
}

func writeFileAt(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// tree returns the regular files below dir, keyed by slash separated
// relative path. uploady's own directory is left out.
func tree(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == config.StateDirName {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		out[rel] = data
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (h *harness) destFiles() map[string][]byte { return tree(h.t, h.dst) }
func (h *harness) srcFiles() map[string][]byte  { return tree(h.t, h.src) }

func names(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// status returns the status of the single test inbox.
func (h *harness) status() InboxStatus {
	return h.eng.Status().Inboxes[0]
}

// waitFor polls until cond holds.
func (h *harness) waitFor(what string, timeout time.Duration, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			st := h.status()
			h.t.Fatalf("timed out after %v waiting for %s\nstatus: %+v\ninbox: %v\ndest: %v", timeout, what, st, names(h.srcFiles()), names(h.destFiles()))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitDrained waits until nothing is left in the inbox and nothing is in
// flight.
func (h *harness) waitDrained(timeout time.Duration) {
	h.t.Helper()
	h.waitFor("the inbox to drain", timeout, func() bool {
		st := h.status()
		return len(h.srcFiles()) == 0 && st.Settling+st.Queued+st.Active+st.Retrying+st.Held+st.WaitingOnline == 0
	})
}

// expectDest fails unless the destination holds exactly the given files.
func (h *harness) expectDest(want map[string][]byte) {
	h.t.Helper()
	got := h.destFiles()
	for name, data := range want {
		gotData, ok := got[name]
		switch {
		case !ok:
			h.t.Errorf("destination is missing %q (has %v)", name, names(got))
		case !bytes.Equal(gotData, data):
			h.t.Errorf("destination file %q has wrong content (%d bytes, want %d)", name, len(gotData), len(data))
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			h.t.Errorf("unexpected file %q at destination", name)
		}
	}
}

// active returns the journal records of transfers that are not completed.
func (h *harness) activeRecords() []*journal.Record {
	h.t.Helper()
	records, err := h.j.Active("")
	if err != nil {
		h.t.Fatal(err)
	}
	return records
}
