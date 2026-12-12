// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package failpoint provides named points in the transfer lifecycle at
// which tests inject failures or terminate the process, to prove that every
// stage can be recovered from. No failpoint is ever active unless a test
// enables it; the cost of an inactive failpoint is one atomic load.
package failpoint

import (
	"sync"
	"sync/atomic"
)

// The failpoints of the transfer lifecycle, in the order they are passed.
const (
	AfterHash             = "after-hash"
	AfterIntent           = "after-intent"
	MidUpload             = "mid-upload"
	AfterUpload           = "after-upload"
	AfterVerify           = "after-verify"
	AfterCommittingRecord = "after-committing-record"
	BeforeQuarantine      = "before-quarantine"
	AfterQuarantine       = "after-quarantine"
	BeforeUnlink          = "before-unlink"
	AfterUnlink           = "after-unlink"
	AfterComplete         = "after-complete"
)

// All lists every failpoint in lifecycle order.
var All = []string{
	AfterHash, AfterIntent, MidUpload, AfterUpload, AfterVerify,
	AfterCommittingRecord, BeforeQuarantine, AfterQuarantine,
	BeforeUnlink, AfterUnlink, AfterComplete,
}

var (
	mu     sync.Mutex
	hooks  map[string]func() error
	active atomic.Bool
)

// Hit triggers the named failpoint. It returns nil unless a test has
// enabled it.
func Hit(name string) error {
	if !active.Load() {
		return nil
	}
	mu.Lock()
	fn := hooks[name]
	mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn()
}

// Enable installs fn at the named failpoint and returns a function that
// removes it again.
func Enable(name string, fn func() error) (disable func()) {
	mu.Lock()
	defer mu.Unlock()
	if hooks == nil {
		hooks = map[string]func() error{}
	}
	hooks[name] = fn
	active.Store(true)
	return func() {
		mu.Lock()
		defer mu.Unlock()
		delete(hooks, name)
		active.Store(len(hooks) > 0)
	}
}
