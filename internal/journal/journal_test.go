// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package journal

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/November-Zulu/uploady/internal/fsid"
)

func open(t *testing.T, path string, limit int) *Journal {
	t.Helper()
	j, err := Open(path, limit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

func TestRecordLifecycleSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := Open(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	rec := &Record{
		Inbox: "docs", Rel: "a/b.txt", State: StateTransferring, Size: 42, SHA256: "abc",
		Fingerprint: fsid.Fingerprint{Dev: 1, Ino: 2, Size: 42, MtimeNS: 3, CtimeNS: 4},
		DestName:    "a/b.txt",
	}
	if err := j.Put(rec); err != nil {
		t.Fatal(err)
	}
	rec.State = StateCommitting
	rec.Quarantine = "deadbeef"
	if err := j.Put(rec); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	j = open(t, path, 10)
	got, err := j.Get("docs", "a/b.txt")
	if err != nil || got == nil {
		t.Fatalf("record lost over reopen: %v", err)
	}
	if got.State != StateCommitting || got.Quarantine != "deadbeef" || got.Fingerprint != rec.Fingerprint || got.FirstSeen.IsZero() {
		t.Errorf("record changed over reopen: %+v", got)
	}
	if missing, err := j.Get("docs", "nope"); err != nil || missing != nil {
		t.Errorf("Get of a missing record = %v, %v", missing, err)
	}

	if err := j.Complete(got); err != nil {
		t.Fatal(err)
	}
	if after, _ := j.Get("docs", "a/b.txt"); after != nil {
		t.Error("completed record is still active")
	}
	history, err := j.History(0)
	if err != nil || len(history) != 1 || history[0].State != StateDone || history[0].Quarantine != "" || history[0].CompletedAt.IsZero() {
		t.Errorf("unexpected history: %+v, %v", history, err)
	}
	totals, _ := j.Totals()
	if totals.Files != 1 || totals.Bytes != 42 {
		t.Errorf("totals = %+v", totals)
	}
}

func TestActiveIsScopedToInbox(t *testing.T) {
	j := open(t, filepath.Join(t.TempDir(), "journal.db"), 10)
	for _, rec := range []*Record{
		{Inbox: "a", Rel: "1"}, {Inbox: "a", Rel: "2"}, {Inbox: "ab", Rel: "1"}, {Inbox: "b", Rel: "1"},
	} {
		rec.State = StateTransferring
		if err := j.Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	for inbox, want := range map[string]int{"a": 2, "ab": 1, "b": 1, "c": 0, "": 4} {
		records, err := j.Active(inbox)
		if err != nil || len(records) != want {
			t.Errorf("Active(%q) returned %d records, want %d (%v)", inbox, len(records), want, err)
		}
		for _, rec := range records {
			if inbox != "" && rec.Inbox != inbox {
				t.Errorf("Active(%q) returned a record of inbox %q", inbox, rec.Inbox)
			}
		}
	}
	if err := j.Delete("a", "1"); err != nil {
		t.Fatal(err)
	}
	if records, _ := j.Active("a"); len(records) != 1 {
		t.Errorf("Delete did not remove the record")
	}
}

func TestHistoryIsBoundedAndOrdered(t *testing.T) {
	j := open(t, filepath.Join(t.TempDir(), "journal.db"), 5)
	for i := range 12 {
		if err := j.Complete(&Record{Inbox: "a", Rel: fmt.Sprint(i), Size: 1}); err != nil {
			t.Fatal(err)
		}
	}
	history, err := j.History(0)
	if err != nil || len(history) != 5 {
		t.Fatalf("history has %d records, want 5 (%v)", len(history), err)
	}
	for i, rec := range history {
		if want := fmt.Sprint(11 - i); rec.Rel != want {
			t.Errorf("history[%d] = %s, want %s (newest first)", i, rec.Rel, want)
		}
	}
	if limited, _ := j.History(2); len(limited) != 2 {
		t.Errorf("History(2) returned %d records", len(limited))
	}
	// The totals count everything, not only what is kept.
	if totals, _ := j.Totals(); totals.Files != 12 {
		t.Errorf("totals.Files = %d, want 12", totals.Files)
	}
}

func TestConcurrentWriters(t *testing.T) {
	j := open(t, filepath.Join(t.TempDir(), "journal.db"), 1000)
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := range 50 {
				rec := &Record{Inbox: "a", Rel: fmt.Sprintf("%d/%d", w, i), State: StateTransferring, Size: 1}
				if err := j.Put(rec); err != nil {
					t.Error(err)
					return
				}
				if err := j.Complete(rec); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if totals, _ := j.Totals(); totals.Files != 400 {
		t.Errorf("totals.Files = %d, want 400", totals.Files)
	}
	if active, _ := j.Active(""); len(active) != 0 {
		t.Errorf("%d active records left", len(active))
	}
}

func TestSingleOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	open(t, path, 10)
	if _, err := Open(path, 10); !errors.Is(err, ErrLocked) {
		t.Errorf("second Open = %v, want ErrLocked", err)
	}
}
