// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package testutil holds helpers for the test suites: a fault injecting
// rclone filesystem and small file utilities. It is not used by the service.
package testutil

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rclone/rclone/fs"
)

// ErrInjected is the error returned by injected faults.
var ErrInjected = errors.New("injected fault: connection reset by peer")

// FaultFs wraps a real rclone filesystem (in the tests: the local backend
// pointed at a temporary directory) and injects faults into it. Everything
// else, including rclone's own upload logic, runs for real.
type FaultFs struct {
	fs.Fs
	features *fs.Features

	mu sync.Mutex
	// offline makes every operation fail, as an unreachable remote does.
	offline bool
	// failPuts makes the next n uploads fail before any data is read.
	failPuts int
	// failPutsMid makes the next n uploads fail after half of the data
	// was written.
	failPutsMid int
	// corruptPuts silently corrupts the next n uploaded objects at rest,
	// after rclone has finished and checked the upload.
	corruptPuts int
	// putDelay delays every upload.
	putDelay time.Duration
	// onPut, if set, is called at the start of every upload.
	onPut func(remote string)

	// Puts counts the uploads that were started.
	Puts atomic.Int64
	// Stored counts the uploads that completed.
	Stored atomic.Int64
	// MaxInFlight is the highest number of uploads seen running at once.
	MaxInFlight atomic.Int64
	inFlight    atomic.Int64
}

// NewFaultFs wraps inner.
func NewFaultFs(inner fs.Fs) *FaultFs {
	// Copy the features, but do not present the filesystem as local: a
	// local destination is probed by looking at its directory, which
	// would bypass the injected faults.
	features := *inner.Features()
	features.IsLocal = false
	// Force uploads through Put, where the faults are injected.
	features.PutStream = nil
	features.OpenWriterAt = nil
	features.OpenChunkWriter = nil
	features.Copy = nil
	return &FaultFs{Fs: inner, features: &features}
}

// Features implements fs.Fs.
func (f *FaultFs) Features() *fs.Features { return f.features }

// SetOffline switches the simulated network outage on or off.
func (f *FaultFs) SetOffline(offline bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offline = offline
}

// FailPuts makes the next n uploads fail immediately.
func (f *FaultFs) FailPuts(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failPuts = n
}

// FailPutsMidway makes the next n uploads fail half way through.
func (f *FaultFs) FailPutsMidway(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failPutsMid = n
}

// CorruptPuts corrupts the next n uploaded objects after they were stored.
func (f *FaultFs) CorruptPuts(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.corruptPuts = n
}

// SetPutDelay delays every upload by d.
func (f *FaultFs) SetPutDelay(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putDelay = d
}

// OnPut installs a callback invoked at the start of every upload.
func (f *FaultFs) OnPut(fn func(remote string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onPut = fn
}

func (f *FaultFs) isOffline() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.offline
}

// NewObject implements fs.Fs.
func (f *FaultFs) NewObject(ctx context.Context, remote string) (fs.Object, error) {
	if f.isOffline() {
		return nil, ErrInjected
	}
	return f.Fs.NewObject(ctx, remote)
}

// List implements fs.Fs.
func (f *FaultFs) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	if f.isOffline() {
		return nil, ErrInjected
	}
	return f.Fs.List(ctx, dir)
}

// Put implements fs.Fs.
func (f *FaultFs) Put(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error) {
	f.Puts.Add(1)
	running := f.inFlight.Add(1)
	defer f.inFlight.Add(-1)
	for {
		highest := f.MaxInFlight.Load()
		if running <= highest || f.MaxInFlight.CompareAndSwap(highest, running) {
			break
		}
	}
	f.mu.Lock()
	onPut := f.onPut
	f.mu.Unlock()
	if onPut != nil {
		onPut(src.Remote())
	}

	f.mu.Lock()
	offline := f.offline
	failNow := f.failPuts > 0
	if failNow {
		f.failPuts--
	}
	failMid := !failNow && f.failPutsMid > 0
	if failMid {
		f.failPutsMid--
	}
	corrupt := !failNow && !failMid && f.corruptPuts > 0
	if corrupt {
		f.corruptPuts--
	}
	delay := f.putDelay
	f.mu.Unlock()

	if offline || failNow {
		return nil, ErrInjected
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if failMid {
		in = &failingReader{in: in, remaining: src.Size() / 2}
	}
	obj, err := f.Fs.Put(ctx, in, src, options...)
	if err != nil {
		return obj, err
	}
	if corrupt {
		if err := corruptFile(filepath.Join(f.Fs.Root(), filepath.FromSlash(obj.Remote()))); err != nil {
			return nil, err
		}
	}
	f.Stored.Add(1)
	return obj, nil
}

// failingReader fails once remaining bytes were read.
type failingReader struct {
	in        io.Reader
	remaining int64
}

func (r *failingReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, ErrInjected
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.in.Read(p)
	r.remaining -= int64(n)
	return n, err
}

// corruptFile flips one byte of the file while keeping its size and
// modification time, the way silent corruption at rest would.
func corruptFile(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.Size() == 0 {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	var b [1]byte
	off := fi.Size() / 2
	if _, err := f.ReadAt(b[:], off); err != nil {
		return err
	}
	b[0] ^= 0xff
	if _, err := f.WriteAt(b[:], off); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chtimes(path, fi.ModTime(), fi.ModTime())
}
