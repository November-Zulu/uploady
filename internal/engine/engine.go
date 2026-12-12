// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package engine implements the upload inbox: it watches and scans the
// source directories, decides when a file is ready, and runs the transfer
// lifecycle that ends with the verified removal of the source.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/journal"
	"github.com/November-Zulu/uploady/internal/redact"
	"github.com/November-Zulu/uploady/internal/remote"
)

// Version is the version of the service, set at build time.
var Version = "dev"

// Engine runs all inboxes.
type Engine struct {
	cfg     *config.Config
	log     *slog.Logger
	journal *journal.Journal
	started time.Time

	// slots limits the number of transfers running at once across all
	// inboxes.
	slots *slotPool
	// hardCtx is done when transfers in flight have to stop.
	hardCtx    context.Context
	hardCancel context.CancelFunc
	// names serialises the work on destination names across all inboxes.
	names nameLocks
	// changes wakes whoever is following the state of the service.
	changes notifier

	// mu guards the set of inboxes, which can change while running.
	mu      sync.Mutex
	runners []*runner
	runCtx  context.Context // set once Run has started
	wg      sync.WaitGroup  // the supervisors
}

// runner supervises one inbox. The Inbox value itself only lives as long as
// its source directory is usable; the runner outlives it.
type runner struct {
	cfg    config.Inbox
	cancel context.CancelFunc
	done   chan struct{} // closed when the supervisor has returned

	mu        sync.Mutex
	inbox     *Inbox
	paused    bool
	sourceErr string
	// past accumulates the statistics of earlier incarnations.
	past counters
}

// slotPool is a counting semaphore whose size can be changed while it is in
// use.
type slotPool struct {
	mu      sync.Mutex
	max     int
	used    int
	changed chan struct{} // closed and replaced whenever a slot may be free
}

func newSlotPool(max int) *slotPool {
	return &slotPool{max: max, changed: make(chan struct{})}
}

func (p *slotPool) acquire(ctx context.Context) error {
	for {
		p.mu.Lock()
		if p.used < p.max {
			p.used++
			p.mu.Unlock()
			return nil
		}
		changed := p.changed
		p.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (p *slotPool) wake() {
	close(p.changed)
	p.changed = make(chan struct{})
}

func (p *slotPool) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.used--
	p.wake()
}

func (p *slotPool) resize(max int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.max = max
	p.wake()
}

// notifier lets any number of listeners wait for "something changed".
type notifier struct {
	mu sync.Mutex
	ch chan struct{}
}

// bump wakes everybody who is waiting.
func (n *notifier) bump() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ch != nil {
		close(n.ch)
		n.ch = nil
	}
}

// wait returns a channel that is closed at the next bump.
func (n *notifier) wait() <-chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ch == nil {
		n.ch = make(chan struct{})
	}
	return n.ch
}

// nameLocks is a set of locks keyed by destination name.
type nameLocks struct {
	mu   sync.Mutex
	held map[string]chan struct{}
}

// acquire locks key, waiting for its current holder if there is one.
func (l *nameLocks) acquire(ctx context.Context, key string) (release func(), err error) {
	for {
		l.mu.Lock()
		if l.held == nil {
			l.held = map[string]chan struct{}{}
		}
		holder, busy := l.held[key]
		if !busy {
			done := make(chan struct{})
			l.held[key] = done
			l.mu.Unlock()
			return func() {
				l.mu.Lock()
				delete(l.held, key)
				l.mu.Unlock()
				close(done)
			}, nil
		}
		l.mu.Unlock()
		select {
		case <-holder:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// destKey identifies an object at a destination for locking. Names are
// folded to lower case and normalised, so that names a case-insensitive or
// normalising remote would treat as one are treated as one here as well.
// Locking a little too broadly only costs concurrency.
func destKey(dest *remote.Dest, name string) string {
	f := dest.Fs()
	return strings.ToLower(norm.NFC.String(f.Name() + "\x00" + path.Join("/", f.Root(), name)))
}

// New creates an engine for the given configuration and journal.
func New(cfg *config.Config, j *journal.Journal, log *slog.Logger) *Engine {
	e := &Engine{
		cfg:     cfg,
		log:     log,
		journal: j,
		started: time.Now(),
		slots:   newSlotPool(cfg.Service.MaxTransfers),
	}
	e.hardCtx, e.hardCancel = context.WithCancel(context.Background())
	for _, in := range cfg.Inboxes {
		e.runners = append(e.runners, &runner{cfg: in, paused: in.Paused})
	}
	return e
}

// Run operates the service until ctx is done. It then stops taking new
// work and waits for the transfers in flight, for at most the configured
// grace period, before aborting them. An aborted transfer is harmless: it
// is recovered when the service starts again.
func (e *Engine) Run(ctx context.Context) error {
	defer e.hardCancel()
	e.mu.Lock()
	e.runCtx = ctx
	for _, r := range e.runners {
		e.startRunner(r)
	}
	e.mu.Unlock()
	<-ctx.Done()

	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	grace := e.cfg.Service.ShutdownGrace.D()
	select {
	case <-done:
	case <-e.hardCtx.Done():
		<-done
	case <-time.After(grace):
		e.log.Warn("grace period is over, aborting transfers in flight; they resume at the next start", "grace", grace)
		e.hardCancel()
		<-done
	}
	return nil
}

// startRunner starts the supervisor of r. mu must be held and Run must have
// started.
func (e *Engine) startRunner(r *runner) {
	ctx, cancel := context.WithCancel(e.runCtx)
	r.cancel = cancel
	r.done = make(chan struct{})
	done := r.done
	e.wg.Go(func() {
		defer close(done)
		e.supervise(ctx, r)
	})
}

// stopRunner stops the supervisor of r and waits until its inbox has
// finished the transfers that were in flight. mu must not be held.
func (e *Engine) stopRunner(ctx context.Context, r *runner) error {
	if r.cancel == nil {
		return nil // never started
	}
	r.cancel()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("inbox %s is still finishing transfers: %w", r.cfg.Name, ctx.Err())
	}
}

// ErrUnknownInbox is returned for an inbox name that is not configured.
var ErrUnknownInbox = errors.New("unknown inbox")

// Inboxes returns the configuration of the inboxes the engine runs.
func (e *Engine) Inboxes() []config.Inbox {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]config.Inbox, len(e.runners))
	for n, r := range e.runners {
		out[n] = r.cfg
		r.mu.Lock()
		out[n].Paused = r.paused
		r.mu.Unlock()
	}
	return out
}

// AddInbox starts running a new inbox.
func (e *Engine) AddInbox(cfg config.Inbox) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.runners {
		if r.cfg.Name == cfg.Name {
			return fmt.Errorf("inbox %q already exists", cfg.Name)
		}
	}
	r := &runner{cfg: cfg, paused: cfg.Paused}
	e.runners = append(e.runners, r)
	if e.runCtx != nil && e.runCtx.Err() == nil {
		e.startRunner(r)
	}
	e.changes.bump()
	return nil
}

// Removal describes what was left behind when an inbox was removed.
type Removal struct {
	// Leftover lists files inside the inbox's .uploady directory that could
	// not be dealt with. They are source files and need the operator.
	Leftover []string `json:"leftover,omitempty"`
}

// RemoveInbox stops an inbox and forgets it. Transfers that are in flight
// are allowed to finish first, interrupted commits are completed, and the
// bookkeeping of the inbox is removed from the journal. Files still in the
// source directory are left where they are.
func (e *Engine) RemoveInbox(ctx context.Context, name string) (*Removal, error) {
	e.mu.Lock()
	var r *runner
	for n, candidate := range e.runners {
		if candidate.cfg.Name == name {
			r = candidate
			e.runners = append(e.runners[:n:n], e.runners[n+1:]...)
			break
		}
	}
	e.mu.Unlock()
	if r == nil {
		return nil, fmt.Errorf("%w %q", ErrUnknownInbox, name)
	}
	defer e.changes.bump()
	if err := e.stopRunner(ctx, r); err != nil {
		// Put it back: it is still running.
		e.mu.Lock()
		e.runners = append(e.runners, r)
		e.mu.Unlock()
		return nil, err
	}
	removal := &Removal{}
	// Give anything that sits in the commit quarantine its due while the
	// journal still knows about it.
	if in, err := newInbox(e, r.cfg); err == nil {
		in.recoverQuarantine(ctx)
		removal.Leftover = in.internalFiles()
		// Remove uploady's own directories if they are empty.
		for _, dir := range []string{commitDir, rescuedDir, config.StateDirName} {
			_ = in.root.RemoveEmptyDir(dir)
		}
		_ = in.root.Close()
	}
	if err := e.journal.DeleteInbox(name); err != nil {
		e.log.Error("could not remove the journal records of a removed inbox", "inbox", name, "error", err)
	}
	e.log.Info("inbox removed", "inbox", name, "leftover", len(removal.Leftover))
	return removal, nil
}

// UpdateInbox replaces the configuration of an inbox, restarting it. The
// name and the source directory identify an inbox and cannot be changed.
func (e *Engine) UpdateInbox(ctx context.Context, cfg config.Inbox) error {
	e.mu.Lock()
	var r *runner
	for _, candidate := range e.runners {
		if candidate.cfg.Name == cfg.Name {
			r = candidate
		}
	}
	e.mu.Unlock()
	if r == nil {
		return fmt.Errorf("%w %q", ErrUnknownInbox, cfg.Name)
	}
	if r.cfg.Source != cfg.Source {
		return errors.New("the source directory of an inbox cannot be changed; remove the inbox and add a new one")
	}
	if err := e.stopRunner(ctx, r); err != nil {
		// Its context is cancelled; make sure it comes back.
		<-r.done
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	r.cfg = cfg
	r.mu.Lock()
	r.paused = cfg.Paused
	r.mu.Unlock()
	if e.runCtx != nil && e.runCtx.Err() == nil {
		e.startRunner(r)
	}
	e.changes.bump()
	return nil
}

// SetPaused pauses or resumes one inbox, or all of them if name is empty. A
// paused inbox starts no transfers; those in flight finish.
func (e *Engine) SetPaused(name string, paused bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	found := false
	for _, r := range e.runners {
		if name != "" && r.cfg.Name != name {
			continue
		}
		found = true
		r.mu.Lock()
		r.paused = paused
		in := r.inbox
		r.mu.Unlock()
		if in != nil {
			in.setPaused(paused)
		}
	}
	if name != "" && !found {
		return fmt.Errorf("%w %q", ErrUnknownInbox, name)
	}
	e.changes.bump()
	return nil
}

// SetMaxTransfers changes the number of transfers that may run at once.
func (e *Engine) SetMaxTransfers(n int) {
	e.mu.Lock()
	e.cfg.Service.MaxTransfers = n
	e.mu.Unlock()
	e.slots.resize(n)
	e.changes.bump()
}

// Changed returns a channel that is closed the next time something about
// the state of the service changes.
func (e *Engine) Changed() <-chan struct{} { return e.changes.wait() }

// Abort stops transfers in flight immediately.
func (e *Engine) Abort() { e.hardCancel() }

// supervise keeps the inbox of r running. If the source directory is or
// becomes unusable (it does not exist yet, a volume was unmounted or
// replaced) the inbox is reopened with backoff once it is back.
func (e *Engine) supervise(ctx context.Context, r *runner) {
	log := e.log.With("inbox", r.cfg.Name)
	delay := r.cfg.RetryMin.D()
	lastMsg := ""
	for ctx.Err() == nil {
		in, err := newInbox(e, r.cfg)
		if err == nil {
			r.mu.Lock()
			in.paused = r.paused
			r.inbox, r.sourceErr = in, ""
			r.mu.Unlock()
			e.changes.bump()
			if lastMsg != "" {
				log.Info("source directory is available again", "source", r.cfg.Source)
				lastMsg = ""
			}
			log.Info("inbox started", "source", r.cfg.Source, "destination", redact.Remote(r.cfg.Destination),
				"verify", r.cfg.Verify, "source_recheck", r.cfg.SourceRecheck, "on_conflict", r.cfg.OnConflict, "stable_for", r.cfg.StableFor.D())
			startedAt := time.Now()
			err = in.run(ctx)

			r.mu.Lock()
			in.mu.Lock()
			r.past.add(in.stats)
			in.mu.Unlock()
			r.inbox = nil
			r.mu.Unlock()
			if time.Since(startedAt) > time.Minute {
				delay = r.cfg.RetryMin.D()
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("inbox stopped unexpectedly")
		}
		msg := err.Error()
		r.mu.Lock()
		r.sourceErr = msg
		r.mu.Unlock()
		e.changes.bump()
		if msg != lastMsg {
			log.Error("source directory is not usable, will keep trying", "source", r.cfg.Source, "error", msg)
			lastMsg = msg
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, r.cfg.ProbeInterval.D())
	}
}

func (c *counters) add(o counters) {
	c.delivered += o.delivered
	c.deliveredBytes += o.deliveredBytes
	c.existing += o.existing
	c.conflicts += o.conflicts
	c.failures += o.failures
	c.integrityFailures += o.integrityFailures
	c.changedDuring += o.changedDuring
}

// snapshot returns the current set of runners.
func (e *Engine) snapshot() []*runner {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]*runner(nil), e.runners...)
}

func (e *Engine) runner(name string) *runner {
	for _, r := range e.snapshot() {
		if r.cfg.Name == name {
			return r
		}
	}
	return nil
}

// forInboxes calls fn for the running inbox called name, or for all running
// inboxes if name is empty.
func (e *Engine) forInboxes(name string, fn func(*Inbox)) error {
	if name != "" && e.runner(name) == nil {
		return fmt.Errorf("%w %q", ErrUnknownInbox, name)
	}
	for _, r := range e.snapshot() {
		if name != "" && r.cfg.Name != name {
			continue
		}
		r.mu.Lock()
		in := r.inbox
		r.mu.Unlock()
		if in != nil {
			fn(in)
		}
	}
	return nil
}

// Reconcile triggers a full scan of one inbox, or of all if name is empty.
func (e *Engine) Reconcile(name string) error {
	return e.forInboxes(name, func(in *Inbox) {
		go in.requestScan(nil)
	})
}

// RetryNow makes the files of one inbox, or of all if name is empty, that
// are waiting for a retry eligible immediately. It returns their number.
func (e *Engine) RetryNow(name string) (int, error) {
	n := 0
	err := e.forInboxes(name, func(in *Inbox) {
		n += in.retryNow()
	})
	return n, err
}

// Stranded returns, per inbox, the files that need an operator.
func (e *Engine) Stranded() map[string]Stranded {
	out := map[string]Stranded{}
	_ = e.forInboxes("", func(in *Inbox) {
		if st := in.stranded(); len(st.Orphans)+len(st.Rescued) > 0 {
			out[in.cfg.Name] = st
		}
	})
	return out
}

// RestoreStranded moves a stranded file of an inbox back into the inbox,
// where it is transferred like any other file. rel is its path relative to
// the inbox, as returned by Stranded.
func (e *Engine) RestoreStranded(name, rel string) (string, error) {
	var restored string
	err := fmt.Errorf("inbox %q is not running", name)
	if lookupErr := e.forInboxes(name, func(in *Inbox) {
		restored, err = in.restoreStranded(rel)
	}); lookupErr != nil {
		return "", lookupErr
	}
	return restored, err
}

// Status returns a snapshot of the service.
func (e *Engine) Status() Status {
	st := Status{
		Version:   Version,
		StartedAt: e.started,
		UptimeS:   int64(time.Since(e.started).Seconds()),
		Healthy:   true,
		Inboxes:   []InboxStatus{}, // an empty list, not null, for clients
	}
	e.mu.Lock()
	st.MaxTransfers = e.cfg.Service.MaxTransfers
	e.mu.Unlock()
	unhealthy := func(format string, args ...any) {
		st.Healthy = false
		st.Reasons = append(st.Reasons, fmt.Sprintf(format, args...))
	}
	for _, r := range e.snapshot() {
		is := InboxStatus{
			Name:        r.cfg.Name,
			Source:      r.cfg.Source,
			Destination: redact.Remote(r.cfg.Destination),
			Watcher:     WatchStarting,
		}
		r.mu.Lock()
		in := r.inbox
		is.SourceError = r.sourceErr
		is.Paused = r.paused
		past := r.past
		r.mu.Unlock()

		is.Delivered = past.delivered
		is.DeliveredBytes = past.deliveredBytes
		is.AlreadyPresent = past.existing
		is.Conflicts = past.conflicts
		is.Failures = past.failures
		is.IntegrityFailures = past.integrityFailures
		is.ChangedDuring = past.changedDuring
		if in != nil {
			in.snapshot(&is)
		}
		sort.Slice(is.Transfers, func(a, b int) bool { return is.Transfers[a].File < is.Transfers[b].File })
		sort.Slice(is.Errors, func(a, b int) bool { return is.Errors[a].File < is.Errors[b].File })

		switch {
		case is.SourceError != "":
			unhealthy("inbox %s: source unavailable: %s", is.Name, is.SourceError)
		case in == nil:
			unhealthy("inbox %s: starting", is.Name)
		case !is.Online && is.DestinationError != "":
			unhealthy("inbox %s: destination unreachable: %s", is.Name, is.DestinationError)
		case !is.Online:
			unhealthy("inbox %s: connecting to destination", is.Name)
		}
		if is.Orphans > 0 {
			unhealthy("inbox %s: %d unknown file(s) in the commit quarantine need manual attention", is.Name, is.Orphans)
		}
		if is.Rescued > 0 {
			unhealthy("inbox %s: %d source file(s) kept aside in .uploady/rescued need manual attention", is.Name, is.Rescued)
		}
		if is.ScanProblems > 0 {
			unhealthy("inbox %s: %d entr(y/ies) could not be read or have names that cannot be transferred", is.Name, is.ScanProblems)
		}
		if is.Held > 0 {
			unhealthy("inbox %s: %d file(s) held and in need of attention", is.Name, is.Held)
		}
		if is.Watcher == WatchError {
			unhealthy("inbox %s: filesystem watcher failed (%s); relying on periodic scans", is.Name, is.WatcherError)
		}

		t := &st.Totals
		t.Settling += is.Settling
		t.Queued += is.Queued
		t.Active += is.Active
		t.Retrying += is.Retrying
		t.Held += is.Held
		t.WaitingOnline += is.WaitingOnline
		t.SpeedBps += is.SpeedBps
		t.Delivered += is.Delivered
		t.DeliveredBytes += is.DeliveredBytes
		t.Failures += is.Failures
		t.IntegrityFailures += is.IntegrityFailures
		st.Inboxes = append(st.Inboxes, is)
	}
	t := &st.Totals
	t.QueueDepth = t.Settling + t.Queued + t.Active + t.Retrying + t.Held + t.WaitingOnline
	if totals, err := e.journal.Totals(); err == nil {
		t.LifetimeFiles, t.LifetimeBytes = totals.Files, totals.Bytes
	}
	return st
}

// History returns the most recent completed transfers.
func (e *Engine) History(limit int) ([]*journal.Record, error) {
	return e.journal.History(limit)
}

// ErrIncomplete is returned by WaitIdle when files remain undelivered.
var ErrIncomplete = errors.New("some files could not be delivered")

// WaitIdle blocks until every inbox has scanned its source and nothing is
// left to do: no file is waiting to become stable, queued or in flight. It
// returns ErrIncomplete if files remain that failed and are waiting for a
// retry. It is what "uploady run --once" is built on.
func (e *Engine) WaitIdle(ctx context.Context) error {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		st := e.Status()
		idle := true
		for _, is := range st.Inboxes {
			if is.SourceError != "" {
				return fmt.Errorf("inbox %s: %s", is.Name, is.SourceError)
			}
			if is.Scans == 0 || is.Settling+is.Queued+is.Active+is.WaitingOnline > 0 {
				idle = false
			}
		}
		if !idle {
			continue
		}
		if st.Totals.Retrying+st.Totals.Held > 0 {
			return ErrIncomplete
		}
		return nil
	}
}
