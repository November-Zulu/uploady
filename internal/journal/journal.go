// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package journal persists the state of every transfer so that an
// interrupted transfer can be recovered safely after a crash or restart.
//
// The journal is a write ahead record of intent, not a queue: the inbox
// directory itself is the queue. A record is written and synced to disk
// before each step that must be recoverable (starting an upload, having
// verified delivery, moving the source into the commit quarantine), so that
// after a crash the recovery code knows what may have happened and can
// re-establish the truth from the source file and the destination.
package journal

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/November-Zulu/uploady/internal/fsid"
)

// State is the persisted stage of a transfer.
type State string

const (
	// StateTransferring means the intent to deliver the file was recorded.
	// The upload may not have started, may be in progress or may have
	// completed without having been verified.
	StateTransferring State = "transferring"
	// StateVerified means delivery of exactly the recorded content was
	// verified at the destination. The source may be deleted once it is
	// re-established that it has not changed.
	StateVerified State = "verified"
	// StateCommitting means the source was (or is about to be) moved into
	// the commit quarantine named by Record.Quarantine.
	StateCommitting State = "committing"
	// StateFailed means the last attempt failed. LastError says why.
	StateFailed State = "failed"
	// StateDone means the source was removed after verified delivery.
	StateDone State = "done"
)

// Record describes one transfer.
type Record struct {
	Inbox string `json:"inbox"`
	// Rel is the path of the file relative to the inbox root, using
	// forward slashes.
	Rel   string `json:"rel"`
	State State  `json:"state"`

	// Fingerprint, Size and SHA256 describe the exact version of the source
	// file this record is about.
	Fingerprint fsid.Fingerprint `json:"fingerprint"`
	Size        int64            `json:"size"`
	SHA256      string           `json:"sha256,omitempty"`

	// DestName is the path of the object at the destination, relative to
	// the destination root.
	DestName string `json:"dest_name,omitempty"`
	// Conflict is set when DestName differs from the natural name because a
	// different file already existed there.
	Conflict bool `json:"conflict,omitempty"`
	// Existing is set when an identical object already existed at the
	// destination, so nothing was uploaded.
	Existing bool `json:"existing,omitempty"`
	// VerifyMethod records how delivery was verified, for example
	// "hash:md5" or "download".
	VerifyMethod string `json:"verify_method,omitempty"`
	// Quarantine is the name of the source inside the commit quarantine.
	Quarantine string `json:"quarantine,omitempty"`

	Attempts  int    `json:"attempts,omitempty"`
	LastError string `json:"last_error,omitempty"`
	// ErrorClass is a coarse classification of LastError.
	ErrorClass string `json:"error_class,omitempty"`

	FirstSeen   time.Time `json:"first_seen"`
	UpdatedAt   time.Time `json:"updated_at"`
	VerifiedAt  time.Time `json:"verified_at,omitzero"`
	CompletedAt time.Time `json:"completed_at,omitzero"`
}

// Totals are counters over the lifetime of the journal.
type Totals struct {
	Files int64 `json:"files"`
	Bytes int64 `json:"bytes"`
}

var (
	bucketActive  = []byte("active")
	bucketHistory = []byte("history")
	bucketMeta    = []byte("meta")
	keyTotals     = []byte("totals")
	keySchema     = []byte("schema")
)

const schemaVersion = 1

// ErrLocked is returned by Open when another process holds the journal.
var ErrLocked = errors.New("journal is locked by another uploady process")

// Journal is the persistent transfer state store.
type Journal struct {
	db           *bolt.DB
	historyLimit int
}

// Open opens or creates the journal at path. Only one process can hold a
// journal at a time, which also guarantees that a single service instance
// works on a set of inboxes.
func Open(path string, historyLimit int) (*Journal, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		if errors.Is(err, bolt.ErrTimeout) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("open journal %s: %w", path, err)
	}
	// Writes from concurrent transfers are grouped into one transaction,
	// and therefore one sync to disk, if they arrive within this delay.
	db.MaxBatchDelay = 3 * time.Millisecond
	j := &Journal{db: db, historyLimit: historyLimit}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bucketActive, bucketHistory, bucketMeta} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}
		meta := tx.Bucket(bucketMeta)
		if v := meta.Get(keySchema); v == nil {
			return meta.Put(keySchema, []byte{schemaVersion})
		} else if len(v) != 1 || v[0] != schemaVersion {
			return fmt.Errorf("unsupported journal schema version %v", v)
		}
		return nil
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return j, nil
}

// Close releases the journal.
func (j *Journal) Close() error {
	return j.db.Close()
}

func activeKey(inbox, rel string) []byte {
	key := make([]byte, 0, len(inbox)+1+len(rel))
	key = append(key, inbox...)
	key = append(key, 0)
	key = append(key, rel...)
	return key
}

// Get returns the active record of a file, or nil if there is none.
func (j *Journal) Get(inbox, rel string) (*Record, error) {
	var rec *Record
	err := j.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(bucketActive).Get(activeKey(inbox, rel))
		if v == nil {
			return nil
		}
		rec = new(Record)
		return json.Unmarshal(v, rec)
	})
	return rec, err
}

// Put durably stores the active record of a file. It returns only after the
// record has been synced to stable storage. Concurrent calls share a sync.
func (j *Journal) Put(rec *Record) error {
	rec.UpdatedAt = time.Now()
	if rec.FirstSeen.IsZero() {
		rec.FirstSeen = rec.UpdatedAt
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return j.db.Batch(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketActive).Put(activeKey(rec.Inbox, rec.Rel), data)
	})
}

// PutIfExists updates the active record of a file, but only if there still
// is one in the same state. It is used to annotate a record without
// resurrecting one that was completed or replaced in the meantime.
func (j *Journal) PutIfExists(rec *Record) error {
	rec.UpdatedAt = time.Now()
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return j.db.Batch(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketActive)
		key := activeKey(rec.Inbox, rec.Rel)
		v := bucket.Get(key)
		if v == nil {
			return nil
		}
		var cur Record
		if err := json.Unmarshal(v, &cur); err != nil {
			return err
		}
		if cur.State != rec.State || cur.Fingerprint != rec.Fingerprint {
			return nil
		}
		return bucket.Put(key, data)
	})
}

// Delete removes the active record of a file.
func (j *Journal) Delete(inbox, rel string) error {
	return j.db.Batch(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketActive).Delete(activeKey(inbox, rel))
	})
}

// DeleteInbox removes every active record of an inbox.
func (j *Journal) DeleteInbox(inbox string) error {
	return j.db.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketActive)
		prefix := activeKey(inbox, "")
		var keys [][]byte
		cur := bucket.Cursor()
		for k, _ := cur.Seek(prefix); k != nil && len(k) >= len(prefix) && string(k[:len(prefix)]) == string(prefix); k, _ = cur.Next() {
			keys = append(keys, append([]byte(nil), k...))
		}
		for _, k := range keys {
			if err := bucket.Delete(k); err != nil {
				return err
			}
		}
		return nil
	})
}

// Complete atomically moves a record from the active set into the history
// and updates the lifetime totals.
func (j *Journal) Complete(rec *Record) error {
	now := time.Now()
	rec.State = StateDone
	rec.UpdatedAt = now
	rec.CompletedAt = now
	rec.Quarantine = ""
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return j.db.Batch(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bucketActive).Delete(activeKey(rec.Inbox, rec.Rel)); err != nil {
			return err
		}
		history := tx.Bucket(bucketHistory)
		seq, err := history.NextSequence()
		if err != nil {
			return err
		}
		key := make([]byte, 8)
		binary.BigEndian.PutUint64(key, seq)
		if j.historyLimit > 0 {
			if err := history.Put(key, data); err != nil {
				return err
			}
			// Trim the oldest entries beyond the limit. Keys are
			// consecutive sequence numbers, so everything at or below
			// seq-limit is excess.
			cur := history.Cursor()
			for k, _ := cur.First(); k != nil; k, _ = cur.Next() {
				if binary.BigEndian.Uint64(k)+uint64(j.historyLimit) > seq {
					break
				}
				if err := cur.Delete(); err != nil {
					return err
				}
			}
		}
		meta := tx.Bucket(bucketMeta)
		var totals Totals
		if v := meta.Get(keyTotals); v != nil {
			if err := json.Unmarshal(v, &totals); err != nil {
				return err
			}
		}
		totals.Files++
		totals.Bytes += rec.Size
		encoded, err := json.Marshal(totals)
		if err != nil {
			return err
		}
		return meta.Put(keyTotals, encoded)
	})
}

// Active returns the active records, of one inbox or of all if inbox is
// empty.
func (j *Journal) Active(inbox string) ([]*Record, error) {
	var out []*Record
	err := j.db.View(func(tx *bolt.Tx) error {
		cur := tx.Bucket(bucketActive).Cursor()
		var prefix []byte
		if inbox != "" {
			prefix = activeKey(inbox, "")
		}
		for k, v := cur.Seek(prefix); k != nil; k, v = cur.Next() {
			if prefix != nil && (len(k) < len(prefix) || string(k[:len(prefix)]) != string(prefix)) {
				break
			}
			rec := new(Record)
			if err := json.Unmarshal(v, rec); err != nil {
				return err
			}
			out = append(out, rec)
		}
		return nil
	})
	return out, err
}

// History returns up to limit completed records, newest first.
func (j *Journal) History(limit int) ([]*Record, error) {
	var out []*Record
	err := j.db.View(func(tx *bolt.Tx) error {
		cur := tx.Bucket(bucketHistory).Cursor()
		for k, v := cur.Last(); k != nil && (limit <= 0 || len(out) < limit); k, v = cur.Prev() {
			rec := new(Record)
			if err := json.Unmarshal(v, rec); err != nil {
				return err
			}
			out = append(out, rec)
		}
		return nil
	})
	return out, err
}

// Totals returns the lifetime counters.
func (j *Journal) Totals() (Totals, error) {
	var totals Totals
	err := j.db.View(func(tx *bolt.Tx) error {
		if v := tx.Bucket(bucketMeta).Get(keyTotals); v != nil {
			return json.Unmarshal(v, &totals)
		}
		return nil
	})
	return totals, err
}
