// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/November-Zulu/uploady/internal/failpoint"
)

// The tests in this file pin down defects found in review.

// Two inboxes deliver into the same destination, each with a different
// file of the same name, at the same time. Both must arrive: one under the
// name, the other as a conflict copy. Neither may overwrite, or clean up,
// the other.
func TestSameDestinationNameFromTwoInboxes(t *testing.T) {
	h := prepare(t, map[string]string{"service.max_transfers": "8"})
	src2 := filepath.Join(filepath.Dir(h.src), "inbox2")
	if err := os.MkdirAll(src2, 0o755); err != nil {
		t.Fatal(err)
	}
	// Slow uploads make the two transfers overlap for certain.
	h.fault.SetPutDelay(300 * time.Millisecond)
	const pairs = 6
	contents := map[string]bool{}
	for n := range pairs {
		a, b := randomBytes(40_000+n), randomBytes(50_000+n)
		name := fmt.Sprintf("IMG_%04d.jpg", n)
		h.write(name, a)
		writeFileAt(t, filepath.Join(src2, name), b)
		contents[string(a)], contents[string(b)] = true, true
	}
	h.startText(h.configText() + fmt.Sprintf("[[inbox]]\nname = \"second\"\nsource = %q\ndestination = %q\n", src2, h.dst))

	h.waitFor("both inboxes to drain", wait, func() bool {
		busy := 0
		for _, is := range h.eng.Status().Inboxes {
			busy += is.Settling + is.Queued + is.Active + is.Retrying + is.Held + is.WaitingOnline
		}
		return len(h.srcFiles()) == 0 && len(tree(t, src2)) == 0 && busy == 0
	})
	got := h.destFiles()
	if len(got) != 2*pairs {
		t.Errorf("destination holds %d objects, want %d: %v", len(got), 2*pairs, names(got))
	}
	for _, data := range got {
		delete(contents, string(data))
	}
	if len(contents) != 0 {
		t.Fatalf("DATA LOSS: %d file(s) were removed from their inbox but are not at the destination", len(contents))
	}
	var integrity int64
	for _, is := range h.eng.Status().Inboxes {
		integrity += is.IntegrityFailures
	}
	if integrity != 0 {
		t.Errorf("%d transfers saw each other's upload as corruption", integrity)
	}
}

// With verify = "size", a different file of the same name and the same
// size at the destination must not be mistaken for the file to deliver.
func TestSizeModeDoesNotTrustAnExistingObject(t *testing.T) {
	h := prepare(t, map[string]string{"verify": `"size"`})
	old := randomBytes(10_000)
	fresh := randomBytes(10_000)
	writeFileAt(t, filepath.Join(h.dst, "scan.bmp"), old)
	h.write("scan.bmp", fresh)
	h.start()
	h.waitDrained(wait)
	got := h.destFiles()
	if string(got["scan.bmp"]) != string(old) {
		t.Error("the existing object was modified")
	}
	delivered := false
	for _, data := range got {
		delivered = delivered || string(data) == string(fresh)
	}
	if !delivered || len(got) != 2 {
		t.Fatalf("DATA LOSS: the source was removed but its content is not at the destination: %v", names(got))
	}
}

// The path comes to name a directory in the instant before the source is
// quarantined. The directory is caught by the quarantine, recognised as not
// being the delivered file, and put back with its content.
//
// On a filesystem-like destination its content can then not be delivered:
// the delivered file "report" occupies the place of the directory "report".
// That is reported and held, and resolves once an operator moved the file.
func TestDirectorySwappedInAtCommit(t *testing.T) {
	h := prepare(t, nil)
	original := randomBytes(5_000)
	inner := randomBytes(7_000)
	h.write("report", original)
	var once sync.Once
	defer failpoint.Enable(failpoint.BeforeQuarantine, func() error {
		once.Do(func() {
			_ = os.Remove(filepath.Join(h.src, "report"))
			h.write("report/part1.bin", inner)
		})
		return nil
	})()
	h.start()
	h.waitFor("the file inside the directory to be held", wait, func() bool { return h.status().Held == 1 })
	if got := h.srcFiles(); string(got["report/part1.bin"]) != string(inner) {
		t.Fatalf("the directory was not put back intact: %v", names(got))
	}
	h.expectDest(map[string][]byte{"report": original})
	entries, _ := os.ReadDir(filepath.Join(h.src, ".uploady", "commit"))
	if len(entries) != 0 {
		t.Errorf("the quarantine is not empty: %v", entries)
	}
	st := h.status()
	if st.Orphans != 0 || len(st.Errors) != 1 || st.Errors[0].Class != ClassConflict {
		t.Errorf("unexpected status: orphans=%d errors=%+v", st.Orphans, st.Errors)
	}

	// The operator moves the file out of the way.
	if err := os.Rename(filepath.Join(h.dst, "report"), filepath.Join(h.dst, "report.old")); err != nil {
		t.Fatal(err)
	}
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"report.old": original, "report/part1.bin": inner})
}

// A change made after the journal record was written but before the last
// look at the source is caught by that look: the file is not even
// quarantined.
func TestChangedJustBeforeQuarantine(t *testing.T) {
	for _, recheck := range []string{"rehash", "fingerprint"} {
		t.Run(recheck, func(t *testing.T) {
			h := prepare(t, map[string]string{"source_recheck": `"` + recheck + `"`})
			original := randomBytes(30_000)
			final := randomBytes(30_000) // same size
			h.write("a.bin", original)
			path := filepath.Join(h.src, "a.bin")
			var once sync.Once
			defer failpoint.Enable(failpoint.AfterCommittingRecord, func() error {
				once.Do(func() {
					// Rewrite in place and put the modification time back:
					// only the inode change time gives this away.
					fi, _ := os.Stat(path)
					f, _ := os.OpenFile(path, os.O_WRONLY, 0)
					_, _ = f.Write(final)
					f.Close()
					_ = os.Chtimes(path, fi.ModTime(), fi.ModTime())
				})
				return nil
			})()
			h.start()
			h.waitDrained(wait)
			delivered := map[string]bool{}
			for _, data := range h.destFiles() {
				delivered[string(data)] = true
			}
			if !delivered[string(final)] {
				t.Fatalf("DATA LOSS: the rewritten file was removed without being delivered: %v", names(h.destFiles()))
			}
		})
	}
}

// The rescue directory never loses a file to a name collision: rescuing
// twice for the same path keeps both.
func TestRescueTwiceKeepsBoth(t *testing.T) {
	h := prepare(t, nil)
	h.write("doc.txt", randomBytes(1000))
	var mu sync.Mutex
	round := 0
	kept := [][]byte{}
	// Every time the file is about to be quarantined, replace it with a
	// new version; every time it has been quarantined, put yet another
	// version in its place. Do this for two rounds.
	defer failpoint.Enable(failpoint.BeforeQuarantine, func() error {
		mu.Lock()
		defer mu.Unlock()
		if round < 2 {
			data := randomBytes(1000 + round)
			kept = append(kept, data)
			h.writeAtomic("doc.txt", data)
		}
		return nil
	})()
	defer failpoint.Enable(failpoint.AfterQuarantine, func() error {
		mu.Lock()
		defer mu.Unlock()
		if round < 2 {
			round++
			h.write("doc.txt", randomBytes(2000+round))
		}
		return nil
	})()
	h.start()
	h.waitDrained(wait)

	rescuedDir := filepath.Join(h.src, ".uploady", "rescued")
	entries, err := os.ReadDir(rescuedDir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected two rescued files, got %v (%v)", entries, err)
	}
	found := map[string]bool{}
	for _, entry := range entries {
		data, _ := os.ReadFile(filepath.Join(rescuedDir, entry.Name()))
		found[string(data)] = true
	}
	for n, data := range kept {
		if !found[string(data)] {
			t.Errorf("rescued version %d was lost", n)
		}
	}
	if commit, _ := os.ReadDir(filepath.Join(h.src, ".uploady", "commit")); len(commit) != 0 {
		t.Errorf("the quarantine is not empty: %v", commit)
	}
}

// A local destination whose volume is unmounted while the service runs:
// nothing may be written to the empty mount point that is left behind, the
// sources stay, and delivery resumes when the volume is back.
func TestLocalDestinationUnmounted(t *testing.T) {
	h := preparePlain(t, nil)
	first := randomBytes(10_000)
	h.write("first.bin", first)
	h.start()
	h.waitDrained(wait)

	mnt := filepath.Dir(h.dst)
	if err := os.Rename(mnt, mnt+".unmounted"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(mnt, 0o755); err != nil { // the mount point remains
		t.Fatal(err)
	}
	second := randomBytes(20_000)
	h.write("sub/second.bin", second)
	h.waitFor("the destination to be reported unavailable", wait, func() bool {
		st := h.status()
		return !st.Online && st.DestinationError != ""
	})
	time.Sleep(500 * time.Millisecond)
	if entries, _ := os.ReadDir(mnt); len(entries) != 0 {
		t.Fatalf("something was written below the empty mount point: %v", entries)
	}
	if got := h.srcFiles(); string(got["sub/second.bin"]) != string(second) {
		t.Fatal("the source was removed while the destination was unavailable")
	}

	if err := os.Remove(mnt); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(mnt+".unmounted", mnt); err != nil {
		t.Fatal(err)
	}
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"first.bin": first, "sub/second.bin": second})
}

// rclone's local backend does not see symbolic links, but an upload would
// replace one. A symbolic link in the way is a collision like any other.
func TestSymlinkAtLocalDestinationIsNotReplaced(t *testing.T) {
	h := preparePlain(t, nil)
	target := filepath.Join(t.TempDir(), "target.txt")
	writeFileAt(t, target, []byte("what the link points at"))
	mustSymlink(t, target, filepath.Join(h.dst, "a.txt"))
	data := []byte("incoming")
	h.write("a.txt", data)
	h.start()
	h.waitDrained(wait)

	if fi, err := os.Lstat(filepath.Join(h.dst, "a.txt")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the symbolic link at the destination was replaced (%v)", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "what the link points at" {
		t.Fatal("the target of the symbolic link was overwritten")
	}
	delivered := false
	for name, content := range h.destFiles() {
		if strings.HasPrefix(name, "a.conflict-") && string(content) == string(data) {
			delivered = true
		}
	}
	if !delivered {
		t.Errorf("the file was not delivered as a conflict copy: %v", names(h.destFiles()))
	}
}

// Delivery to a plain local destination, as used for mounted shares, goes
// through the same lifecycle (this exercises the sync to stable storage).
func TestPlainLocalDestination(t *testing.T) {
	h := preparePlain(t, nil)
	want := map[string][]byte{"a.bin": randomBytes(100_000), "d/e/f.bin": randomBytes(10), "empty": {}}
	for name, data := range want {
		h.write(name, data)
	}
	h.start()
	h.waitDrained(wait)
	h.expectDest(want)
	if !h.eng.Status().Healthy {
		t.Errorf("not healthy: %v", h.eng.Status().Reasons)
	}
}

// Entries that cannot be read are not silently skipped: they are counted,
// listed and make the service report as degraded.
func TestUnreadableEntriesAreReported(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	h := prepare(t, nil)
	h.write("ok.txt", []byte("ok"))
	h.write("locked/hidden.txt", []byte("cannot be read"))
	if err := os.Chmod(filepath.Join(h.src, "locked"), 0o000); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.waitFor("the readable file to be delivered", wait, func() bool { return len(h.destFiles()) == 1 })
	h.waitFor("the problem to be reported", wait, func() bool { return h.status().ScanProblems == 1 })
	st := h.status()
	if len(st.ScanProblemSamples) != 1 || !strings.Contains(st.ScanProblemSamples[0], "locked") {
		t.Errorf("unexpected samples: %v", st.ScanProblemSamples)
	}
	if h.eng.Status().Healthy {
		t.Error("an unreadable directory must make the service report as degraded")
	}
	// Once readable, the file is delivered and the problem clears.
	if err := os.Chmod(filepath.Join(h.src, "locked"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.Reconcile(""); err != nil {
		t.Fatal(err)
	}
	h.waitDrained(wait)
	h.waitFor("the problem to clear", wait, func() bool { return h.status().ScanProblems == 0 })
}
