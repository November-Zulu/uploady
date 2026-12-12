// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	mrand "math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/November-Zulu/uploady/internal/api"
	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/engine"
	"github.com/November-Zulu/uploady/internal/failpoint"
	"github.com/November-Zulu/uploady/internal/journal"
	"github.com/November-Zulu/uploady/internal/keystore"
)

// The tests in this file run the service as a separate process, which is
// the test binary itself started in daemon mode, and terminate it: at every
// stage of the transfer lifecycle by way of failpoints, and at random
// moments with SIGKILL. A terminated process runs no cleanup of any kind,
// exactly as after a crash or power loss (short of losing data the kernel
// had not written out).

const (
	envDaemon    = "UPLOADY_TEST_DAEMON"
	envConfig    = "UPLOADY_TEST_CONFIG"
	envFailpoint = "UPLOADY_TEST_FAILPOINT"
	envOnce      = "UPLOADY_TEST_ONCE"
	envKeyFile   = "UPLOADY_TEST_KEY_FILE"

	exitCrash = 137
)

func TestMain(m *testing.M) {
	if os.Getenv(envDaemon) == "1" {
		os.Exit(daemonMain())
	}
	os.Exit(m.Run())
}

// daemonMain is the service, as started by the tests.
func daemonMain() int {
	cfg, err := config.Load(os.Getenv(envConfig))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if spec := os.Getenv(envFailpoint); spec != "" {
		// "name:n" terminates the process the n-th time the failpoint is
		// passed.
		name, count, _ := strings.Cut(spec, ":")
		n, _ := strconv.ParseInt(count, 10, 64)
		if n < 1 {
			n = 1
		}
		var hits atomic.Int64
		failpoint.Enable(name, func() error {
			if hits.Add(1) == n {
				os.Exit(exitCrash)
			}
			return nil
		})
	}
	if path := os.Getenv(envKeyFile); path != "" {
		// Stand in for the Keychain, which a test must not write to.
		KeyStore = keystore.File(path)
	}
	log := NewLogger(cfg, os.Stderr)
	if os.Getenv("UPLOADY_TEST_INSPECT") == "1" {
		// What "uploady validate" and "uploady dry-run" do.
		if problems := Validate(context.Background(), cfg, log, false); len(problems) > 0 {
			for _, p := range problems {
				if !p.Warning {
					fmt.Fprintln(os.Stderr, p)
					return 1
				}
			}
		}
		return 0
	}
	ctx, cancel := WithSignals(context.Background(), log)
	defer cancel()
	err = Run(ctx, cfg, log, RunOptions{Once: os.Getenv(envOnce) == "1"})
	switch {
	case err == nil:
		return 0
	case errors.Is(err, engine.ErrIncomplete):
		return 3
	default:
		fmt.Fprintln(os.Stderr, "daemon:", err)
		return 1
	}
}

// env is a set of directories and a configuration for a daemon.
type env struct {
	t        *testing.T
	base     string
	src, dst string
	state    string
	cfgPath  string
	socket   string
	logs     lockedBuffer
}

// lockedBuffer collects the output of daemons, of which several may be
// running at once.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newEnv(t *testing.T, extraDefaults, extraRclone string) *env {
	t.Helper()
	// Unix socket paths are short; the default temporary directory on
	// macOS is too deep for them.
	base, err := os.MkdirTemp("/tmp", "uploady-test-")
	if err != nil {
		t.Fatal(err)
	}
	base, _ = filepath.EvalSymlinks(base)
	e := &env{
		t:       t,
		base:    base,
		src:     filepath.Join(base, "inbox"),
		dst:     filepath.Join(base, "dest"),
		state:   filepath.Join(base, "state"),
		cfgPath: filepath.Join(base, "config.toml"),
		socket:  filepath.Join(base, "s.sock"),
	}
	for _, dir := range []string{e.src, e.dst, e.state} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(extraRclone, "config =") {
		extraRclone = "config = \"/dev/null\"\n" + extraRclone
	}
	text := fmt.Sprintf(`
[service]
state_dir = %q
status_socket = %q
log_level = "debug"
shutdown_grace = "30s"
max_transfers = 4

[rclone]
%s

[defaults]
stable_for = "50ms"
watch_delay = "50ms"
retry_min = "100ms"
retry_max = "300ms"
probe_interval = "1s"
%s

[[inbox]]
name = "crash"
source = %q
destination = %q
`, e.state, e.socket, extraRclone, extraDefaults, e.src, e.dst)
	if err := os.WriteFile(e.cfgPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("daemon log:\n%s", e.logs.String())
		}
		_ = os.RemoveAll(base)
	})
	return e
}

// command prepares a daemon process.
func (e *env) command(failpointSpec string, once bool) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), envDaemon+"=1", envConfig+"="+e.cfgPath, envFailpoint+"="+failpointSpec)
	if once {
		cmd.Env = append(cmd.Env, envOnce+"=1")
	}
	cmd.Stderr = &e.logs
	cmd.Stdout = &e.logs
	return cmd
}

// runOnce runs the daemon in one-shot mode until it exits by itself and
// returns its exit code.
func (e *env) runOnce(failpointSpec string) int {
	e.t.Helper()
	fmt.Fprintf(&e.logs, "--- daemon start (failpoint %q)\n", failpointSpec)
	cmd := e.command(failpointSpec, true)
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return exitCode(err)
	case <-time.After(2 * time.Minute):
		_ = cmd.Process.Kill()
		e.t.Fatal("daemon did not exit within 2 minutes")
		return -1
	}
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func (e *env) write(files map[string][]byte) {
	e.t.Helper()
	for name, data := range files {
		path := filepath.Join(e.src, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			e.t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			e.t.Fatal(err)
		}
	}
}

func random(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// files returns the regular files below dir by relative path.
func files(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(dir, p)
			out[filepath.ToSlash(rel)] = data
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// checkNothingLost asserts the central guarantee after a crash, whatever
// the state the process died in: every submitted file still exists
// somewhere with its exact content. If it is no longer in the inbox (at its
// path or in the commit quarantine), it must be at the destination.
func (e *env) checkNothingLost(want map[string][]byte) {
	e.t.Helper()
	inbox := files(e.t, e.src)
	dest := files(e.t, e.dst)
	quarantined := map[string]bool{}
	for name, data := range inbox {
		if strings.HasPrefix(name, ".uploady/") {
			quarantined[string(data)] = true
		}
	}
	for name, data := range want {
		atSource := bytes.Equal(inbox[name], data) && inbox[name] != nil
		if _, ok := inbox[name]; ok && !atSource {
			e.t.Errorf("%s: source file was altered", name)
		}
		atDest := dest[name] != nil && bytes.Equal(dest[name], data)
		if !atSource && !quarantined[string(data)] && !atDest {
			e.t.Fatalf("DATA LOSS: %s is neither in the inbox nor intact at the destination\ninbox: %v\ndest: %v", name, keys(inbox), keys(dest))
		}
	}
	// A complete object at the destination under its final name is always
	// intact: partial uploads only ever exist under temporary names.
	for name, data := range dest {
		if wantData, ok := want[name]; ok && !bytes.Equal(data, wantData) {
			e.t.Errorf("%s: corrupt object at the destination under its final name", name)
		}
	}
}

// checkCompleted asserts the state after everything was delivered: the
// destination holds exactly the submitted files, the inbox is empty and the
// journal has no unfinished business.
func (e *env) checkCompleted(want map[string][]byte) {
	e.t.Helper()
	dest := files(e.t, e.dst)
	for name, data := range want {
		if !bytes.Equal(dest[name], data) || dest[name] == nil {
			e.t.Errorf("%s: missing or wrong at the destination", name)
		}
	}
	for name := range dest {
		if _, ok := want[name]; !ok {
			e.t.Errorf("unexpected object at the destination: %s (duplicate, conflict copy or partial upload)", name)
		}
	}
	if left := files(e.t, e.src); len(left) != 0 {
		e.t.Errorf("left in the inbox: %v", keys(left))
	}
	j, err := journal.Open(filepath.Join(e.state, "journal.db"), 0)
	if err != nil {
		e.t.Fatal(err)
	}
	defer j.Close()
	active, err := j.Active("")
	if err != nil {
		e.t.Fatal(err)
	}
	for _, rec := range active {
		e.t.Errorf("unfinished journal record: %s in state %s", rec.Rel, rec.State)
	}
	totals, err := j.Totals()
	if err != nil {
		e.t.Fatal(err)
	}
	if totals.Files != int64(len(want)) {
		e.t.Errorf("journal counts %d delivered files, want %d (every file must be counted exactly once)", totals.Files, len(want))
	}
}

func keys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestCrashAtEveryStage terminates the process at each stage of the
// transfer lifecycle, on the first and on a later file, checks that nothing
// was lost, restarts, and checks that everything is delivered exactly once.
func TestCrashAtEveryStage(t *testing.T) {
	for _, recheck := range []string{"rehash", "fingerprint"} {
		for _, point := range failpoint.All {
			for _, hit := range []int{1, 2} {
				if recheck == "fingerprint" && hit == 2 {
					continue
				}
				name := fmt.Sprintf("%s/%s/hit%d", recheck, point, hit)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					e := newEnv(t, fmt.Sprintf("transfers = 1\nsource_recheck = %q", recheck), "")
					want := map[string][]byte{
						"a.bin":            random(3 << 20),
						"sub/b.bin":        random(2 << 20),
						"sub/deep/c.bin":   random(2 << 20),
						"sub/deep/d e.txt": random(1 << 20),
					}
					e.write(want)

					if code := e.runOnce(fmt.Sprintf("%s:%d", point, hit)); code != exitCrash {
						t.Fatalf("the process did not die at the failpoint (exit code %d)", code)
					}
					e.checkNothingLost(want)

					if code := e.runOnce(""); code != 0 {
						t.Fatalf("recovery run failed with exit code %d", code)
					}
					e.checkCompleted(want)
				})
			}
		}
	}
}

// TestCrashTwice crashes during the recovery from a crash.
func TestCrashTwice(t *testing.T) {
	sequences := [][2]string{
		{failpoint.AfterQuarantine, failpoint.BeforeUnlink},
		{failpoint.AfterUpload, failpoint.AfterCommittingRecord},
		{failpoint.MidUpload, failpoint.MidUpload},
		{failpoint.AfterUnlink, failpoint.AfterHash},
		{failpoint.BeforeUnlink, failpoint.AfterQuarantine},
	}
	for _, seq := range sequences {
		t.Run(seq[0]+"+"+seq[1], func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, "transfers = 1", "")
			want := map[string][]byte{"x/a.bin": random(3 << 20), "x/b.bin": random(3 << 20), "c.bin": random(1 << 20)}
			e.write(want)
			for _, point := range seq {
				if code := e.runOnce(point + ":1"); code != exitCrash {
					t.Fatalf("the process did not die at %s (exit code %d)", point, code)
				}
				e.checkNothingLost(want)
			}
			if code := e.runOnce(""); code != 0 {
				t.Fatalf("recovery run failed with exit code %d", code)
			}
			e.checkCompleted(want)
		})
	}
}

// TestRandomKills kills the process with SIGKILL at random moments while it
// works through a few hundred files with several transfers in parallel,
// over and over, until a run survives long enough to finish.
func TestRandomKills(t *testing.T) {
	if testing.Short() {
		t.Skip("soak test skipped in short mode")
	}
	e := newEnv(t, "transfers = 4", "")
	want := map[string][]byte{}
	for i := range 400 {
		size := 1 + mrand.IntN(300_000)
		if i%40 == 0 {
			size = 4 << 20
		}
		want[fmt.Sprintf("d%d/s%d/f%03d.bin", i%7, i%3, i)] = random(size)
	}
	e.write(want)

	kills := 0
	for round := 0; ; round++ {
		if round > 200 {
			t.Fatal("the inbox did not drain within 200 rounds")
		}
		fmt.Fprintf(&e.logs, "--- daemon start (round %d)\n", round)
		cmd := e.command("", true)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		// Process start up takes a moment; vary the kill time so that it
		// lands in every phase of the work.
		delay := time.Duration(150+mrand.IntN(900)) * time.Millisecond
		var err error
		killed := false
		select {
		case err = <-done:
		case <-time.After(delay):
			_ = cmd.Process.Signal(syscall.SIGKILL)
			err = <-done
			killed = true
			kills++
		}
		e.checkNothingLost(want)
		if !killed {
			if code := exitCode(err); code != 0 {
				t.Fatalf("round %d: daemon exited with code %d", round, code)
			}
			break
		}
	}
	t.Logf("survived %d kills", kills)
	if kills < 3 {
		t.Errorf("only %d kills happened; the test did not exercise recovery", kills)
	}
	e.checkCompleted(want)
}

// TestSignalsAndStatusAPI runs the service the way an init system does:
// started in the foreground, observed through the status socket, and
// stopped with SIGTERM while a (bandwidth limited) upload is in flight.
func TestSignalsAndStatusAPI(t *testing.T) {
	e := newEnv(t, "", `bwlimit = "400k"`)
	data := random(2 << 20)
	want := map[string][]byte{"movie.bin": data}
	e.write(want)

	cmd := e.command("", false)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() { _ = cmd.Process.Kill() }()

	client := api.NewClient(e.socket)
	var st engine.Status
	deadline := time.Now().Add(20 * time.Second)
	for {
		_, err := client.Get("/v1/status", &st)
		if err == nil && len(st.Inboxes) == 1 && len(st.Inboxes[0].Transfers) == 1 &&
			st.Inboxes[0].Transfers[0].Stage == engine.StageUploading && st.Inboxes[0].Transfers[0].Bytes > 0 &&
			st.Totals.SpeedBps > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no upload in progress was reported: %v, %+v", err, st)
		}
		time.Sleep(50 * time.Millisecond)
	}
	tr := st.Inboxes[0].Transfers[0]
	if tr.File != "movie.bin" || tr.Size != int64(len(data)) || st.Totals.Active != 1 || st.Totals.QueueDepth != 1 {
		t.Errorf("unexpected status: %+v", st)
	}
	if !st.Healthy {
		t.Errorf("service reported as degraded: %v", st.Reasons)
	}
	var health api.Health
	if code, err := client.Get("/v1/health", &health); err != nil || code != 200 || health.Status != "ok" {
		t.Errorf("health = %d %+v, %v", code, health, err)
	}
	// The socket is private to its owner.
	if fi, err := os.Stat(e.socket); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("status socket has mode %v (%v), want 0600", fi.Mode().Perm(), err)
	}

	// Ask it to stop in the middle of the upload. The bandwidth limit
	// makes the 2 MiB take several seconds; the process must wait for it.
	began := time.Now()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if code := exitCode(err); code != 0 {
			t.Fatalf("exit code after SIGTERM = %d, want 0", code)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("the service did not stop within 60s of SIGTERM")
	}
	t.Logf("stopped %v after SIGTERM", time.Since(began).Round(time.Millisecond))
	e.checkCompleted(want)
	log := e.logs.String()
	for _, expected := range []string{"signal received", "uploady stopped", "delivered"} {
		if !strings.Contains(log, expected) {
			t.Errorf("log does not contain %q", expected)
		}
	}
	if _, err := os.Stat(e.socket); !os.IsNotExist(err) {
		t.Errorf("status socket was not removed on shutdown")
	}
	if _, err := client.Get("/v1/status", &st); !errors.Is(err, api.ErrNotRunning) {
		t.Errorf("client error after shutdown = %v, want ErrNotRunning", err)
	}
}

// TestSecondInstanceIsRefused makes sure two services cannot work on the
// same state.
func TestSecondInstanceIsRefused(t *testing.T) {
	e := newEnv(t, "", "")
	first := e.command("", false)
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = first.Process.Signal(syscall.SIGTERM)
		_ = first.Wait()
	}()
	client := api.NewClient(e.socket)
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := client.Get("/v1/health", nil); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first instance did not come up")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if code := e.runOnce(""); code != 1 {
		t.Errorf("second instance exited with %d, want 1", code)
	}
	if !strings.Contains(e.logs.String(), "locked by another uploady process") {
		t.Error("second instance did not report the lock")
	}
}
