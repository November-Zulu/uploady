// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/failpoint"
)

// secondInbox returns the configuration of an additional inbox next to the
// one of the harness, delivering into a subdirectory of the destination.
func (h *harness) secondInbox(name string) config.Inbox {
	h.t.Helper()
	src := filepath.Join(filepath.Dir(h.src), name)
	if err := os.MkdirAll(src, 0o755); err != nil {
		h.t.Fatal(err)
	}
	in := h.cfg.Inboxes[0]
	in.Name = name
	in.Source = src
	return in
}

func (h *harness) inboxStatus(name string) *InboxStatus {
	for _, is := range h.eng.Status().Inboxes {
		if is.Name == name {
			return &is
		}
	}
	return nil
}

// Inboxes can be added and removed while the service runs.
func TestAddAndRemoveInboxWhileRunning(t *testing.T) {
	h := start(t, nil)
	h.write("first.txt", []byte("first"))
	h.waitDrained(wait)

	second := h.secondInbox("second")
	writeFileAt(t, filepath.Join(second.Source, "sub/second.txt"), []byte("second"))
	if err := h.eng.AddInbox(second); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.AddInbox(second); err == nil {
		t.Error("adding an inbox twice must fail")
	}
	h.waitFor("the new inbox to deliver", wait, func() bool {
		is := h.inboxStatus("second")
		return is != nil && is.Delivered == 1
	})
	h.expectDest(map[string][]byte{"first.txt": []byte("first"), "sub/second.txt": []byte("second")})
	if got := len(h.eng.Inboxes()); got != 2 {
		t.Fatalf("Inboxes() has %d entries, want 2", got)
	}

	// Remove it again. Files that are still in its folder stay there, and
	// nothing more is transferred from it.
	removal, err := h.eng.RemoveInbox(context.Background(), "second")
	if err != nil {
		t.Fatal(err)
	}
	if len(removal.Leftover) != 0 {
		t.Errorf("unexpected leftovers: %v", removal.Leftover)
	}
	writeFileAt(t, filepath.Join(second.Source, "after-removal.txt"), []byte("stays"))
	time.Sleep(600 * time.Millisecond)
	if h.inboxStatus("second") != nil {
		t.Error("the removed inbox is still reported")
	}
	if _, err := os.Stat(filepath.Join(second.Source, "after-removal.txt")); err != nil {
		t.Errorf("a file in a removed inbox was touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(second.Source, ".uploady")); !os.IsNotExist(err) {
		t.Errorf("uploady's directory was left in the removed inbox (%v)", err)
	}
	h.expectDest(map[string][]byte{"first.txt": []byte("first"), "sub/second.txt": []byte("second")})
	if _, err := h.eng.RemoveInbox(context.Background(), "second"); err == nil {
		t.Error("removing an unknown inbox must fail")
	}
	// The first inbox is unaffected.
	h.write("still-works.txt", []byte("yes"))
	h.waitFor("the first inbox to keep delivering", wait, func() bool { return h.inboxStatus("test").Delivered == 2 })
}

// Removing an inbox lets the transfer in flight finish and leaves nothing
// behind in the journal.
func TestRemoveInboxWaitsForTransferInFlight(t *testing.T) {
	h := prepare(t, nil)
	data := randomBytes(200_000)
	h.write("slow.bin", data)
	h.write("held-back.bin", randomBytes(1000))
	h.fault.SetPutDelay(600 * time.Millisecond)
	h.settings["transfers"] = "1"
	h.start()
	h.waitFor("the upload to start", wait, func() bool { return h.fault.Puts.Load() == 1 })

	if _, err := h.eng.RemoveInbox(context.Background(), "test"); err != nil {
		t.Fatal(err)
	}
	// The file that was being uploaded is delivered completely and its
	// source removed; the one that had not started stays in the folder.
	delivered := h.destFiles()
	left := h.srcFiles()
	if len(delivered) != 1 || len(left) != 1 {
		t.Fatalf("after removal: destination %v, inbox %v", names(delivered), names(left))
	}
	for name, content := range delivered {
		if _, stillThere := left[name]; stillThere {
			t.Errorf("%s was delivered but its source was not removed", name)
		}
		if name == "slow.bin" && string(content) != string(data) {
			t.Error("the delivered file is not intact")
		}
	}
	if records := h.activeRecords(); len(records) != 0 {
		t.Errorf("journal records of the removed inbox remain: %+v", records[0])
	}
}

// An interrupted commit is finished when its inbox is removed, so that no
// source file is stranded in the quarantine.
func TestRemoveInboxCompletesInterruptedCommit(t *testing.T) {
	h := prepare(t, map[string]string{"rescan_interval": `"1h"`})
	data := randomBytes(10_000)
	h.write("a.bin", data)
	failed := make(chan struct{})
	defer failpoint.Enable(failpoint.AfterQuarantine, func() error {
		select {
		case <-failed:
			return nil
		default:
			close(failed)
			// Block recovery by the scan that follows the failure until
			// the inbox is being removed.
			return fmt.Errorf("injected I/O error")
		}
	})()
	// Keep the recovery scan from running: fail it once more.
	var recoveries atomic.Int64
	defer failpoint.Enable(failpoint.BeforeUnlink, func() error {
		if recoveries.Add(1) == 1 {
			return fmt.Errorf("injected I/O error during recovery")
		}
		return nil
	})()
	h.start()
	<-failed
	h.waitFor("the file to sit in the quarantine", wait, func() bool {
		entries, _ := os.ReadDir(filepath.Join(h.src, ".uploady", "commit"))
		return len(entries) == 1 && recoveries.Load() >= 1
	})

	removal, err := h.eng.RemoveInbox(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(removal.Leftover) != 0 {
		t.Errorf("the quarantined file was left behind: %v", removal.Leftover)
	}
	h.expectDest(map[string][]byte{"a.bin": data})
	if entries, _ := os.ReadDir(filepath.Join(h.src, ".uploady", "commit")); len(entries) != 0 {
		t.Errorf("the quarantine is not empty: %v", entries)
	}
}

// A paused inbox finds and counts files but does not transfer them.
func TestPauseAndResume(t *testing.T) {
	h := prepare(t, nil)
	h.start()
	if err := h.eng.SetPaused("test", true); err != nil {
		t.Fatal(err)
	}
	data := randomBytes(5000)
	h.write("a.bin", data)
	h.waitFor("the file to be queued", wait, func() bool { return h.status().Queued == 1 })
	time.Sleep(500 * time.Millisecond)
	st := h.status()
	if !st.Paused || h.fault.Puts.Load() != 0 || len(h.destFiles()) != 0 {
		t.Fatalf("a paused inbox transferred a file: %+v", st)
	}
	if !h.eng.Status().Healthy {
		t.Errorf("a paused inbox is not a fault: %v", h.eng.Status().Reasons)
	}
	// The pause survives the inbox being restarted.
	if err := h.eng.SetPaused("nope", true); err == nil {
		t.Error("pausing an unknown inbox must fail")
	}
	if err := h.eng.SetPaused("", false); err != nil {
		t.Fatal(err)
	}
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"a.bin": data})
	if h.status().Paused {
		t.Error("still reported as paused")
	}
}

// An inbox created paused stays paused until it is resumed.
func TestInboxStartsPaused(t *testing.T) {
	h := start(t, nil)
	second := h.secondInbox("second")
	second.Paused = true
	writeFileAt(t, filepath.Join(second.Source, "x.txt"), []byte("x"))
	if err := h.eng.AddInbox(second); err != nil {
		t.Fatal(err)
	}
	h.waitFor("the paused inbox to see its file", wait, func() bool {
		is := h.inboxStatus("second")
		return is != nil && is.Queued == 1 && is.Paused
	})
	time.Sleep(400 * time.Millisecond)
	if len(h.destFiles()) != 0 {
		t.Fatal("a paused inbox delivered a file")
	}
	if err := h.eng.SetPaused("second", false); err != nil {
		t.Fatal(err)
	}
	h.waitFor("delivery after resuming", wait, func() bool { return h.inboxStatus("second").Delivered == 1 })
}

// Changing the settings of an inbox restarts it with the new ones and keeps
// its statistics.
func TestUpdateInbox(t *testing.T) {
	h := prepare(t, map[string]string{"on_conflict": `"hold"`})
	writeFileAt(t, filepath.Join(h.dst, "a.txt"), []byte("existing"))
	h.write("a.txt", []byte("incoming"))
	h.write("b.txt", []byte("no conflict"))
	h.start()
	h.waitFor("the conflict to be held", wait, func() bool { return h.status().Held == 1 && h.status().Delivered == 1 })

	updated := h.eng.Inboxes()[0]
	updated.OnConflict = config.ConflictRename
	if err := h.eng.UpdateInbox(context.Background(), updated); err != nil {
		t.Fatal(err)
	}
	h.waitDrained(wait)
	if got := h.destFiles(); len(got) != 3 || string(got["a.txt"]) != "existing" {
		t.Errorf("unexpected destination: %v", names(got))
	}
	h.waitFor("the statistics to carry over", wait, func() bool { return h.status().Delivered == 2 })

	moved := updated
	moved.Source = filepath.Join(filepath.Dir(h.src), "elsewhere")
	if err := h.eng.UpdateInbox(context.Background(), moved); err == nil {
		t.Error("changing the source directory must be refused")
	}
	unknown := updated
	unknown.Name = "nope"
	if err := h.eng.UpdateInbox(context.Background(), unknown); err == nil {
		t.Error("updating an unknown inbox must fail")
	}
}

// The limit of concurrent transfers can be changed while running.
func TestSetMaxTransfers(t *testing.T) {
	h := prepare(t, map[string]string{"transfers": "8", "service.max_transfers": "1"})
	h.fault.SetPutDelay(150 * time.Millisecond)
	for i := range 4 {
		h.write(fmt.Sprintf("a%d.bin", i), randomBytes(500))
	}
	h.start()
	h.waitDrained(wait)
	if got := h.fault.MaxInFlight.Load(); got != 1 {
		t.Fatalf("with max_transfers = 1, %d uploads ran at once", got)
	}
	h.eng.SetMaxTransfers(4)
	for i := range 12 {
		h.write(fmt.Sprintf("b%02d.bin", i), randomBytes(500))
	}
	h.waitDrained(wait)
	if got := h.fault.MaxInFlight.Load(); got != 4 {
		t.Errorf("after raising the limit to 4, the most uploads at once was %d", got)
	}
	if got := h.eng.Status().MaxTransfers; got != 4 {
		t.Errorf("status reports max_transfers = %d", got)
	}
}

// Changed() wakes up when the state changes, and stays quiet when it does
// not.
func TestChangeNotification(t *testing.T) {
	h := start(t, nil)
	h.waitFor("startup to settle", wait, func() bool { return h.status().Scans >= 2 && h.status().Online })
	time.Sleep(300 * time.Millisecond)
	select {
	case <-h.eng.Changed():
		t.Error("a change was signalled although nothing happened")
	case <-time.After(400 * time.Millisecond):
	}
	changed := h.eng.Changed()
	h.write("a.txt", []byte("a"))
	select {
	case <-changed:
	case <-time.After(wait):
		t.Fatal("no change was signalled for a delivery")
	}
}

// The spot check as verification mode: delivery, recognition of what an
// interrupted attempt already uploaded, and detection of a garbled upload.
func TestSampleModeEndToEnd(t *testing.T) {
	h := prepare(t, map[string]string{"verify": `"sample"`})
	small := randomBytes(40_000)
	large := randomBytes(9 << 20)
	h.write("small.bin", small)
	h.write("dir/large.bin", large)
	h.fault.CorruptPuts(1)
	h.start()
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"small.bin": small, "dir/large.bin": large})
	st := h.status()
	if st.IntegrityFailures != 1 {
		t.Errorf("integrity failures = %d, want 1 (the corrupted upload)", st.IntegrityFailures)
	}
	history, _ := h.j.History(0)
	for _, rec := range history {
		if rec.VerifyMethod != "sample" {
			t.Errorf("%s was verified by %q, want sample", rec.Rel, rec.VerifyMethod)
		}
	}

	// An upload that completed but was never verified (the process died)
	// is recognised by the next attempt: same size, same timestamp, same
	// samples. Nothing is uploaded twice.
	puts := h.fault.Puts.Load()
	again := randomBytes(5 << 20)
	h.write("again.bin", again)
	crashed := false
	disable := failpoint.Enable(failpoint.AfterUpload, func() error {
		if !crashed {
			crashed = true
			return fmt.Errorf("injected failure after the upload")
		}
		return nil
	})
	defer disable()
	h.waitDrained(wait)
	h.expectDest(map[string][]byte{"small.bin": small, "dir/large.bin": large, "again.bin": again})
	if got := h.fault.Puts.Load() - puts; got != 1 {
		t.Errorf("uploads of again.bin = %d, want 1", got)
	}
}
