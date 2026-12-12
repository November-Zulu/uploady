// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/engine"
	"github.com/November-Zulu/uploady/internal/journal"
	"github.com/November-Zulu/uploady/internal/manage"
	"github.com/November-Zulu/uploady/internal/remote"
)

// service is a complete running service: engine, manager and API, with its
// configuration in a file, as in production.
type service struct {
	t       *testing.T
	base    string
	cfgPath string
	socket  string
	client  *Client
	eng     *engine.Engine
	srv     *Server
	logs    *lockedBuffer
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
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

// The configuration the tests start from. Its comments must survive every
// change made through the API.
const startConfig = `# My uploady configuration.
# These comments must survive changes made through the API.

[service]
state_dir = %q
status_socket = %q
max_transfers = 4   # as many as the uplink takes

[rclone]
config = "/dev/null"

[defaults]
# short, the tests are impatient
stable_for = "100ms"
watch_delay = "50ms"
retry_min = "100ms"
retry_max = "300ms"
probe_interval = "1s"
`

func startService(t *testing.T) *service {
	t.Helper()
	if err := remote.Init(remote.Options{ConfigFile: os.DevNull}); err != nil {
		t.Fatal(err)
	}
	base, err := os.MkdirTemp("/tmp", "uploady-api-")
	if err != nil {
		t.Fatal(err)
	}
	base, _ = filepath.EvalSymlinks(base)
	s := &service{
		t:       t,
		base:    base,
		cfgPath: filepath.Join(base, "config.toml"),
		socket:  filepath.Join(base, "s.sock"),
		logs:    &lockedBuffer{},
	}
	text := fmt.Sprintf(startConfig, filepath.Join(base, "state"), s.socket)
	if err := os.WriteFile(s.cfgPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(s.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	j, err := journal.Open(filepath.Join(base, "state", "journal.db"), 100)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(s.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s.eng = engine.New(cfg, j, log)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.eng.Run(ctx)
	}()
	s.srv, err = Start(s.eng, manage.New(cfg, text, s.eng, log), s.socket, "127.0.0.1:0", log)
	if err != nil {
		t.Fatal(err)
	}
	s.client = NewClient(s.socket)
	t.Cleanup(func() {
		s.srv.Close()
		cancel()
		<-done
		j.Close()
		if t.Failed() {
			t.Logf("service log:\n%s", s.logs.String())
		}
		_ = os.RemoveAll(base)
	})
	return s
}

// dir creates a directory below the base of the service and returns it.
func (s *service) dir(name string) string {
	s.t.Helper()
	path := filepath.Join(s.base, name)
	if err := os.MkdirAll(path, 0o755); err != nil {
		s.t.Fatal(err)
	}
	return path
}

func (s *service) write(path, content string) {
	s.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

// call sends a request and decodes the answer into a generic map.
func (s *service) call(method, path string, body any) (int, map[string]any) {
	s.t.Helper()
	var out map[string]any
	status, err := s.client.Send(method, path, body, &out)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	return status, out
}

// expect sends a request and fails the test unless it is answered with the
// given status.
func (s *service) expect(want int, method, path string, body any) map[string]any {
	s.t.Helper()
	status, out := s.call(method, path, body)
	if status != want {
		s.t.Fatalf("%s %s = %d %v, want %d", method, path, status, out, want)
	}
	return out
}

func (s *service) configText() string {
	s.t.Helper()
	data, err := os.ReadFile(s.cfgPath)
	if err != nil {
		s.t.Fatal(err)
	}
	return string(data)
}

func (s *service) waitFor(what string, cond func() bool) {
	s.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			s.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// The life of a pair through the API: preview, create, deliver, pause,
// change, remove. The configuration file follows every step and keeps its
// comments.
func TestPairLifecycleThroughAPI(t *testing.T) {
	s := startService(t)
	src, dst := s.dir("Scans to file"), s.dir("dest")
	s.write(filepath.Join(src, "existing/a.pdf"), "already here")
	s.write(filepath.Join(src, "draft.tmp"), "excluded")

	if out := s.expect(200, "GET", "/v1/inboxes", nil); len(out["inboxes"].([]any)) != 0 {
		t.Fatalf("expected no pairs at first: %v", out)
	}

	// A dry run says what the pair would start with and changes nothing.
	request := map[string]any{"source": src, "destination": dst, "settings": map[string]any{"verify": "sample"}}
	out := s.expect(200, "POST", "/v1/inboxes?dry_run=true", request)
	preview := out["preview"].(map[string]any)
	if out["created"] != false || preview["files"] != float64(1) || preview["bytes"] != float64(12) ||
		preview["excluded"] != float64(1) || preview["destination_reachable"] != true {
		t.Errorf("unexpected dry run: %v", out)
	}
	if name := out["pair"].(map[string]any)["name"]; name != "Scans-to-file" {
		t.Errorf("derived name = %v", name)
	}
	if strings.Contains(s.configText(), "[[inbox]]") || !exists(filepath.Join(src, "existing/a.pdf")) {
		t.Fatal("the dry run changed something")
	}

	// Create it for real.
	out = s.expect(201, "POST", "/v1/inboxes", request)
	pair := out["pair"].(map[string]any)
	name := pair["name"].(string)
	if out["created"] != true || pair["settings"].(map[string]any)["verify"] != "sample" ||
		fmt.Sprint(pair["overrides"]) != "[verify]" {
		t.Errorf("unexpected answer to create: %v", out)
	}
	s.waitFor("the existing file to be delivered", func() bool { return exists(filepath.Join(dst, "existing/a.pdf")) })
	s.waitFor("its source to be removed", func() bool { return !exists(filepath.Join(src, "existing/a.pdf")) })
	text := s.configText()
	for _, want := range []string{
		"# These comments must survive changes made through the API.",
		"max_transfers = 4   # as many as the uplink takes",
		"# short, the tests are impatient",
		"[[inbox]]", `name = "Scans-to-file"`, `verify = "sample"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("configuration file lacks %q:\n%s", want, text)
		}
	}
	if !exists(s.cfgPath + ".bak") {
		t.Error("no backup of the previous configuration was kept")
	}

	// Creating it again, or another pair on the same folder, is refused.
	if status, out := s.call("POST", "/v1/inboxes", map[string]any{"name": name, "source": s.dir("other"), "destination": dst}); status != 409 {
		t.Errorf("duplicate name = %d %v, want 409", status, out)
	}
	if status, out := s.call("POST", "/v1/inboxes", map[string]any{"source": src, "destination": s.dir("dest2")}); status != 400 {
		t.Errorf("same source twice = %d %v, want 400", status, out)
	}

	// Pause: recorded in the file, and files wait.
	s.expect(200, "POST", "/v1/inboxes/"+name+"/pause", nil)
	if !strings.Contains(s.configText(), "paused = true") {
		t.Error("the pause was not written to the configuration")
	}
	s.write(filepath.Join(src, "while-paused.txt"), "waits")
	s.waitFor("the file to be queued", func() bool {
		got := s.expect(200, "GET", "/v1/inboxes/"+name, nil)
		st := got["status"].(map[string]any)
		return got["paused"] == true && st["queued"] == float64(1)
	})
	time.Sleep(300 * time.Millisecond)
	if exists(filepath.Join(dst, "while-paused.txt")) {
		t.Fatal("a paused pair delivered a file")
	}
	s.expect(200, "POST", "/v1/resume", nil)
	s.waitFor("delivery after resuming", func() bool { return exists(filepath.Join(dst, "while-paused.txt")) })
	if strings.Contains(s.configText(), "paused") {
		t.Error("the pause is still in the configuration after resuming")
	}

	// Change a setting, and take the override away again.
	out = s.expect(200, "PATCH", "/v1/inboxes/"+name, map[string]any{"settings": map[string]any{"on_conflict": "hold", "verify": nil}})
	pair = out["pair"].(map[string]any)
	if pair["settings"].(map[string]any)["on_conflict"] != "hold" || pair["settings"].(map[string]any)["verify"] != "strict" ||
		fmt.Sprint(pair["overrides"]) != "[on_conflict]" {
		t.Errorf("unexpected pair after PATCH: %v", pair)
	}
	if status, out := s.call("PATCH", "/v1/inboxes/"+name, map[string]any{"settings": map[string]any{"verify": "nonsense"}}); status != 400 {
		t.Errorf("invalid setting value = %d %v, want 400", status, out)
	}
	if status, out := s.call("PATCH", "/v1/inboxes/"+name, map[string]any{"settings": map[string]any{"no_such_setting": 1}}); status != 400 {
		t.Errorf("unknown setting = %d %v, want 400", status, out)
	}
	if !strings.Contains(s.configText(), `on_conflict = "hold"`) || strings.Contains(s.configText(), "nonsense") {
		t.Error("the configuration file does not reflect the accepted change only")
	}

	// Remove: the pair is gone from the file, its folder is left alone.
	s.expect(200, "POST", "/v1/inboxes/"+name+"/pause", nil)
	s.write(filepath.Join(src, "left-behind.txt"), "stays")
	out = s.expect(200, "DELETE", "/v1/inboxes/"+name, nil)
	if out["result"] != "removed" {
		t.Errorf("unexpected answer to delete: %v", out)
	}
	text = s.configText()
	if strings.Contains(text, "[[inbox]]") || strings.Contains(text, "Scans-to-file") {
		t.Errorf("the pair is still in the configuration:\n%s", text)
	}
	if !strings.Contains(text, "# These comments must survive") || !strings.Contains(text, "# short, the tests are impatient") {
		t.Error("removing the pair removed comments")
	}
	if !exists(filepath.Join(src, "left-behind.txt")) || exists(filepath.Join(src, ".uploady")) {
		t.Error("the folder of the removed pair was not left clean and untouched")
	}
	s.expect(404, "GET", "/v1/inboxes/"+name, nil)
	s.expect(404, "DELETE", "/v1/inboxes/"+name, nil)

	// The file is valid and describes a service without pairs.
	cfg, err := config.Load(s.cfgPath)
	if err != nil || len(cfg.Inboxes) != 0 || cfg.Service.MaxTransfers != 4 {
		t.Errorf("the configuration file after all changes: %v, %+v", err, cfg)
	}
}

// Requests that cannot work are refused with reasons a person can act on.
func TestAddPairProblems(t *testing.T) {
	s := startService(t)
	src := s.dir("in")
	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{"missing source folder", map[string]any{"source": filepath.Join(s.base, "nope"), "destination": s.dir("d1")}, "source folder"},
		{"missing destination folder", map[string]any{"source": src, "destination": filepath.Join(s.base, "nope")}, "destination folder must exist"},
		{"unknown connection", map[string]any{"source": src, "destination": "nosuchconn:share/x"}, "cannot be used"},
		{"destination inside source", map[string]any{"source": src, "destination": s.dir("in/out")}, "contain each other"},
		{"relative source", map[string]any{"source": "relative/dir", "destination": s.dir("d2")}, "absolute"},
		{"nothing", map[string]any{}, "required"},
		{"bad setting", map[string]any{"source": src, "destination": s.dir("d3"), "settings": map[string]any{"transfers": 0}}, "transfers"},
	}
	for _, c := range cases {
		status, out := s.call("POST", "/v1/inboxes", c.body)
		if status != 400 || !strings.Contains(fmt.Sprint(out["error"]), c.want) {
			t.Errorf("%s: got %d %v, want 400 mentioning %q", c.name, status, out, c.want)
		}
	}
	if strings.Contains(s.configText(), "[[inbox]]") {
		t.Error("a refused request changed the configuration file")
	}
	if status, _ := s.call("POST", "/v1/inboxes", "not an object"); status != 400 {
		t.Errorf("a body that is not an object = %d, want 400", status)
	}
	raw, _, err := s.client.Raw("POST", "/v1/inboxes", []byte(`{"source": "/x", "destination": "/y", "surprise": true}`))
	if err != nil || raw != 400 {
		t.Errorf("unknown field = %d, %v, want 400", raw, err)
	}
}

// Service-wide settings are read, changed, written to the file and applied.
func TestSettingsThroughAPI(t *testing.T) {
	s := startService(t)
	src, dst := s.dir("in"), s.dir("out")
	s.expect(201, "POST", "/v1/inboxes", map[string]any{"name": "one", "source": src, "destination": dst})

	out := s.expect(200, "GET", "/v1/settings", nil)
	settings := out["settings"].(map[string]any)
	if settings["max_transfers"] != float64(4) || settings["bwlimit"] != "" ||
		settings["defaults"].(map[string]any)["stable_for"] != "100ms" || settings["backends"] == "" {
		t.Errorf("unexpected settings: %v", settings)
	}

	out = s.expect(200, "PATCH", "/v1/settings", map[string]any{
		"max_transfers": 2, "bwlimit": "5M", "defaults": map[string]any{"on_conflict": "hold", "exclude": []string{"*.iso"}},
	})
	settings = out["settings"].(map[string]any)
	if settings["max_transfers"] != float64(2) || settings["bwlimit"] != "5M" || settings["defaults"].(map[string]any)["on_conflict"] != "hold" {
		t.Errorf("settings after PATCH: %v", settings)
	}
	text := s.configText()
	for _, want := range []string{"max_transfers = 2 # as many as the uplink takes", `bwlimit = "5M"`, `on_conflict = "hold"`, `exclude = ["*.iso"]`} {
		if !strings.Contains(text, want) {
			t.Errorf("configuration file lacks %q:\n%s", want, text)
		}
	}
	// The running service uses them: the limit, and the new default in the
	// existing pair.
	if got := s.eng.Status().MaxTransfers; got != 2 {
		t.Errorf("engine max_transfers = %d", got)
	}
	pair := s.expect(200, "GET", "/v1/inboxes/one", nil)
	if pair["settings"].(map[string]any)["on_conflict"] != "hold" || fmt.Sprint(pair["overrides"]) != "[]" {
		t.Errorf("the pair did not inherit the new default: %v", pair["settings"])
	}
	s.write(filepath.Join(src, "skip.iso"), "excluded by the new default")
	s.write(filepath.Join(src, "take.txt"), "delivered")
	s.waitFor("delivery under the new settings", func() bool { return exists(filepath.Join(dst, "take.txt")) })
	time.Sleep(300 * time.Millisecond)
	if exists(filepath.Join(dst, "skip.iso")) || !exists(filepath.Join(src, "skip.iso")) {
		t.Error("the new default exclusion was not applied to the running pair")
	}

	// Removing the limit and restoring a built-in default.
	out = s.expect(200, "PATCH", "/v1/settings", map[string]any{"bwlimit": "", "defaults": map[string]any{"on_conflict": nil}})
	settings = out["settings"].(map[string]any)
	if settings["bwlimit"] != "" || settings["defaults"].(map[string]any)["on_conflict"] != "rename" {
		t.Errorf("settings after reset: %v", settings)
	}
	if strings.Contains(s.configText(), "bwlimit") {
		t.Error("the removed limit is still in the configuration file")
	}
	// A timetable is accepted but needs a restart to take effect.
	out = s.expect(200, "PATCH", "/v1/settings", map[string]any{"bwlimit": "08:00,1M 19:00,off"})
	if len(out["restart_required"].([]any)) != 1 {
		t.Errorf("a timetable should report that a restart is required: %v", out)
	}
	for _, bad := range []map[string]any{
		{"max_transfers": 0}, {"bwlimit": "fast"}, {"defaults": map[string]any{"verify": "maybe"}}, {"defaults": map[string]any{"bogus": 1}},
	} {
		if status, out := s.call("PATCH", "/v1/settings", bad); status != 400 {
			t.Errorf("PATCH /v1/settings %v = %d %v, want 400", bad, status, out)
		}
	}
	if cfg, err := config.Load(s.cfgPath); err != nil || cfg.Service.MaxTransfers != 2 {
		t.Errorf("the configuration file is not valid after the changes: %v", err)
	}
}

// The event stream sends a snapshot at once and another when something
// changes.
func TestEventStream(t *testing.T) {
	s := startService(t)
	src, dst := s.dir("in"), s.dir("out")

	conn, err := net.Dial("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// HTTP/1.0, as the Mac app speaks it: no chunked encoding to undo.
	fmt.Fprintf(conn, "GET /v1/events HTTP/1.0\r\nHost: uploady\r\n\r\n")
	reader := bufio.NewReader(conn)
	events := make(chan engine.Status, 32)
	go func() {
		defer close(events)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				var st engine.Status
				if json.Unmarshal([]byte(data), &st) == nil {
					events <- st
				}
			}
		}
	}()
	next := func(what string, cond func(engine.Status) bool) engine.Status {
		t.Helper()
		timeout := time.After(20 * time.Second)
		for {
			select {
			case st, ok := <-events:
				if !ok {
					t.Fatalf("the stream ended while waiting for %s", what)
				}
				if cond(st) {
					return st
				}
			case <-timeout:
				t.Fatalf("no event with %s", what)
			}
		}
	}
	next("the initial snapshot", func(st engine.Status) bool { return len(st.Inboxes) == 0 })

	s.expect(201, "POST", "/v1/inboxes", map[string]any{"name": "live", "source": src, "destination": dst})
	next("the new pair", func(st engine.Status) bool { return len(st.Inboxes) == 1 && st.Inboxes[0].Name == "live" })
	s.write(filepath.Join(src, "a.txt"), "a")
	next("the delivery", func(st engine.Status) bool { return len(st.Inboxes) == 1 && st.Inboxes[0].Delivered == 1 })
	s.expect(200, "POST", "/v1/pause", nil)
	next("the pause", func(st engine.Status) bool { return len(st.Inboxes) == 1 && st.Inboxes[0].Paused })

	// Without changes the stream is quiet (heartbeats are comments).
	time.Sleep(time.Second)
	for len(events) > 0 {
		<-events
	}
	select {
	case st := <-events:
		t.Errorf("an event arrived although nothing changed: %+v", st.Totals)
	case <-time.After(1200 * time.Millisecond):
	}
}

// Items that need a person are listed and can be acted on.
func TestAttentionThroughAPI(t *testing.T) {
	s := startService(t)
	src, dst := s.dir("in"), s.dir("out")
	s.write(filepath.Join(dst, "report.txt"), "already at the destination")
	s.write(filepath.Join(src, "report.txt"), "a different report")
	s.expect(201, "POST", "/v1/inboxes", map[string]any{"name": "held", "source": src, "destination": dst, "settings": map[string]any{"on_conflict": "hold", "retry_max": "1h", "retry_min": "1h"}})

	var item map[string]any
	s.waitFor("the held file to be listed", func() bool {
		items := s.expect(200, "GET", "/v1/attention", nil)["items"].([]any)
		if len(items) != 1 {
			return false
		}
		item = items[0].(map[string]any)
		return item["kind"] == manage.KindHeld
	})
	if item["pair"] != "held" || item["file"] != "report.txt" || item["path"] != filepath.Join(src, "report.txt") ||
		fmt.Sprint(item["actions"]) != "[retry]" || !strings.Contains(item["detail"].(string), "already exists") {
		t.Errorf("unexpected item: %v", item)
	}
	if status, out := s.call("POST", "/v1/attention/resolve", map[string]any{"id": item["id"], "action": "restore"}); status != 400 {
		t.Errorf("an action the item does not offer = %d %v, want 400", status, out)
	}
	if status, _ := s.call("POST", "/v1/attention/resolve", map[string]any{"id": "garbage", "action": "retry"}); status != 400 {
		t.Errorf("a malformed id = %d, want 400", status)
	}

	// The operator moves the file at the destination out of the way and
	// retries from the list; with a retry interval of an hour, nothing else
	// would.
	if err := os.Rename(filepath.Join(dst, "report.txt"), filepath.Join(dst, "report-old.txt")); err != nil {
		t.Fatal(err)
	}
	s.expect(200, "POST", "/v1/attention/resolve", map[string]any{"id": item["id"], "action": "retry"})
	s.waitFor("the held file to be delivered", func() bool {
		return exists(filepath.Join(dst, "report.txt")) && !exists(filepath.Join(src, "report.txt"))
	})
	s.waitFor("the list to be empty", func() bool { return len(s.expect(200, "GET", "/v1/attention", nil)["items"].([]any)) == 0 })
	s.expect(404, "POST", "/v1/attention/resolve", map[string]any{"id": item["id"], "action": "retry"})
}

// A stranded source file is listed and can be moved back into its folder.
func TestRestoreStrandedThroughAPI(t *testing.T) {
	s := startService(t)
	src, dst := s.dir("in"), s.dir("out")
	// A file in the rescue directory and an unknown one in the commit
	// quarantine, as an interrupted run could leave them.
	s.write(filepath.Join(src, ".uploady/rescued/0123456789abcdef0123456789abcdef-1700000000000000000-notes.txt"), "rescued content")
	s.write(filepath.Join(src, ".uploady/commit/fedcba9876543210fedcba9876543210"), "orphan content")
	s.write(filepath.Join(src, "notes.txt"), "a newer notes file")
	s.expect(201, "POST", "/v1/inboxes", map[string]any{"name": "p", "source": src, "destination": dst, "paused": true})

	var items []any
	s.waitFor("both stranded files to be listed", func() bool {
		items = s.expect(200, "GET", "/v1/attention", nil)["items"].([]any)
		return len(items) == 2
	})
	if h := s.expect(503, "GET", "/v1/health", nil); h["status"] != "degraded" {
		t.Errorf("stranded files must degrade health: %v", h)
	}
	restored := map[string]string{}
	for _, raw := range items {
		item := raw.(map[string]any)
		if fmt.Sprint(item["actions"]) != "[restore]" {
			t.Fatalf("unexpected actions: %v", item)
		}
		out := s.expect(200, "POST", "/v1/attention/resolve", map[string]any{"id": item["id"], "action": "restore"})
		restored[item["kind"].(string)] = out["restored_as"].(string)
	}
	// The rescued file gets its name back, without replacing the newer
	// file of that name; the orphan gets a name that says what it is.
	if restored[manage.KindRescued] != "notes (recovered 1).txt" || restored[manage.KindOrphan] != "recovered-fedcba9876543210fedcba9876543210" {
		t.Errorf("restored as %v", restored)
	}
	for name, want := range map[string]string{
		"notes.txt": "a newer notes file", "notes (recovered 1).txt": "rescued content",
		"recovered-fedcba9876543210fedcba9876543210": "orphan content",
	} {
		if data, err := os.ReadFile(filepath.Join(src, name)); err != nil || string(data) != want {
			t.Errorf("%s: %q, %v", name, data, err)
		}
	}
	s.waitFor("the list to be empty", func() bool { return len(s.expect(200, "GET", "/v1/attention", nil)["items"].([]any)) == 0 })

	// Resumed, all three are delivered.
	s.expect(200, "POST", "/v1/inboxes/p/resume", nil)
	s.waitFor("delivery of the restored files", func() bool {
		return exists(filepath.Join(dst, "notes.txt")) && exists(filepath.Join(dst, "notes (recovered 1).txt")) &&
			exists(filepath.Join(dst, "recovered-fedcba9876543210fedcba9876543210"))
	})
}

func TestPermissionsThroughAPI(t *testing.T) {
	s := startService(t)
	src := s.dir("in")
	s.expect(201, "POST", "/v1/inboxes", map[string]any{"name": "p", "source": src, "destination": s.dir("out")})
	out := s.expect(200, "GET", "/v1/permissions", nil)
	state := out["full_disk_access"].(string)
	if state != manage.AccessGranted && state != manage.AccessDenied && state != manage.AccessUnknown && state != manage.AccessNotApplicable {
		t.Errorf("full_disk_access = %q", state)
	}
	t.Logf("full disk access of the test process: %s", state)
	pairs := out["pairs"].([]any)
	if len(pairs) != 1 {
		t.Fatalf("pairs = %v", pairs)
	}
	access := pairs[0].(map[string]any)
	if access["pair"] != "p" || access["readable"] != true || access["writable"] != true || out["executable"] == "" {
		t.Errorf("unexpected access: %v", out)
	}
	if os.Getuid() != 0 {
		if err := os.Chmod(src, 0o000); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(src, 0o755)
		access = s.expect(200, "GET", "/v1/permissions", nil)["pairs"].([]any)[0].(map[string]any)
		if access["readable"] != false || access["writable"] != false || access["error"] == nil {
			t.Errorf("an inaccessible folder is reported as %v", access)
		}
	}
}

// Connections through the API, without a server: what does not need one.
func TestConnectionsThroughAPI(t *testing.T) {
	s := startService(t)
	const name = "api-test-conn"
	_ = remote.DeleteConnection(name)
	defer remote.DeleteConnection(name)

	out := s.expect(200, "GET", "/v1/remotes", nil)
	if fmt.Sprint(out["types"]) != "[smb]" {
		t.Errorf("types = %v", out["types"])
	}
	const password = "correct horse battery staple"
	// Nothing listens on this port: the connection can be saved, but not
	// reached.
	params := map[string]any{"name": name, "host": "127.0.0.1", "port": "1", "user": "someone", "password": password}
	created := s.expect(201, "POST", "/v1/remotes", params)
	if strings.Contains(fmt.Sprint(created), password) {
		t.Fatal("the answer to creating a connection contains the password")
	}
	conn := created["remote"].(map[string]any)
	if conn["name"] != name || conn["type"] != "smb" || conn["host"] != "127.0.0.1" || conn["user"] != "someone" || conn["usable"] != true {
		t.Errorf("unexpected connection: %v", conn)
	}
	s.expect(409, "POST", "/v1/remotes", params)
	for _, path := range []string{"/v1/remotes", "/v1/remotes/" + name} {
		_, raw, err := s.client.Raw("GET", path, nil)
		if err != nil || strings.Contains(string(raw), password) || strings.Contains(string(raw), "pass") {
			t.Errorf("GET %s exposes the password or its field: %s", path, raw)
		}
	}
	// Testing reports failure as a result, not as a broken request.
	out = s.expect(200, "POST", "/v1/remotes/"+name+"/test", nil)
	if out["ok"] != false || out["error"] == nil || strings.Contains(fmt.Sprint(out["error"]), password) {
		t.Errorf("test of an unreachable connection: %v", out)
	}
	out = s.expect(200, "POST", "/v1/remotes/test", map[string]any{"host": "127.0.0.1", "port": "1", "user": "x", "password": password})
	if out["ok"] != false {
		t.Errorf("test of unreachable settings: %v", out)
	}
	s.expect(400, "POST", "/v1/remotes", map[string]any{"name": "x", "host": "smb://server/share"})
	s.expect(400, "POST", "/v1/remotes", map[string]any{"name": "x", "host": "h", "type": "drive"})
	s.expect(404, "GET", "/v1/remotes/nope", nil)
	s.expect(404, "GET", "/v1/remotes/nope/folders", nil)

	// A connection that a pair uses cannot be deleted.
	src := s.dir("in")
	s.expect(201, "POST", "/v1/inboxes", map[string]any{"name": "uses-it", "source": src, "destination": name + ":share/folder", "paused": true})
	out = s.expect(200, "GET", "/v1/remotes/"+name, nil)
	if fmt.Sprint(out["used_by"]) != "[uses-it]" {
		t.Errorf("used_by = %v", out["used_by"])
	}
	if out := s.expect(409, "DELETE", "/v1/remotes/"+name, nil); fmt.Sprint(out["used_by"]) != "[uses-it]" {
		t.Errorf("unexpected conflict answer: %v", out)
	}
	// The pair reports its destination as unreachable, and says so in the
	// attention list.
	s.waitFor("the unreachable destination to be reported", func() bool {
		for _, raw := range s.expect(200, "GET", "/v1/attention", nil)["items"].([]any) {
			if raw.(map[string]any)["kind"] == manage.KindDestination {
				return true
			}
		}
		return false
	})
	s.expect(200, "DELETE", "/v1/inboxes/uses-it", nil)
	s.expect(200, "DELETE", "/v1/remotes/"+name, nil)
	s.expect(404, "DELETE", "/v1/remotes/"+name, nil)
}

// The loopback listener serves reads and refuses every change.
func TestLoopbackListenerIsReadOnly(t *testing.T) {
	s := startService(t)
	var tcp string
	for _, addr := range s.srv.Addrs() {
		if addr.Network() == "tcp" {
			tcp = addr.String()
		}
	}
	// The status, and nothing else: not what describes the folders and
	// servers of the user, and above all not what uses the saved
	// connections, such as browsing a server.
	s.expect(201, "POST", "/v1/remotes", map[string]any{"name": "nas", "host": "nas-host.example"})
	status := func(path string, host string) int {
		t.Helper()
		req, _ := http.NewRequest("GET", "http://"+tcp+path, nil)
		if host != "" {
			req.Host = host
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, path := range []string{"/v1/health", "/v1/status", "/v1/history"} {
		if code := status(path, ""); code != 200 {
			t.Errorf("GET %s over TCP = %d, want 200", path, code)
		}
	}
	if code := status("/v1/status", "[::1]"); code != 200 {
		t.Errorf("GET with Host [::1] = %d, want 200", code)
	}
	events, err := http.Get("http://" + tcp + "/v1/events")
	if err != nil || events.StatusCode != 200 {
		t.Fatalf("GET /v1/events over TCP: %v %v", events, err)
	}
	events.Body.Close()
	for _, path := range []string{
		"/v1/inboxes", "/v1/inboxes/x", "/v1/settings", "/v1/remotes", "/v1/remotes/nas", "/v1/remotes/nas/folders",
		"/v1/remotes/nas/folders?path=share", "/v1/attention", "/v1/permissions", "/v1/status/", "/v1/nothing",
	} {
		if code := status(path, ""); code != http.StatusForbidden {
			t.Errorf("GET %s over TCP = %d, want 403", path, code)
		}
	}
	for _, c := range []struct{ method, path string }{
		{"POST", "/v1/inboxes"}, {"DELETE", "/v1/inboxes/x"}, {"PATCH", "/v1/settings"}, {"POST", "/v1/remotes"},
		{"POST", "/v1/pause"}, {"POST", "/v1/service/restart"},
	} {
		req, _ := http.NewRequest(c.method, "http://"+tcp+c.path, strings.NewReader("{}"))
		req.Header.Set(RequestHeader, "1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s over TCP = %d %s, want 403", c.method, c.path, resp.StatusCode, body)
		}
	}
}

// Restart is offered when the process can be restarted by its supervisor.
func TestRestartThroughAPI(t *testing.T) {
	s := startService(t)
	s.expect(501, "POST", "/v1/service/restart", nil)
	requested := make(chan struct{})
	s.srv.OnRestart = func() { close(requested) }
	s.expect(202, "POST", "/v1/service/restart", nil)
	select {
	case <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("the restart was not requested")
	}
}
