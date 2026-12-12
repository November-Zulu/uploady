// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package engine

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/November-Zulu/uploady/internal/journal"
)

const wait = 20 * time.Second

// Files present at startup and files arriving later are delivered with
// their directory structure, and the sources are removed.
func TestDeliverAndRemove(t *testing.T) {
	h := prepare(t, nil)
	want := map[string][]byte{
		"a.txt":                 []byte("hello"),
		"empty.dat":             {},
		"sub/b.bin":             randomBytes(300_000),
		"sub/deep/er/c.bin":     randomBytes(70_000),
		"spaced name ü/x y.txt": []byte("unicode and spaces"),
	}
	for name, data := range want {
		h.write(name, data)
	}
	h.start()
	h.waitDrained(wait)
	h.expectDest(want)

	// Files that arrive while the service is running are picked up by the
	// watcher.
	late := randomBytes(10_000)
	h.write("later/late.bin", late)
	want["later/late.bin"] = late
	h.waitDrained(wait)
	h.expectDest(want)

	st := h.status()
	if st.Delivered != int64(len(want)) {
		t.Errorf("delivered = %d, want %d", st.Delivered, len(want))
	}
	if st.Watcher != WatchActive {
		t.Errorf("watcher = %q, want %q", st.Watcher, WatchActive)
	}
	// Directories emptied by uploady are removed, the inbox root stays.
	entries, err := os.ReadDir(h.src)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != ".uploady" {
			t.Errorf("left behind in inbox: %s", entry.Name())
		}
	}
	// Nothing is left in the journal but history.
	if records := h.activeRecords(); len(records) != 0 {
		t.Errorf("active journal records left: %+v", records[0])
	}
	history, err := h.j.History(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != len(want) {
		t.Errorf("history has %d records, want %d", len(history), len(want))
	}
	for _, rec := range history {
		if rec.State != journal.StateDone || rec.SHA256 == "" || rec.VerifyMethod == "" || rec.CompletedAt.IsZero() {
			t.Errorf("incomplete history record: %+v", rec)
		}
	}
	if !h.eng.Status().Healthy {
		t.Errorf("service is not healthy: %v", h.eng.Status().Reasons)
	}
}

// A file that is still being written is not touched until it has been
// unchanged for stable_for, and is then delivered complete.
func TestIncompleteWriteIsNotTransferred(t *testing.T) {
	h := start(t, map[string]string{"stable_for": `"500ms"`})
	path := filepath.Join(h.src, "growing.bin")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	for range 12 {
		chunk := randomBytes(20_000)
		want.Write(chunk)
		if _, err := f.Write(chunk); err != nil {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond)
		if n := h.fault.Puts.Load(); n != 0 {
			t.Fatalf("an upload was started while the file was still being written")
		}
	}
	f.Close()
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"growing.bin": want.Bytes()})
	if n := h.fault.Puts.Load(); n != 1 {
		t.Errorf("uploads = %d, want 1", n)
	}
}

// Atomic rename-based submission: the temporary name is never transferred,
// the final name is.
func TestAtomicRenameSubmission(t *testing.T) {
	h := start(t, nil)
	data := randomBytes(100_000)
	tmp := filepath.Join(h.src, "report.pdf.tmp")
	writeFileAt(t, tmp, data[:50_000])
	time.Sleep(600 * time.Millisecond) // several times stable_for
	if n := h.fault.Puts.Load(); n != 0 {
		t.Fatalf("the temporary file was uploaded")
	}
	if st := h.status(); st.Settling+st.Queued+st.Active != 0 {
		t.Fatalf("the temporary file is being tracked: %+v", st)
	}
	writeFileAt(t, tmp, data)
	if err := os.Rename(tmp, filepath.Join(h.src, "report.pdf")); err != nil {
		t.Fatal(err)
	}
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"report.pdf": data})
}

// Large files are delivered intact.
func TestLargeFile(t *testing.T) {
	if testing.Short() {
		t.Skip("large file test skipped in short mode")
	}
	h := prepare(t, nil)
	data := randomBytes(96 << 20)
	h.write("big/video.mkv", data)
	h.start()
	h.waitDrained(2 * time.Minute)
	h.expectDest(map[string][]byte{"big/video.mkv": data})
}

// Excluded files, built in and configured, stay where they are.
func TestExclusions(t *testing.T) {
	h := prepare(t, map[string]string{"exclude": `["*.log", "private/**", "/top-only.txt"]`})
	keep := map[string][]byte{
		"debug.log":           []byte("log"),
		"sub/trace.log":       []byte("log"),
		"private/secret.txt":  []byte("secret"),
		"private/a/b/c.txt":   []byte("secret"),
		"top-only.txt":        []byte("x"),
		"download.crdownload": []byte("partial"),
		".DS_Store":           []byte("x"),
		"doc.docx.part":       []byte("partial"),
		"~$doc.docx":          []byte("lock"),
	}
	deliver := map[string][]byte{
		"doc.docx":         []byte("document"),
		"sub/top-only.txt": []byte("anchored patterns only match at the top"),
		"sub/data.csv":     []byte("1,2,3"),
	}
	for name, data := range keep {
		h.write(name, data)
	}
	for name, data := range deliver {
		h.write(name, data)
	}
	h.start()
	h.waitFor("delivery of the included files", wait, func() bool { return len(h.srcFiles()) == len(keep) })
	time.Sleep(500 * time.Millisecond)
	h.expectDest(deliver)
	got := h.srcFiles()
	for name := range keep {
		if _, ok := got[name]; !ok {
			t.Errorf("excluded file %q was removed from the inbox", name)
		}
	}
}

// Symbolic links are never followed and never transferred, whether they
// point at files or directories, inside or outside the inbox.
func TestSymlinksAreNotFollowed(t *testing.T) {
	h := prepare(t, nil)
	outside := t.TempDir()
	writeFileAt(t, filepath.Join(outside, "secret.txt"), []byte("must not leave this machine"))
	writeFileAt(t, filepath.Join(outside, "dir", "inner.txt"), []byte("neither must this"))
	h.write("real.txt", []byte("real"))
	h.write("realdir/file.txt", []byte("real too"))
	mustSymlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(h.src, "link-to-file"))
	mustSymlink(t, filepath.Join(outside, "dir"), filepath.Join(h.src, "link-to-dir"))
	mustSymlink(t, "/etc", filepath.Join(h.src, "etc"))
	mustSymlink(t, "does-not-exist", filepath.Join(h.src, "dangling"))
	h.start()
	h.waitFor("delivery of the real files", wait, func() bool { return len(h.srcFiles()) == 0 })
	time.Sleep(500 * time.Millisecond)
	h.expectDest(map[string][]byte{"real.txt": []byte("real"), "realdir/file.txt": []byte("real too")})

	// A file created through a symlinked directory after startup is not
	// picked up either.
	writeFileAt(t, filepath.Join(h.src, "link-to-dir", "new.txt"), []byte("written through the link"))
	if err := h.eng.Reconcile(""); err != nil {
		t.Fatal(err)
	}
	time.Sleep(800 * time.Millisecond)
	h.expectDest(map[string][]byte{"real.txt": []byte("real"), "realdir/file.txt": []byte("real too")})

	for _, name := range []string{"secret.txt", "dir/inner.txt", "dir/new.txt"} {
		if _, err := os.Stat(filepath.Join(outside, name)); err != nil {
			t.Errorf("file outside the inbox was touched: %v", err)
		}
	}
	for _, link := range []string{"link-to-file", "link-to-dir", "etc", "dangling"} {
		if _, err := os.Lstat(filepath.Join(h.src, link)); err != nil {
			t.Errorf("symlink %s was removed: %v", link, err)
		}
	}
	if st := h.status(); st.SkippedSpecial != 4 {
		t.Errorf("skipped_special = %d, want 4", st.SkippedSpecial)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// Without a watcher, periodic reconciliation alone delivers everything.
func TestPeriodicReconciliationWithoutWatcher(t *testing.T) {
	h := start(t, map[string]string{"watch": "false", "rescan_interval": `"300ms"`})
	time.Sleep(200 * time.Millisecond)
	data := randomBytes(5000)
	h.write("polled/file.bin", data)
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"polled/file.bin": data})
	if st := h.status(); st.Watcher != WatchPolling {
		t.Errorf("watcher = %q, want %q", st.Watcher, WatchPolling)
	}
}

// A manual reconcile finds files the watcher never reported.
func TestManualReconcile(t *testing.T) {
	h := start(t, map[string]string{"watch": "false", "rescan_interval": `"1h"`})
	h.waitFor("the first scan", wait, func() bool { return h.status().Scans >= 1 })
	data := randomBytes(5000)
	h.write("missed.bin", data)
	time.Sleep(400 * time.Millisecond)
	if n := len(h.destFiles()); n != 0 {
		t.Fatalf("file was delivered without any event or scan")
	}
	if err := h.eng.Reconcile("test"); err != nil {
		t.Fatal(err)
	}
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"missed.bin": data})
	if err := h.eng.Reconcile("nope"); err == nil {
		t.Error("reconcile of an unknown inbox must fail")
	}
}

// Many files arriving at once, with the configured concurrency.
func TestHighVolume(t *testing.T) {
	n := 1500
	if testing.Short() {
		n = 300
	}
	h := start(t, map[string]string{"transfers": "8", "service.max_transfers": "8"})
	want := map[string][]byte{}
	for i := range n {
		name := fmt.Sprintf("dir%02d/sub%d/file%04d.bin", i%25, i%3, i)
		data := randomBytes(200 + i%2000)
		want[name] = data
		h.write(name, data)
	}
	h.waitDrained(3 * time.Minute)
	h.expectDest(want)
	if got := h.status().Delivered; got != int64(n) {
		t.Errorf("delivered = %d, want %d", got, n)
	}
	if got := h.fault.Puts.Load(); got != int64(n) {
		t.Errorf("uploads = %d, want exactly %d (no file may be uploaded twice)", got, n)
	}
}

// The per-inbox and global concurrency limits are respected and used.
func TestConcurrencyLimits(t *testing.T) {
	h := prepare(t, map[string]string{"transfers": "6", "service.max_transfers": "3"})
	h.fault.SetPutDelay(150 * time.Millisecond)
	for i := range 12 {
		h.write(fmt.Sprintf("f%02d.bin", i), randomBytes(1000))
	}
	h.start()
	h.waitDrained(wait)
	if got := h.fault.MaxInFlight.Load(); got != 3 {
		t.Errorf("highest number of concurrent uploads = %d, want 3 (service.max_transfers)", got)
	}
}
