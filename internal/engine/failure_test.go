// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/November-Zulu/uploady/internal/failpoint"
	"github.com/November-Zulu/uploady/internal/journal"
)

// A file identical to one already at the destination (a duplicate
// submission) is not uploaded again, and its source is removed.
func TestDuplicateSubmission(t *testing.T) {
	h := prepare(t, nil)
	data := randomBytes(40_000)
	writeFileAt(t, filepath.Join(h.dst, "dup/report.pdf"), data)
	h.write("dup/report.pdf", data)
	h.start()
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"dup/report.pdf": data})
	if n := h.fault.Puts.Load(); n != 0 {
		t.Errorf("uploads = %d, want 0: identical content must not be uploaded again", n)
	}
	if st := h.status(); st.AlreadyPresent != 1 || st.Delivered != 1 {
		t.Errorf("already_present = %d, delivered = %d, want 1 and 1", st.AlreadyPresent, st.Delivered)
	}

	// Submitting the same file again, and again, changes nothing.
	for range 2 {
		h.write("dup/report.pdf", data)
		h.waitDrained(wait)
	}
	h.expectDest(map[string][]byte{"dup/report.pdf": data})
	if n := h.fault.Puts.Load(); n != 0 {
		t.Errorf("uploads = %d, want 0", n)
	}
}

// A different file of the same name at the destination is never
// overwritten: the new file is delivered under a deterministic alternative
// name.
func TestCollisionIsNeverOverwritten(t *testing.T) {
	h := prepare(t, nil)
	existing := []byte("the file that was there first")
	incoming := randomBytes(30_000)
	writeFileAt(t, filepath.Join(h.dst, "docs/report.pdf"), existing)
	h.write("docs/report.pdf", incoming)
	h.start()
	h.waitDrained(wait)

	got := h.destFiles()
	if string(got["docs/report.pdf"]) != string(existing) {
		t.Fatalf("the existing destination file was modified")
	}
	var conflict string
	for name := range got {
		if name != "docs/report.pdf" {
			conflict = name
		}
	}
	if len(got) != 2 || !strings.HasPrefix(conflict, "docs/report.conflict-") || !strings.HasSuffix(conflict, ".pdf") {
		t.Fatalf("unexpected destination content: %v", names(got))
	}
	if string(got[conflict]) != string(incoming) {
		t.Fatalf("conflict copy has wrong content")
	}
	if st := h.status(); st.Conflicts != 1 {
		t.Errorf("conflicts = %d, want 1", st.Conflicts)
	}

	// The same content submitted again maps to the same conflict name and
	// is recognised as delivered: no third copy appears.
	puts := h.fault.Puts.Load()
	h.write("docs/report.pdf", incoming)
	h.waitDrained(wait)
	if len(h.destFiles()) != 2 || h.fault.Puts.Load() != puts {
		t.Errorf("resubmission created another copy: %v", names(h.destFiles()))
	}

	// A third, different version gets its own conflict name.
	third := randomBytes(1000)
	h.write("docs/report.pdf", third)
	h.waitDrained(wait)
	if got := h.destFiles(); len(got) != 3 || string(got["docs/report.pdf"]) != string(existing) {
		t.Errorf("unexpected destination content: %v", names(got))
	}
}

// With on_conflict = "hold" the file stays in the inbox and the collision
// is reported.
func TestCollisionHold(t *testing.T) {
	h := prepare(t, map[string]string{"on_conflict": `"hold"`})
	existing := []byte("already there")
	incoming := []byte("something else entirely")
	writeFileAt(t, filepath.Join(h.dst, "a.txt"), existing)
	h.write("a.txt", incoming)
	h.start()
	h.waitFor("the file to be held", wait, func() bool { return h.status().Held == 1 })
	h.expectDest(map[string][]byte{"a.txt": existing})
	if got := h.srcFiles(); string(got["a.txt"]) != string(incoming) {
		t.Fatalf("held source file is gone or changed")
	}
	st := h.status()
	if len(st.Errors) != 1 || st.Errors[0].Class != ClassConflict || !st.Errors[0].Held {
		t.Errorf("unexpected errors: %+v", st.Errors)
	}
	if h.eng.Status().Healthy {
		t.Error("a held file must make the service report as degraded")
	}
	if n := h.fault.Puts.Load(); n != 0 {
		t.Errorf("uploads = %d, want 0", n)
	}

	// Once the operator has dealt with the collision the file goes through.
	if err := os.Remove(filepath.Join(h.dst, "a.txt")); err != nil {
		t.Fatal(err)
	}
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"a.txt": incoming})
}

// A directory in the way of a file is a collision too.
func TestCollisionWithDirectory(t *testing.T) {
	h := prepare(t, nil)
	writeFileAt(t, filepath.Join(h.dst, "name/inner.txt"), []byte("inside a directory called name"))
	data := []byte("a file called name")
	h.write("name", data)
	h.start()
	h.waitDrained(wait)
	got := h.destFiles()
	if len(got) != 2 || string(got["name/inner.txt"]) != "inside a directory called name" {
		t.Fatalf("unexpected destination content: %v", names(got))
	}
}

// A file modified while it is being uploaded: the upload is aborted, no
// trace of it is left at the destination, and the final version is
// delivered.
func TestModifiedDuringUpload(t *testing.T) {
	h := prepare(t, nil)
	original := randomBytes(3 << 20)
	final := randomBytes(1 << 20)
	h.write("video.mov", original)
	var once sync.Once
	defer failpoint.Enable(failpoint.MidUpload, func() error {
		once.Do(func() { h.write("video.mov", final) })
		return nil
	})()
	h.start()
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"video.mov": final})
	if st := h.status(); st.ChangedDuring == 0 {
		t.Errorf("the change during the transfer was not noticed")
	}
}

// A file replaced (by rename, so with a new inode) while it is being
// uploaded.
func TestReplacedDuringUpload(t *testing.T) {
	h := prepare(t, nil)
	original := randomBytes(3 << 20)
	final := randomBytes(3 << 20) // same size, different file
	h.write("data.bin", original)
	var once sync.Once
	defer failpoint.Enable(failpoint.MidUpload, func() error {
		once.Do(func() { h.writeAtomic("data.bin", final) })
		return nil
	})()
	h.start()
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"data.bin": final})
}

// A file deleted while it is being uploaded simply ends the transfer.
func TestDeletedDuringUpload(t *testing.T) {
	h := prepare(t, nil)
	h.write("gone.bin", randomBytes(3<<20))
	var once sync.Once
	defer failpoint.Enable(failpoint.MidUpload, func() error {
		once.Do(func() { _ = os.Remove(filepath.Join(h.src, "gone.bin")) })
		return nil
	})()
	h.start()
	h.waitFor("the transfer to end", wait, func() bool {
		st := h.status()
		return h.fault.Puts.Load() > 0 && st.Settling+st.Queued+st.Active+st.Retrying == 0
	})
	h.expectDest(map[string][]byte{})
	if records := h.activeRecords(); len(records) != 0 {
		h.eng.Reconcile("")
		h.waitFor("the stale journal record to be removed", wait, func() bool { return len(h.activeRecords()) == 0 })
	}
}

// A file modified after its delivery was verified but before it is removed
// is not removed. The delivered version stays, the new version is delivered
// next to it.
func TestModifiedAfterVerification(t *testing.T) {
	h := prepare(t, nil)
	original := randomBytes(50_000)
	final := randomBytes(60_000)
	h.write("notes.txt", original)
	var once sync.Once
	defer failpoint.Enable(failpoint.AfterVerify, func() error {
		once.Do(func() { h.write("notes.txt", final) })
		return nil
	})()
	h.start()
	h.waitDrained(wait)
	got := h.destFiles()
	if len(got) != 2 || string(got["notes.txt"]) != string(original) {
		t.Fatalf("unexpected destination content: %v", names(got))
	}
	for name, data := range got {
		if name != "notes.txt" && string(data) != string(final) {
			t.Errorf("the new version was not delivered intact as %s", name)
		}
	}
}

// A file replaced in the instant between the last check and its removal:
// the quarantine catches the new file, recognises that it is not the
// delivered one and puts it back. Nothing is lost.
func TestReplacedAtCommit(t *testing.T) {
	for _, recheck := range []string{"rehash", "fingerprint"} {
		t.Run(recheck, func(t *testing.T) {
			h := prepare(t, map[string]string{"source_recheck": `"` + recheck + `"`})
			original := randomBytes(50_000)
			final := randomBytes(50_000)
			h.write("sub/doc.txt", original)
			var once sync.Once
			defer failpoint.Enable(failpoint.BeforeQuarantine, func() error {
				once.Do(func() { h.writeAtomic("sub/doc.txt", final) })
				return nil
			})()
			h.start()
			h.waitDrained(wait)
			got := h.destFiles()
			if len(got) != 2 || string(got["sub/doc.txt"]) != string(original) {
				t.Fatalf("unexpected destination content: %v", names(got))
			}
			for name, data := range got {
				if name != "sub/doc.txt" && string(data) != string(final) {
					t.Errorf("the replacement was not delivered intact as %s", name)
				}
			}
		})
	}
}

// The worst case of the above: the quarantined file is not the delivered
// one, and by the time that is known a third file has appeared under the
// name. The quarantined file can then not be put back; it is kept aside
// rather than deleted or overwritten.
func TestRescueWhenRestoreIsBlocked(t *testing.T) {
	h := prepare(t, nil)
	original := randomBytes(20_000)
	second := randomBytes(20_000)
	third := randomBytes(20_000)
	h.write("doc.txt", original)
	var once1, once2 sync.Once
	defer failpoint.Enable(failpoint.BeforeQuarantine, func() error {
		once1.Do(func() { h.writeAtomic("doc.txt", second) })
		return nil
	})()
	defer failpoint.Enable(failpoint.AfterQuarantine, func() error {
		once2.Do(func() { h.write("doc.txt", third) })
		return nil
	})()
	h.start()
	h.waitDrained(wait)

	// The first and third versions were delivered; the second sits in the
	// rescue directory, intact, waiting for an operator.
	delivered := map[string]bool{}
	for _, data := range h.destFiles() {
		delivered[string(data)] = true
	}
	if !delivered[string(original)] || !delivered[string(third)] || delivered[string(second)] || len(delivered) != 2 {
		t.Fatalf("unexpected destination content: %v", names(h.destFiles()))
	}
	rescued, err := os.ReadDir(filepath.Join(h.src, ".uploady", "rescued"))
	if err != nil || len(rescued) != 1 {
		t.Fatalf("expected exactly one rescued file, got %v (%v)", rescued, err)
	}
	data, err := os.ReadFile(filepath.Join(h.src, ".uploady", "rescued", rescued[0].Name()))
	if err != nil || string(data) != string(second) {
		t.Fatalf("rescued file is not intact: %v", err)
	}
	if !strings.Contains(h.logs.String(), "needs manual attention") {
		t.Error("the rescue was not reported")
	}
}

// Uploads that fail part way are retried with backoff until they succeed,
// and leave nothing partial behind.
func TestInterruptedUploadsAreRetried(t *testing.T) {
	h := prepare(t, nil)
	data := randomBytes(2 << 20)
	h.write("flaky.bin", data)
	h.fault.FailPutsMidway(3)
	h.start()
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"flaky.bin": data})
	if puts := h.fault.Puts.Load(); puts != 4 {
		t.Errorf("uploads = %d, want 4 (three failures and one success)", puts)
	}
	if st := h.status(); st.Failures != 3 {
		t.Errorf("failed attempts = %d, want 3", st.Failures)
	}
	history, _ := h.j.History(1)
	if len(history) != 1 || history[0].Attempts != 4 {
		t.Errorf("journal does not show 4 attempts: %+v", history)
	}
}

// While the destination is unreachable files queue up untouched; when it
// comes back they are delivered without any intervention.
func TestOfflineQueueAndResume(t *testing.T) {
	h := prepare(t, nil)
	h.fault.SetOffline(true)
	want := map[string][]byte{}
	for _, name := range []string{"a.bin", "b/b.bin", "c/c/c.bin"} {
		want[name] = randomBytes(10_000)
		h.write(name, want[name])
	}
	h.start()
	h.waitFor("the files to queue up", wait, func() bool { return h.status().Queued == 3 })
	time.Sleep(700 * time.Millisecond)
	st := h.status()
	if st.Online || st.DestinationError == "" || st.OfflineSince == nil {
		t.Errorf("destination not reported as offline: %+v", st)
	}
	if h.eng.Status().Healthy {
		t.Error("an unreachable destination must make the service report as degraded")
	}
	if len(h.srcFiles()) != 3 || len(h.destFiles()) != 0 || h.fault.Puts.Load() != 0 {
		t.Fatalf("something was transferred or removed while offline")
	}

	h.fault.SetOffline(false)
	h.waitDrained(wait)
	h.expectDest(want)
	if st := h.status(); !st.Online || st.Failures != 0 {
		t.Errorf("after reconnect: online = %v, failed attempts = %d", st.Online, st.Failures)
	}
}

// The destination disappearing in the middle of operation pauses the
// inbox; the file in flight is not counted as failed and resumes.
func TestDestinationGoesOfflineMidTransfer(t *testing.T) {
	h := prepare(t, nil)
	data := randomBytes(500_000)
	h.write("a.bin", data)
	var once sync.Once
	h.fault.OnPut(func(string) {
		once.Do(func() { h.fault.SetOffline(true) })
	})
	h.start()
	h.waitFor("the outage to be noticed", wait, func() bool {
		st := h.status()
		return !st.Online && st.WaitingOnline == 1
	})
	if len(h.srcFiles()) != 1 || len(h.destFiles()) != 0 {
		t.Fatalf("unexpected state while offline: inbox %v, dest %v", names(h.srcFiles()), names(h.destFiles()))
	}
	// Files dropped during the outage wait as well.
	other := randomBytes(1000)
	h.write("during-outage.bin", other)
	time.Sleep(600 * time.Millisecond)
	if len(h.destFiles()) != 0 {
		t.Fatalf("a file was delivered while the destination was offline")
	}
	h.fault.SetOffline(false)
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"a.bin": data, "during-outage.bin": other})
	if st := h.status(); st.Failures != 0 {
		t.Errorf("failed attempts = %d, want 0: an outage is not the file's failure", st.Failures)
	}
}

// The destination becomes unreachable after the upload completed but before
// it could be verified. The source must stay until verification was
// possible; nothing is uploaded twice.
func TestOfflineBetweenUploadAndVerification(t *testing.T) {
	h := prepare(t, nil)
	data := randomBytes(100_000)
	h.write("a.bin", data)
	var once sync.Once
	defer failpoint.Enable(failpoint.AfterUpload, func() error {
		once.Do(func() { h.fault.SetOffline(true) })
		return nil
	})()
	h.start()
	h.waitFor("the outage to be noticed", wait, func() bool {
		st := h.status()
		return !st.Online && st.WaitingOnline == 1
	})
	time.Sleep(300 * time.Millisecond)
	if got := h.srcFiles(); string(got["a.bin"]) != string(data) {
		t.Fatal("the source was removed although delivery could not be verified")
	}
	h.fault.SetOffline(false)
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"a.bin": data})
	if puts := h.fault.Puts.Load(); puts != 1 {
		t.Errorf("uploads = %d, want 1", puts)
	}
}

// An object that arrives corrupted although the upload reported success is
// caught by the independent verification. The source is not deleted, the
// corrupt object is removed and the retry delivers the file intact.
func TestIntegrityFailureIsDetected(t *testing.T) {
	h := prepare(t, nil)
	data := randomBytes(200_000)
	h.write("precious.raw", data)
	h.fault.CorruptPuts(1)

	// At the moment the retry starts, the source must still be there.
	sourceSurvived := false
	var once sync.Once
	defer failpoint.Enable(failpoint.AfterHash, func() error {
		if h.fault.Stored.Load() == 1 {
			once.Do(func() {
				got, err := os.ReadFile(filepath.Join(h.src, "precious.raw"))
				sourceSurvived = err == nil && string(got) == string(data)
			})
		}
		return nil
	})()

	h.start()
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"precious.raw": data})
	st := h.status()
	if st.IntegrityFailures != 1 {
		t.Errorf("integrity failures = %d, want 1", st.IntegrityFailures)
	}
	if !sourceSurvived {
		t.Error("the source did not survive the corrupted upload")
	}
	if h.fault.Stored.Load() != 2 {
		t.Errorf("stored uploads = %d, want 2", h.fault.Stored.Load())
	}
	if !strings.Contains(h.logs.String(), "integrity check of delivered object failed") {
		t.Error("the integrity failure was not logged")
	}
}

// With size-only verification the same corruption goes unnoticed, which is
// why that mode has to be chosen explicitly. This test documents the
// difference.
func TestSizeOnlyVerificationMissesCorruption(t *testing.T) {
	h := prepare(t, map[string]string{"verify": `"size"`})
	data := randomBytes(50_000)
	h.write("a.bin", data)
	h.fault.CorruptPuts(1)
	h.start()
	h.waitDrained(wait)
	if got := h.destFiles()["a.bin"]; string(got) == string(data) {
		t.Fatal("the fault injection did not corrupt the object")
	}
	if st := h.status(); st.IntegrityFailures != 0 {
		t.Errorf("size-only verification unexpectedly noticed the corruption")
	}
}

// Successful delivery followed by a failed local deletion: the file stays,
// the journal records that delivery was verified, and once the deletion is
// possible it is completed without uploading anything again.
func TestDeletionFailureAfterDelivery(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("permissions do not restrict root")
	}
	h := prepare(t, nil)
	data := randomBytes(80_000)
	h.write("locked/a.bin", data)
	locked := filepath.Join(h.src, "locked")
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.waitFor("the deletion failure", wait, func() bool {
		st := h.status()
		return len(st.Errors) == 1 && st.Errors[0].Class == ClassCommit
	})
	h.expectDest(map[string][]byte{"locked/a.bin": data})
	if got := h.srcFiles(); string(got["locked/a.bin"]) != string(data) {
		t.Fatal("the source is gone although its deletion failed")
	}
	h.waitFor("the journal to record verified delivery with a failed deletion", wait, func() bool {
		records := h.activeRecords()
		return len(records) == 1 && records[0].State == journal.StateVerified && records[0].LastError != ""
	})

	// The situation also survives a restart.
	h.restart()
	h.waitFor("the deletion failure after restart", wait, func() bool {
		st := h.status()
		return len(st.Errors) == 1 && st.Errors[0].Class == ClassCommit
	})

	if err := os.Chmod(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"locked/a.bin": data})
	if puts := h.fault.Puts.Load(); puts != 1 {
		t.Errorf("uploads = %d, want 1: the retry must recognise the delivered object", puts)
	}
	if records := h.activeRecords(); len(records) != 0 {
		t.Errorf("active journal records left: %+v", records[0])
	}
}

// An error while the source sits in the quarantine (here: injected right
// after the rename) is recovered by the next scan.
func TestCommitInterruptedInQuarantine(t *testing.T) {
	for _, point := range []string{failpoint.AfterQuarantine, failpoint.BeforeUnlink} {
		t.Run(point, func(t *testing.T) {
			h := prepare(t, nil)
			data := randomBytes(20_000)
			h.write("dir/a.bin", data)
			var once sync.Once
			defer failpoint.Enable(point, func() error {
				var err error
				once.Do(func() { err = errors.New("injected I/O error") })
				return err
			})()
			h.start()
			h.waitDrained(wait)
			h.waitFor("the journal to settle", wait, func() bool { return len(h.activeRecords()) == 0 })
			h.expectDest(map[string][]byte{"dir/a.bin": data})
			entries, _ := os.ReadDir(filepath.Join(h.src, ".uploady", "commit"))
			if len(entries) != 0 {
				t.Errorf("quarantine is not empty: %v", entries)
			}
			if puts := h.fault.Puts.Load(); puts != 1 {
				t.Errorf("uploads = %d, want 1", puts)
			}
			if got := h.status().Delivered; got != 1 {
				t.Errorf("delivered = %d, want 1", got)
			}
		})
	}
}

// A file of unknown origin in the commit quarantine is never touched and is
// reported.
func TestQuarantineOrphanIsLeftAlone(t *testing.T) {
	h := prepare(t, nil)
	orphan := filepath.Join(h.src, ".uploady", "commit", "0123456789abcdef0123456789abcdef")
	writeFileAt(t, orphan, []byte("who knows what this is"))
	h.write("normal.txt", []byte("normal"))
	h.start()
	h.waitFor("delivery of the normal file", wait, func() bool { return len(h.destFiles()) == 1 })
	h.waitFor("the orphan to be reported", wait, func() bool { return h.status().Orphans == 1 })
	if data, err := os.ReadFile(orphan); err != nil || string(data) != "who knows what this is" {
		t.Fatalf("the orphan was touched: %v", err)
	}
	h.expectDest(map[string][]byte{"normal.txt": []byte("normal")})
	if h.eng.Status().Healthy {
		t.Error("an orphan must make the service report as degraded")
	}
}

// Graceful shutdown lets a transfer in flight finish.
func TestGracefulShutdownFinishesTransfer(t *testing.T) {
	h := prepare(t, nil)
	data := randomBytes(100_000)
	h.write("slow.bin", data)
	h.fault.SetPutDelay(700 * time.Millisecond)
	h.start()
	h.waitFor("the upload to start", wait, func() bool { return h.fault.Puts.Load() == 1 })
	h.stop()
	h.expectDest(map[string][]byte{"slow.bin": data})
	if len(h.srcFiles()) != 0 {
		t.Error("the source was not removed although the transfer completed")
	}
}

// When the grace period is too short the transfer is aborted cleanly: the
// source stays, nothing partial is left, and the next start delivers.
func TestShutdownAbortsAfterGracePeriod(t *testing.T) {
	h := prepare(t, map[string]string{"service.shutdown_grace": `"100ms"`})
	data := randomBytes(100_000)
	h.write("slow.bin", data)
	h.fault.SetPutDelay(5 * time.Second)
	h.start()
	h.waitFor("the upload to start", wait, func() bool { return h.fault.Puts.Load() == 1 })
	began := time.Now()
	h.stop()
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("shutdown took %v, the grace period was 100ms", took)
	}
	h.expectDest(map[string][]byte{})
	if got := h.srcFiles(); string(got["slow.bin"]) != string(data) {
		t.Fatal("the source did not survive the aborted transfer")
	}
	h.fault.SetPutDelay(0)
	h.start()
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"slow.bin": data})
}

// The source directory being replaced (a volume remounted, the directory
// deleted and recreated) is noticed; the inbox reopens it and carries on.
func TestSourceDirectoryReplaced(t *testing.T) {
	h := start(t, map[string]string{"rescan_interval": `"300ms"`})
	h.write("before.txt", []byte("before"))
	h.waitDrained(wait)

	if err := os.Rename(h.src, h.src+".old"); err != nil {
		t.Fatal(err)
	}
	h.waitFor("the missing source to be reported", wait, func() bool { return h.status().SourceError != "" })
	if h.eng.Status().Healthy {
		t.Error("a missing source must make the service report as degraded")
	}
	if err := os.Mkdir(h.src, 0o755); err != nil {
		t.Fatal(err)
	}
	h.write("after.txt", []byte("after"))
	// The statistics survive the reopening of the inbox.
	h.waitFor("recovery", wait, func() bool { return h.status().Delivered == 2 && h.status().SourceError == "" })
	h.expectDest(map[string][]byte{"before.txt": []byte("before"), "after.txt": []byte("after")})
}

// Failed files can be retried on demand instead of waiting for the backoff.
func TestRetryNow(t *testing.T) {
	h := prepare(t, map[string]string{"retry_min": `"1h"`, "retry_max": `"1h"`})
	data := randomBytes(1000)
	h.write("a.bin", data)
	h.fault.FailPuts(1)
	h.start()
	h.waitFor("the failure", wait, func() bool { return h.status().Retrying == 1 })
	n, err := h.eng.RetryNow("")
	if err != nil || n != 1 {
		t.Fatalf("RetryNow = %d, %v", n, err)
	}
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"a.bin": data})
}
