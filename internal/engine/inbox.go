// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package engine

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rclone/rclone/fs/filter"

	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/fsid"
	"github.com/November-Zulu/uploady/internal/journal"
	"github.com/November-Zulu/uploady/internal/redact"
	"github.com/November-Zulu/uploady/internal/remote"
	"github.com/November-Zulu/uploady/internal/safefs"
	"github.com/November-Zulu/uploady/internal/stwatch"
)

// phase is where a file is in its life inside the inbox.
type phase int

const (
	// phaseSettling: the file was seen and is waiting to be unchanged for
	// stable_for.
	phaseSettling phase = iota
	// phaseQueued: the file is ready and waits for a transfer slot.
	phaseQueued
	// phaseActive: a worker is running the transfer lifecycle.
	phaseActive
	// phaseBackoff: an attempt failed; the file waits for its retry.
	phaseBackoff
)

// entry is the in-memory state of one file. It is disposable: everything
// needed to recover a transfer is in the journal, the inbox directory and
// the destination.
type entry struct {
	fp    fsid.Fingerprint
	since time.Time // when fp was first observed
	phase phase
	seen  uint64 // generation of the last full scan that saw the file

	// Set while active.
	stage   string
	started time.Time
	dirty   bool // a change was observed while active

	// Set after a failed attempt.
	attempts   int
	nextTry    time.Time
	lastErr    string
	class      string
	held       bool
	waitOnline bool // retry as soon as the destination is reachable again
}

// counters are the statistics of one inbox since the service started.
type counters struct {
	delivered         int64
	deliveredBytes    int64
	existing          int64
	conflicts         int64
	failures          int64
	integrityFailures int64
	changedDuring     int64
}

// Inbox is one running source to destination mapping.
type Inbox struct {
	e   *Engine
	cfg config.Inbox
	log *slog.Logger

	rootPath string // source directory with symlinks resolved
	root     *safefs.Root
	rootInfo os.FileInfo
	filter   *filter.Filter

	scanCh  chan []string // nil requests a full scan
	dueWake chan struct{}
	offline chan struct{}
	stopped chan struct{} // closed when the inbox stops taking new work
	workers sync.WaitGroup

	mu             sync.Mutex
	cond           *sync.Cond
	files          map[string]*entry
	ready          []string
	due            dueHeap
	stopping       bool
	paused         bool
	dest           *remote.Dest
	online         bool
	destErr        string
	offlineSince   time.Time
	watchState     string
	watchErr       string
	scanGen        uint64
	scans          int64
	lastScan       time.Time
	lastScanDur    time.Duration
	lastScanErr    string
	specials       int
	problems       int
	problemSamples []string
	committing     map[string]bool
	orphans        int
	orphanNames    []string
	warned         map[string]bool
	stats          counters
}

// Watch states, as shown by the status API.
const (
	WatchStarting    = "starting"
	WatchActive      = "watching"
	WatchPolling     = "polling"
	WatchError       = "error"
	WatchUnsupported = "unsupported"
)

func newInbox(e *Engine, cfg config.Inbox) (*Inbox, error) {
	rootPath, err := filepath.EvalSymlinks(cfg.Source)
	if err != nil {
		return nil, fmt.Errorf("source directory: %w", err)
	}
	root, err := safefs.OpenRoot(rootPath)
	if err != nil {
		return nil, fmt.Errorf("source directory: %w", err)
	}
	rootInfo, err := root.Stat()
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("source directory: %w", err)
	}
	flt, err := newFilter(cfg.Settings)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	i := &Inbox{
		e:          e,
		cfg:        cfg,
		log:        e.log.With("inbox", cfg.Name),
		rootPath:   rootPath,
		root:       root,
		rootInfo:   rootInfo,
		filter:     flt,
		scanCh:     make(chan []string, 64),
		dueWake:    make(chan struct{}, 1),
		offline:    make(chan struct{}, 1),
		stopped:    make(chan struct{}),
		files:      map[string]*entry{},
		committing: map[string]bool{},
		warned:     map[string]bool{},
		watchState: WatchStarting,
	}
	i.cond = sync.NewCond(&i.mu)
	if !cfg.Watch {
		i.watchState = WatchPolling
	}
	return i, nil
}

// newFilter builds the rclone filter implementing the exclusions.
func newFilter(s config.Settings) (*filter.Filter, error) {
	flt, err := filter.NewFilter(nil)
	if err != nil {
		return nil, err
	}
	patterns := append([]string(nil), s.Exclude...)
	if s.DefaultExcludes {
		patterns = append(patterns, config.DefaultExcludePatterns...)
	}
	for _, pattern := range patterns {
		if err := flt.Add(false, pattern); err != nil {
			return nil, fmt.Errorf("exclude pattern %q: %w", pattern, err)
		}
	}
	return flt, nil
}

// isInternal reports whether rel belongs to uploady itself: its directory
// inside the inbox, or a source quarantined in its own directory.
func isInternal(rel string) bool {
	if rel == config.StateDirName || strings.HasPrefix(rel, config.StateDirName+"/") {
		return true
	}
	base := rel[strings.LastIndexByte(rel, '/')+1:]
	return strings.HasPrefix(base, localQuarantinePrefix)
}

func (i *Inbox) excludedFile(rel string) bool {
	return isInternal(rel) || !i.filter.IncludeRemote(rel)
}

func (i *Inbox) excludedDir(rel string) bool {
	if isInternal(rel) {
		return true
	}
	include, err := i.filter.IncludeDirectory(context.Background(), nil)(rel)
	return err != nil || !include
}

func (i *Inbox) statsGroup() string { return "github.com/November-Zulu/uploady/" + i.cfg.Name }

// run operates the inbox until ctx is done or the source directory becomes
// unusable. Transfers that are in flight when ctx is done are given until
// the engine's hard deadline to finish.
func (i *Inbox) run(ctx context.Context) error {
	defer i.root.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Finish interrupted commits before looking at anything else.
	i.recoverQuarantine(ctx)

	var helpers sync.WaitGroup
	helpers.Go(func() { i.prober(ctx) })
	if i.cfg.Watch {
		helpers.Go(func() { i.watchLoop(ctx) })
	}
	for range i.cfg.Transfers {
		i.workers.Go(func() { i.worker(ctx) })
	}

	err := i.loop(ctx)

	// Stop taking new work, then wait for transfers in flight.
	cancel()
	i.mu.Lock()
	i.stopping = true
	i.cond.Broadcast()
	i.mu.Unlock()
	close(i.stopped)
	i.workers.Wait()
	helpers.Wait()
	return err
}

// loop is the coordinator of the inbox: it runs scans and fires the timers
// of files waiting to become stable or to be retried. Everything that
// creates or drops entries happens on this goroutine.
func (i *Inbox) loop(ctx context.Context) error {
	if err := i.scanFull(ctx); err != nil {
		return err
	}
	rescan := time.NewTimer(i.rescanDelay())
	defer rescan.Stop()
	if i.cfg.RescanInterval == 0 {
		rescan.Stop()
	}
	dueTimer := time.NewTimer(time.Hour)
	defer dueTimer.Stop()

	for {
		// Arm the timer for the next file that is due.
		i.mu.Lock()
		wait := time.Hour
		if len(i.due) > 0 {
			wait = max(time.Until(i.due[0].at), 0)
		}
		i.mu.Unlock()
		dueTimer.Reset(wait)

		select {
		case <-ctx.Done():
			return nil
		case paths := <-i.scanCh:
			full := paths == nil
			// Merge everything that is already waiting.
		drain:
			for {
				select {
				case more := <-i.scanCh:
					if more == nil {
						full = true
					}
					paths = append(paths, more...)
				default:
					break drain
				}
			}
			// The watcher reports "." when events were lost.
			for _, p := range paths {
				if p == "." {
					full = true
				}
			}
			if full {
				if err := i.scanFull(ctx); err != nil {
					return err
				}
				continue
			}
			for _, p := range paths {
				i.scanPath(ctx, p)
			}
		case <-rescan.C:
			if err := i.scanFull(ctx); err != nil {
				return err
			}
			rescan.Reset(i.rescanDelay())
		case <-dueTimer.C:
			i.fireDue(ctx)
		case <-i.dueWake:
		}
	}
}

// rescanDelay returns a random time between 3/4 and 5/4 of the configured
// interval, like Syncthing's folder rescan scheduling, so that inboxes do
// not all scan at the same moment.
func (i *Inbox) rescanDelay() time.Duration {
	interval := i.cfg.RescanInterval.D()
	if interval <= 0 {
		return time.Hour
	}
	return time.Duration((interval.Nanoseconds()*3 + rand.Int64N(2*interval.Nanoseconds())) / 4) //nolint:gosec
}

// requestScan asks the coordinator to scan the given paths, or the whole
// inbox if paths is nil.
func (i *Inbox) requestScan(paths []string) {
	select {
	case i.scanCh <- paths:
	case <-i.stopped:
	}
}

// errSourceReplaced is returned when the source directory is not the
// directory that was opened any more.
var errSourceReplaced = errors.New("source directory was replaced or is no longer available")

// scanFull reconciles the in-memory state with the inbox directory. It
// recovers from missed events and is also what runs at startup.
func (i *Inbox) scanFull(ctx context.Context) error {
	start := time.Now()

	// The root was opened as a directory handle. If the path now names a
	// different directory (a volume was remounted, the directory deleted
	// and recreated) the inbox has to be reopened.
	current, err := os.Stat(i.rootPath)
	if err != nil || !os.SameFile(current, i.rootInfo) {
		if err == nil {
			err = errSourceReplaced
		}
		return fmt.Errorf("%w: %v", errSourceReplaced, err)
	}

	i.recoverQuarantine(ctx)

	i.mu.Lock()
	i.scanGen++
	gen := i.scanGen
	i.mu.Unlock()

	var files, specials, problems int
	var samples []string
	var walkErr error
	err = i.root.Walk(".", func(rel string, info os.FileInfo, err error) error {
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		if err != nil {
			if rel == "." {
				walkErr = err
				return fs.SkipAll
			}
			// An unreadable directory or a name that cannot be
			// transferred. The files concerned stay where they are; make
			// sure somebody gets to know.
			problems++
			shown := strings.ToValidUTF8(rel, "\uFFFD")
			if len(samples) < 20 {
				samples = append(samples, fmt.Sprintf("%s: %v", shown, err))
			}
			i.warnOnce("scan/"+rel, func(log *slog.Logger) {
				log.Warn("cannot transfer entry, it stays in the inbox", "path", shown, "error", err)
			})
			return nil
		}
		switch {
		case info.IsDir():
			if i.excludedDir(rel) {
				return fs.SkipDir
			}
		case !info.Mode().IsRegular():
			// Symbolic links, sockets, pipes and devices are never
			// transferred and never followed.
			specials++
		case !i.excludedFile(rel):
			files++
			i.observe(rel, info, start, gen)
		}
		return nil
	})
	if err == nil {
		err = walkErr
	}
	if ctx.Err() != nil {
		return nil
	}

	defer i.e.changes.bump()
	i.mu.Lock()
	defer i.mu.Unlock()
	i.scans++
	i.lastScan = start
	i.lastScanDur = time.Since(start)
	i.specials = specials
	i.problems = problems
	i.problemSamples = samples
	if err != nil {
		i.lastScanErr = err.Error()
		i.log.Error("scan failed", "error", err)
		return fmt.Errorf("%w: %v", errSourceReplaced, err)
	}
	i.lastScanErr = ""
	// Drop the files that are gone.
	for rel, en := range i.files {
		if en.seen != gen && en.phase != phaseActive {
			delete(i.files, rel)
		}
	}
	i.log.Debug("scan complete", "files", files, "skipped_special", specials, "duration", i.lastScanDur)
	return nil
}

// scanPath looks at one path reported by the watcher.
func (i *Inbox) scanPath(ctx context.Context, p string) {
	rel := filepath.ToSlash(p)
	if safefs.ValidRel(rel) != nil {
		return
	}
	info, err := i.root.Lstat(rel)
	if err != nil || !info.IsDir() {
		i.observePath(rel)
		return
	}
	if i.excludedDir(rel) || i.root.CheckParents(rel) != nil {
		return
	}
	now := time.Now()
	_ = i.root.Walk(rel, func(rel string, info os.FileInfo, err error) error {
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		if err != nil {
			return nil
		}
		switch {
		case info.IsDir():
			if i.excludedDir(rel) {
				return fs.SkipDir
			}
		case info.Mode().IsRegular() && !i.excludedFile(rel):
			i.observe(rel, info, now, 0)
		}
		return nil
	})
}

// observePath examines a single path and updates its entry.
func (i *Inbox) observePath(rel string) {
	if safefs.ValidRel(rel) != nil {
		return
	}
	info, err := i.root.Lstat(rel)
	if err != nil || !info.Mode().IsRegular() || i.excludedFile(rel) || i.excludedParents(rel) || i.root.CheckParents(rel) != nil {
		i.forget(rel)
		return
	}
	i.observe(rel, info, time.Now(), 0)
}

// excludedParents reports whether one of the directories above rel is
// excluded.
func (i *Inbox) excludedParents(rel string) bool {
	for idx := strings.IndexByte(rel, '/'); idx >= 0; {
		if i.excludedDir(rel[:idx]) {
			return true
		}
		next := strings.IndexByte(rel[idx+1:], '/')
		if next < 0 {
			break
		}
		idx += 1 + next
	}
	return false
}

// forget drops the entry of a file that no longer is a candidate.
func (i *Inbox) forget(rel string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if en := i.files[rel]; en != nil {
		if en.phase == phaseActive {
			en.dirty = true
			return
		}
		delete(i.files, rel)
	}
}

// observe records a sighting of the regular file rel with the given stat
// result. This is where readiness is decided: a file becomes ready once it
// has been seen with one and the same fingerprint for stable_for.
func (i *Inbox) observe(rel string, info os.FileInfo, now time.Time, gen uint64) {
	fp := fsid.FromFileInfo(info)
	stable := i.cfg.StableFor.D()

	i.mu.Lock()
	defer i.mu.Unlock()
	en := i.files[rel]
	if en == nil {
		en = &entry{fp: fp, since: now, phase: phaseSettling}
		i.files[rel] = en
		i.pushDue(rel, now.Add(stable))
	}
	if gen != 0 {
		en.seen = gen
	}
	if en.phase == phaseActive {
		if !fp.Equal(en.fp) {
			en.dirty = true
		}
		return
	}
	if !fp.Equal(en.fp) {
		// A new version: start over, whatever happened to the old one.
		*en = entry{fp: fp, since: now, phase: phaseSettling, seen: en.seen}
		i.pushDue(rel, now.Add(stable))
		return
	}
	switch en.phase {
	case phaseSettling:
		if now.Sub(en.since) >= stable {
			i.enqueue(rel, en)
		} else {
			i.pushDue(rel, en.since.Add(stable))
		}
	case phaseBackoff:
		if !en.waitOnline && !now.Before(en.nextTry) {
			i.enqueue(rel, en)
		}
	}
}

// enqueue makes a file available to the workers. mu must be held.
func (i *Inbox) enqueue(rel string, en *entry) {
	en.phase = phaseQueued
	en.waitOnline = false
	i.ready = append(i.ready, rel)
	i.cond.Signal()
}

// dueItem is a wake-up for a file: to check whether it has become stable,
// or to retry it.
type dueItem struct {
	at  time.Time
	rel string
}

type dueHeap []dueItem

func (h dueHeap) Len() int           { return len(h) }
func (h dueHeap) Less(a, b int) bool { return h[a].at.Before(h[b].at) }
func (h dueHeap) Swap(a, b int)      { h[a], h[b] = h[b], h[a] }
func (h *dueHeap) Push(x any)        { *h = append(*h, x.(dueItem)) }
func (h *dueHeap) Pop() any {
	old := *h
	item := old[len(old)-1]
	*h = old[:len(old)-1]
	return item
}

// pushDue schedules a wake-up. mu must be held. Superfluous wake-ups are
// harmless: firing only re-examines the file.
func (i *Inbox) pushDue(rel string, at time.Time) {
	first := len(i.due) == 0 || at.Before(i.due[0].at)
	heap.Push(&i.due, dueItem{at: at, rel: rel})
	if first {
		select {
		case i.dueWake <- struct{}{}:
		default:
		}
	}
}

// reobserve schedules an immediate re-examination of rel by the
// coordinator.
func (i *Inbox) reobserve(rel string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.pushDue(rel, time.Now())
}

// fireDue re-examines every file whose wake-up time has come.
func (i *Inbox) fireDue(ctx context.Context) {
	now := time.Now()
	var rels []string
	i.mu.Lock()
	for len(i.due) > 0 && !i.due[0].at.After(now) {
		rels = append(rels, heap.Pop(&i.due).(dueItem).rel)
	}
	i.mu.Unlock()
	for _, rel := range rels {
		if ctx.Err() != nil {
			return
		}
		i.observePath(rel)
	}
}

// worker transfers ready files, one at a time.
func (i *Inbox) worker(ctx context.Context) {
	for {
		rel, fp, dest, ok := i.take()
		if !ok {
			return
		}
		// Wait for one of the global transfer slots.
		if err := i.e.slots.acquire(ctx); err != nil {
			i.finish(rel, dest, result{outcome: outCanceled})
			return
		}
		// The transfer runs under the hard context: when the service is
		// asked to stop, a transfer in flight may finish within the grace
		// period instead of being torn down.
		res := i.transfer(i.e.hardCtx, dest, rel, fp, func(stage string) { i.setStage(rel, stage) })
		i.e.slots.release()
		i.finish(rel, dest, res)
	}
}

// take blocks until a file is ready and the destination is reachable.
func (i *Inbox) take() (rel string, fp fsid.Fingerprint, dest *remote.Dest, ok bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	for {
		if i.stopping {
			return "", fp, nil, false
		}
		if i.online && !i.paused && len(i.ready) > 0 {
			rel = i.ready[0]
			i.ready[0] = ""
			i.ready = i.ready[1:]
			if len(i.ready) == 0 {
				i.ready = nil // release the backing array
			}
			en := i.files[rel]
			if en == nil || en.phase != phaseQueued {
				continue // changed or vanished while queued
			}
			en.phase = phaseActive
			en.stage = StageWaiting
			en.started = time.Now()
			en.dirty = false
			return rel, en.fp, i.dest, true
		}
		i.cond.Wait()
	}
}

func (i *Inbox) setStage(rel, stage string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if en := i.files[rel]; en != nil {
		en.stage = stage
	}
	i.e.changes.bump()
}

// setPaused pauses or resumes the start of transfers.
func (i *Inbox) setPaused(paused bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.paused = paused
	i.cond.Broadcast()
}

// internalFiles lists what is in the commit quarantine and the rescue
// directory of the inbox, as absolute paths.
func (i *Inbox) internalFiles() []string {
	var out []string
	for _, dir := range []string{commitDir, rescuedDir} {
		entries, err := i.root.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			out = append(out, filepath.Join(i.rootPath, filepath.FromSlash(dir), entry.Name()))
		}
	}
	return out
}

// finish records the result of a transfer attempt and decides what happens
// to the file next.
func (i *Inbox) finish(rel string, dest *remote.Dest, res result) {
	// A failure while talking to the destination may mean that it is
	// unreachable. If so, the file is not at fault: all work for this
	// destination pauses until it is back.
	offline := false
	if res.outcome == outRetry && res.remote {
		if err := dest.Probe(i.e.hardCtx); err != nil && i.e.hardCtx.Err() == nil {
			i.setOffline(err)
			offline = true
		}
	}

	// Journal writes sync to disk; do them after the lock is released.
	var afterUnlock func()
	defer func() {
		if afterUnlock != nil {
			afterUnlock()
		}
		i.e.changes.bump()
	}()

	now := time.Now()
	i.mu.Lock()
	defer i.mu.Unlock()
	en := i.files[rel]
	if en == nil {
		return
	}
	dirty := en.dirty
	en.dirty = false
	en.stage = ""

	switch res.outcome {
	case outDone:
		delete(i.files, rel)
		i.countDelivered(res.rec)
		i.log.Info("delivered",
			"file", rel, "dest_name", res.rec.DestName, "size", res.rec.Size,
			"verified_by", res.rec.VerifyMethod, "already_present", res.rec.Existing,
			"conflict", res.rec.Conflict, "duration", now.Sub(en.started).Round(time.Millisecond))
		if dirty {
			i.pushDue(rel, now) // something new may have appeared at the path
		}
	case outGone:
		delete(i.files, rel)
		i.log.Debug("source disappeared before delivery", "file", rel)
		if dirty {
			i.pushDue(rel, now)
		}
	case outChanged:
		i.stats.changedDuring++
		// Forget the fingerprint so that the next sighting starts a new
		// stability period.
		*en = entry{phase: phaseSettling, seen: en.seen}
		i.pushDue(rel, now)
	case outCanceled:
		*en = entry{fp: en.fp, since: en.since, phase: phaseSettling, seen: en.seen}
	case outRetry, outHeld:
		if dirty {
			// The file changed while the attempt ran; its failure says
			// nothing about the new version.
			*en = entry{phase: phaseSettling, seen: en.seen}
			i.pushDue(rel, now)
			return
		}
		msg := "unknown error"
		if res.err != nil {
			msg = redact.String(res.err.Error())
		}
		en.phase = phaseBackoff
		en.lastErr = msg
		en.class = res.class
		en.held = res.outcome == outHeld
		if offline {
			// Not counted as an attempt. The file is released as soon as
			// the destination is reachable again - which, as the lock was
			// not held while probing, may already be the case.
			if i.online {
				en.lastErr, en.class = "", ""
				i.enqueue(rel, en)
				return
			}
			en.class = ClassOffline
			en.waitOnline = true
			i.log.Info("queued until the destination is reachable again", "file", rel)
			return
		}
		en.attempts++
		i.stats.failures++
		if res.class == ClassIntegrity {
			i.stats.integrityFailures++
		}
		delay := backoff(en.attempts, i.cfg.RetryMin.D(), i.cfg.RetryMax.D())
		if en.held {
			delay = i.cfg.RetryMax.D()
		}
		en.nextTry = now.Add(delay)
		i.pushDue(rel, en.nextTry)
		level := slog.LevelWarn
		if en.held || res.class == ClassIntegrity {
			level = slog.LevelError
		}
		i.log.Log(context.Background(), level, "transfer failed, will retry",
			"file", rel, "class", res.class, "attempt", en.attempts, "retry_in", delay.Round(10*time.Millisecond), "held", en.held, "error", msg)
		attempts := en.attempts
		afterUnlock = func() { i.recordFailure(res.rec, msg, res.class, attempts) }
	}
}

// recordFailure persists the failure so that it survives a restart and is
// visible in the journal.
func (i *Inbox) recordFailure(rec *journal.Record, msg, class string, attempts int) {
	if rec == nil {
		return
	}
	rec.LastError = msg
	rec.ErrorClass = class
	rec.Attempts = attempts
	var err error
	switch rec.State {
	case journal.StateVerified, journal.StateCommitting:
		// Keep the state: it tells recovery that delivery was verified.
		// Recovery may have completed this very record by now, so it is
		// only annotated if it is still there.
		err = i.e.journal.PutIfExists(rec)
	default:
		rec.State = journal.StateFailed
		err = i.e.journal.Put(rec)
	}
	if err != nil {
		i.log.Error("could not record failure in journal", "file", rec.Rel, "error", err)
	}
}

// countDelivered updates the statistics. mu must be held.
func (i *Inbox) countDelivered(rec *journal.Record) {
	i.stats.delivered++
	i.stats.deliveredBytes += rec.Size
	if rec.Existing {
		i.stats.existing++
	}
	if rec.Conflict {
		i.stats.conflicts++
	}
}

// noteDelivered counts a delivery that was completed by recovery.
func (i *Inbox) noteDelivered(rec *journal.Record) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.countDelivered(rec)
}

// tracked reports whether rel currently has an entry.
func (i *Inbox) tracked(rel string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.files[rel] != nil
}

func (i *Inbox) lockCommit(q string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.committing[q] {
		return false
	}
	i.committing[q] = true
	return true
}

func (i *Inbox) unlockCommit(q string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	delete(i.committing, q)
}

func (i *Inbox) commitLocked(q string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.committing[q]
}

func (i *Inbox) setOrphans(names []string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.orphans = len(names)
	i.orphanNames = names
}

// Stranded lists the files of an inbox that need an operator: unknown
// entries in the commit quarantine and files kept in the rescue directory.
type Stranded struct {
	// Orphans and Rescued hold paths relative to the inbox.
	Orphans []string
	Rescued []string
}

func (i *Inbox) stranded() Stranded {
	var out Stranded
	i.mu.Lock()
	for _, name := range i.orphanNames {
		out.Orphans = append(out.Orphans, commitDir+"/"+name)
	}
	i.mu.Unlock()
	if entries, err := i.root.ReadDir(rescuedDir); err == nil {
		for _, entry := range entries {
			out.Rescued = append(out.Rescued, rescuedDir+"/"+entry.Name())
		}
	}
	return out
}

// restoreStranded moves a stranded file back into the top of the inbox,
// under a name that is free, so that it is transferred like any other file.
// It returns the name it was given.
func (i *Inbox) restoreStranded(rel string) (string, error) {
	st := i.stranded()
	known := false
	for _, candidate := range append(st.Orphans, st.Rescued...) {
		known = known || candidate == rel
	}
	if !known {
		return "", fmt.Errorf("%q is not a stranded file of this inbox", rel)
	}
	base := rel[strings.LastIndexByte(rel, '/')+1:]
	name := "recovered-" + base
	if strings.HasPrefix(rel, rescuedDir+"/") {
		// Rescued files are called <id>-<time>-<original name>.
		if parts := strings.SplitN(base, "-", 3); len(parts) == 3 && parts[2] != "" {
			name = parts[2]
		}
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	target := name
	for n := 1; n < 1000; n++ {
		err := i.root.RenameNoReplace(rel, target)
		if errors.Is(err, errors.ErrUnsupported) {
			if _, statErr := i.root.Lstat(target); errors.Is(statErr, fs.ErrNotExist) {
				err = i.root.Rename(rel, target)
			} else {
				err = fs.ErrExist
			}
		}
		if err == nil {
			i.log.Info("stranded file was moved back into the inbox", "from", rel, "as", target)
			go i.requestScan(nil)
			return target, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		target = fmt.Sprintf("%s (recovered %d)%s", stem, n, ext)
	}
	return "", errors.New("no free name found for the recovered file")
}

// warnOnce logs something that would otherwise repeat with every scan.
func (i *Inbox) warnOnce(key string, logFn func(*slog.Logger)) {
	i.mu.Lock()
	seen := i.warned[key]
	i.warned[key] = true
	i.mu.Unlock()
	if !seen {
		logFn(i.log)
	}
}

// setOffline marks the destination unreachable and wakes the prober.
func (i *Inbox) setOffline(err error) {
	msg := redact.String(err.Error())
	i.mu.Lock()
	wasOnline := i.online
	i.online = false
	i.destErr = msg
	if wasOnline {
		i.offlineSince = time.Now()
	}
	i.mu.Unlock()
	if wasOnline {
		i.log.Warn("destination is unreachable, transfers are paused", "destination", i.destDisplay(), "error", msg)
	}
	i.e.changes.bump()
	select {
	case i.offline <- struct{}{}:
	default:
	}
}

func (i *Inbox) destDisplay() string {
	return redact.Remote(i.cfg.Destination)
}

// prober brings the destination online, at startup and whenever it was
// found unreachable. It probes with exponential backoff and, once the
// destination answers, releases everything that was waiting for it.
func (i *Inbox) prober(ctx context.Context) {
	for {
		delay := i.cfg.RetryMin.D()
		lastMsg := ""
		for {
			err := i.connect(ctx)
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				break
			}
			msg := redact.String(err.Error())
			i.mu.Lock()
			i.destErr = msg
			if i.offlineSince.IsZero() {
				i.offlineSince = time.Now()
			}
			i.mu.Unlock()
			if msg != lastMsg {
				// Tell whoever follows the status: without this a
				// destination that never connected stays "connecting"
				// for them until something else changes.
				i.e.changes.bump()
				level := slog.LevelWarn
				var cfgErr *remote.ConfigError
				if errors.As(err, &cfgErr) {
					level = slog.LevelError
				}
				i.log.Log(ctx, level, "destination is not available, will keep trying", "destination", i.destDisplay(), "error", msg)
				lastMsg = msg
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			delay = min(delay*2, i.cfg.ProbeInterval.D())
		}
		i.setOnline()

		select {
		case <-ctx.Done():
			return
		case <-i.offline:
		}
	}
}

// connect opens the destination if necessary and probes it.
func (i *Inbox) connect(ctx context.Context) error {
	i.mu.Lock()
	dest := i.dest
	i.mu.Unlock()
	if dest == nil {
		var err error
		dest, err = remote.Open(ctx, i.cfg.Destination)
		if err != nil {
			return err
		}
		i.mu.Lock()
		i.dest = dest
		i.mu.Unlock()
	}
	return dest.Probe(ctx)
}

// setOnline marks the destination reachable and releases the files that
// were waiting for it.
func (i *Inbox) setOnline() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.online {
		return
	}
	i.online = true
	i.destErr = ""
	released := 0
	for rel, en := range i.files {
		if en.phase == phaseBackoff && en.waitOnline {
			en.lastErr, en.class = "", ""
			i.enqueue(rel, en)
			released++
		}
	}
	if !i.offlineSince.IsZero() {
		i.log.Info("destination is reachable", "destination", i.destDisplay(), "offline_for", time.Since(i.offlineSince).Round(time.Second), "released", released)
	} else {
		i.log.Info("destination is reachable", "destination", i.destDisplay())
	}
	i.offlineSince = time.Time{}
	i.cond.Broadcast()
	i.e.changes.bump()
}

// retryNow makes every file that waits for a retry eligible immediately.
func (i *Inbox) retryNow() int {
	now := time.Now()
	i.mu.Lock()
	defer i.mu.Unlock()
	n := 0
	for rel, en := range i.files {
		if en.phase == phaseBackoff && !en.waitOnline {
			en.nextTry = now
			i.pushDue(rel, now)
			n++
		}
	}
	return n
}

// watchLoop keeps the native filesystem watcher running. It follows the
// lifecycle of Syncthing's folder watcher (lib/model, monitorWatch): if the
// watcher cannot be started or fails, it is restarted with a backoff that
// grows while failures repeat and resets once the watcher has run for a
// while. A full scan is requested every time watching (re)starts, to pick
// up what happened while nobody was watching.
func (i *Inbox) watchLoop(ctx context.Context) {
	const (
		minPause = 10 * time.Second
		maxPause = 10 * time.Minute
	)
	ignore := func(rel string) (ignored, skipDir bool) {
		rel = filepath.ToSlash(rel)
		if rel == "." || rel == "" {
			return false, false
		}
		return i.excludedFile(rel), i.excludedDir(rel)
	}
	opts := stwatch.AggregateOptions{
		Name:    i.cfg.Name,
		Delay:   i.cfg.WatchDelay.D(),
		Timeout: i.cfg.WatchTimeout.D(),
	}
	pause := minPause
	for {
		watchCtx, cancel := context.WithCancel(ctx)
		events, errs, err := stwatch.Watch(watchCtx, i.rootPath, ignore, true)
		if errors.Is(err, stwatch.ErrWatchNotSupported) {
			cancel()
			i.setWatch(WatchUnsupported, "")
			i.log.Warn("native filesystem watching is not available in this build; relying on periodic scans", "rescan_interval", i.cfg.RescanInterval.D())
			return
		}
		var lastStart time.Time
		if err == nil {
			lastStart = time.Now()
			batches := make(chan []string)
			stwatch.Aggregate(watchCtx, events, batches, opts)
			i.setWatch(WatchActive, "")
			i.log.Info("watching for changes", "source", i.rootPath)
			// Whatever happened before the watcher was established was
			// not seen by it.
			i.requestScan(nil)
		watching:
			for {
				select {
				case paths := <-batches:
					i.requestScan(paths)
				case err = <-errs:
					break watching
				case <-ctx.Done():
					cancel()
					return
				}
			}
		}
		cancel()

		// The watcher failed to start or stopped with an error.
		wait := pause
		if !lastStart.IsZero() && time.Since(lastStart) > pause {
			pause = minPause
			wait = 0
		} else if pause < maxPause {
			pause *= 2
		}
		i.setWatch(WatchError, err.Error())
		i.log.Warn("filesystem watcher failed; relying on scans until it is back", "error", err, "restart_in", wait)
		// Nothing is being watched: look for what was missed now, even if
		// periodic scans are disabled.
		i.requestScan(nil)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (i *Inbox) setWatch(state, errMsg string) {
	i.mu.Lock()
	changed := i.watchState != state || i.watchErr != errMsg
	i.watchState = state
	i.watchErr = errMsg
	i.mu.Unlock()
	if changed {
		i.e.changes.bump()
	}
}
