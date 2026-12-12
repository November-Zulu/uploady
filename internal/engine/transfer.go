// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"syscall"
	"time"

	"github.com/rclone/rclone/fs/hash"

	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/failpoint"
	"github.com/November-Zulu/uploady/internal/fsid"
	"github.com/November-Zulu/uploady/internal/journal"
	"github.com/November-Zulu/uploady/internal/remote"
	"github.com/November-Zulu/uploady/internal/safefs"
)

// Directories uploady keeps inside every inbox, below config.StateDirName.
const (
	// commitDir is the quarantine a source file is moved into as the first
	// step of its removal.
	commitDir = config.StateDirName + "/commit"
	// rescuedDir receives a quarantined file that turned out to have
	// changed and could not be moved back because a new file had taken its
	// place.
	rescuedDir = config.StateDirName + "/rescued"
	// localQuarantinePrefix starts the name a source is given when it is
	// quarantined in its own directory, which is done when it lives on
	// another filesystem than the inbox root and cannot be moved to
	// commitDir.
	localQuarantinePrefix = ".uploady-commit-"
)

// errRecoveryBusy is returned when the interrupted commit of a file is
// being recovered by somebody else at this moment.
var errRecoveryBusy = errors.New("an interrupted earlier commit of this file is being recovered")

// Stages of a transfer, as shown by the status API.
const (
	StageWaiting   = "waiting"
	StageHashing   = "hashing"
	StageChecking  = "checking-destination"
	StageUploading = "uploading"
	StageVerifying = "verifying"
	StageCommit    = "committing"
)

// Error classes, as shown by the status API.
const (
	ClassSource      = "source"
	ClassDestination = "destination"
	ClassIntegrity   = "integrity"
	ClassConflict    = "conflict"
	ClassCommit      = "commit"
	ClassJournal     = "journal"
	ClassUnsafe      = "unsafe-path"
	ClassOffline     = "offline"
)

type outcome int

const (
	// outDone: delivery was verified and the source removed.
	outDone outcome = iota
	// outGone: the source disappeared before anything was delivered.
	outGone
	// outChanged: the source changed; it starts over once it is stable.
	outChanged
	// outRetry: the attempt failed and is retried with backoff.
	outRetry
	// outHeld: the file needs attention; it is retried slowly.
	outHeld
	// outCanceled: the service is shutting down.
	outCanceled
)

type result struct {
	outcome outcome
	err     error
	class   string
	// remote is set when the failure happened while talking to the
	// destination, which makes it worth checking whether it is reachable.
	remote bool
	rec    *journal.Record
}

// errCommitChanged is returned by the commit step when the source turned
// out not to be the delivered version any more.
var errCommitChanged = errors.New("source changed before it could be removed")

// conflictError is returned when something at the destination is in the way
// and the file is to be held: a different file of the same name with the
// policy to hold, or a file where a directory is needed.
type conflictError struct {
	name   string
	parent bool
}

func (e *conflictError) Error() string {
	if e.parent {
		return fmt.Sprintf("a file exists at the destination where a directory is needed to store %q; it is never replaced", e.name)
	}
	return fmt.Sprintf("a different file already exists at the destination as %q and on_conflict is %q", e.name, config.ConflictHold)
}

// plan is the decision where and whether to upload.
type plan struct {
	name     string
	existing bool   // an identical object is already there
	conflict bool   // name is the alternative, conflict name
	method   string // how an existing object was found identical
}

// transfer runs the complete lifecycle for one version of one file:
//
//	hash → choose destination name → record intent → upload → verify →
//	recheck source → record verified/committing → quarantine → recheck →
//	remove → record done
//
// Every step is idempotent. Recovery from an interruption at any point
// consists of running transfer again: it re-establishes everything from the
// source file and the destination and never trusts an earlier attempt.
func (i *Inbox) transfer(ctx context.Context, dest *remote.Dest, rel string, fp fsid.Fingerprint, stage func(string)) result {
	if ctx.Err() != nil {
		return result{outcome: outCanceled}
	}
	name := i.cfg.Name

	prev, err := i.e.journal.Get(name, rel)
	if err != nil {
		return result{outcome: outRetry, err: fmt.Errorf("reading journal: %w", err), class: ClassJournal}
	}
	if prev != nil && prev.State == journal.StateCommitting && prev.Quarantine != "" {
		// An earlier version of this file was interrupted in the middle
		// of its commit. Finish that first: the record must not be
		// overwritten while its file sits in the quarantine.
		if err := i.recoverRecord(ctx, prev); err != nil {
			if ctx.Err() != nil {
				return result{outcome: outCanceled}
			}
			return result{outcome: outRetry, err: fmt.Errorf("recovering interrupted commit: %w", err), class: ClassCommit}
		}
	}
	rec := &journal.Record{Inbox: name, Rel: rel, Fingerprint: fp, Size: fp.Size}
	if prev != nil {
		rec.FirstSeen = prev.FirstSeen
		rec.Attempts = prev.Attempts
	}
	rec.Attempts++
	fail := func(out outcome, class string, remoteStage bool, err error) result {
		if ctx.Err() != nil {
			return result{outcome: outCanceled, rec: rec}
		}
		return result{outcome: out, err: err, class: class, remote: remoteStage, rec: rec}
	}

	// 1. Hash the source. The hashes describe exactly the version
	// identified by fp; HashFile fails if the file is or becomes anything
	// else while it is read.
	stage(StageHashing)
	want, err := remote.HashSource(ctx, i.root, rel, fp, dest.HashTypes())
	if err != nil {
		return i.sourceFailure(ctx, rel, rec, err)
	}
	hashes := want.Hashes
	sum := hashes[hash.SHA256]
	rec.SHA256 = sum
	if err := failpoint.Hit(failpoint.AfterHash); err != nil {
		return fail(outRetry, ClassSource, false, err)
	}

	// 2. Decide where the file goes. An identical object that is already
	// there (a duplicate submission, or an earlier attempt that was
	// interrupted after its upload) satisfies delivery without uploading.
	//
	// From the moment a name is examined until what was put there has been
	// verified, the name is locked: two transfers that map to the same
	// destination name (from two inboxes sharing a destination, or from
	// file names that only differ in case or Unicode normalisation) must
	// not both find it free and upload over each other.
	stage(StageChecking)
	var held []func()
	release := func() {
		for _, unlock := range held {
			unlock()
		}
		held = nil
	}
	defer release()
	lock := func(name string) error {
		unlock, err := i.e.names.acquire(ctx, destKey(dest, name))
		if err != nil {
			return err
		}
		held = append(held, unlock)
		return nil
	}
	natural := destName(rel)
	if err := lock(natural); err != nil {
		return result{outcome: outCanceled, rec: rec}
	}
	if err := dest.CheckAvailable(); err != nil {
		return fail(outRetry, ClassDestination, true, err)
	}
	pl, err := i.resolveName(ctx, dest, natural, sum, want, lock)
	if err != nil {
		var conflict *conflictError
		if errors.As(err, &conflict) {
			return fail(outHeld, ClassConflict, false, err)
		}
		return fail(outRetry, ClassDestination, true, fmt.Errorf("checking destination: %w", err))
	}
	rec.DestName, rec.Conflict, rec.Existing = pl.name, pl.conflict, pl.existing
	method := pl.method

	if !pl.existing {
		// 3. Record the intent before the first byte is sent.
		rec.State = journal.StateTransferring
		if err := i.e.journal.Put(rec); err != nil {
			return fail(outRetry, ClassJournal, false, fmt.Errorf("writing journal: %w", err))
		}
		if err := failpoint.Hit(failpoint.AfterIntent); err != nil {
			return fail(outRetry, ClassDestination, false, err)
		}

		// 4. Upload. The source object only ever yields the hashed
		// version of the file and aborts the transfer if it changes.
		stage(StageUploading)
		src := remote.NewSource(i.root, rel, fp, hashes)
		src.OnRead = func(int) error { return failpoint.Hit(failpoint.MidUpload) }
		if err := dest.Upload(remote.WithStatsGroup(ctx, i.statsGroup()), pl.name, src); err != nil {
			if errors.Is(err, remote.ErrSourceChanged) {
				return i.sourceFailure(ctx, rel, rec, err)
			}
			return fail(outRetry, ClassDestination, true, fmt.Errorf("upload: %w", err))
		}
		if err := failpoint.Hit(failpoint.AfterUpload); err != nil {
			return fail(outRetry, ClassDestination, false, err)
		}

		// 5. Verify delivery independently of the upload: look the
		// object up afresh and compare it with the hashes of the source.
		stage(StageVerifying)
		method, err = dest.Verify(ctx, pl.name, want, i.cfg.Verify)
		if err != nil {
			if errors.Is(err, remote.ErrMismatch) && ctx.Err() == nil {
				// The object this attempt has just created is corrupt.
				// Remove it, as rclone does with a copy that fails its
				// check, so that the retry finds the name free again.
				i.log.Error("integrity check of delivered object failed, removing it", "file", rel, "dest_name", pl.name, "error", err)
				if rmErr := dest.RemoveIfOurs(ctx, pl.name, time.Unix(0, fp.MtimeNS)); rmErr != nil {
					i.log.Error("the object that failed verification was left at the destination", "file", rel, "dest_name", pl.name, "error", rmErr)
				}
				return fail(outRetry, ClassIntegrity, false, err)
			}
			return fail(outRetry, ClassDestination, true, fmt.Errorf("verification: %w", err))
		}
	}
	rec.VerifyMethod = method

	// A local destination must still be the directory that was probed, and
	// what was written to it must be on stable storage.
	if err := dest.CheckAvailable(); err != nil {
		return fail(outRetry, ClassDestination, true, err)
	}
	if err := dest.Durable(pl.name); err != nil {
		return fail(outRetry, ClassDestination, true, err)
	}
	release()
	if err := failpoint.Hit(failpoint.AfterVerify); err != nil {
		return fail(outRetry, ClassCommit, false, err)
	}

	// 6. Delivery is established. Before anything is done to the source,
	// check that it still is the delivered version.
	stage(StageCommit)
	fi, err := i.root.Lstat(rel)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// Somebody else removed the source after it was delivered.
		i.log.Warn("source disappeared after verified delivery", "file", rel, "dest_name", pl.name)
		return i.completed(rec)
	case err != nil:
		return fail(outRetry, ClassSource, false, err)
	case !fsid.FromFileInfo(fi).Equal(fp):
		i.log.Warn("source changed after its previous version was delivered; the new version will be delivered separately", "file", rel, "dest_name", pl.name)
		return result{outcome: outChanged, rec: rec}
	}

	// 7. Commit: record that delivery was verified and remove the source.
	// From here on a crash can at worst leave the source in place or in
	// the quarantine, both of which are recovered.
	rec.State = journal.StateVerified
	rec.VerifiedAt = time.Now()
	if err := i.commit(ctx, rec); err != nil {
		if errors.Is(err, errCommitChanged) {
			i.log.Warn("source changed before it could be removed; it stays in the inbox", "file", rel)
			return result{outcome: outChanged, rec: rec}
		}
		// The source may be sitting in the quarantine now. Have the
		// recovery look at it.
		go i.requestScan(nil)
		return fail(outRetry, ClassCommit, false, fmt.Errorf("removing source: %w", err))
	}
	res := i.completed(rec)
	if err := failpoint.Hit(failpoint.AfterComplete); err != nil {
		return res
	}
	if i.cfg.PruneEmptyDirs {
		i.pruneParents(rel)
	}
	return res
}

// completed records the end of a transfer in the journal.
func (i *Inbox) completed(rec *journal.Record) result {
	if err := i.e.journal.Complete(rec); err != nil {
		// The file was delivered and removed; only the bookkeeping
		// failed. The stale record is cleaned up by the next scan.
		i.log.Error("could not record completed transfer", "file", rec.Rel, "error", err)
	}
	return result{outcome: outDone, rec: rec}
}

// sourceFailure classifies an error reading the source.
func (i *Inbox) sourceFailure(ctx context.Context, rel string, rec *journal.Record, err error) result {
	if ctx.Err() != nil {
		return result{outcome: outCanceled, rec: rec}
	}
	if errors.Is(err, remote.ErrSourceChanged) {
		if _, statErr := i.root.Lstat(rel); errors.Is(statErr, fs.ErrNotExist) {
			return result{outcome: outGone, rec: rec}
		}
		i.log.Debug("source changed during transfer", "file", rel, "error", err)
		return result{outcome: outChanged, rec: rec}
	}
	return result{outcome: outRetry, err: err, class: ClassSource, rec: rec}
}

// resolveName decides under which name the content is to be found at the
// destination, and whether it already is. lock is called for every name
// before it is examined.
func (i *Inbox) resolveName(ctx context.Context, dest *remote.Dest, natural, sum string, want remote.Expected, lock func(name string) error) (plan, error) {
	// Whether an object that is already there has the same content is
	// never decided on size and modification time alone: those do not make
	// two files the same. With verify = "size" it is established by
	// checksum or by comparing the content; with "sample" by the spot
	// check, which does look at content.
	mode := i.cfg.Verify
	if mode == config.VerifySize {
		mode = config.VerifyStrict
	}
	check := func(name string) (free, identical bool, method string, err error) {
		obj, err := dest.Stat(ctx, name)
		switch {
		case errors.Is(err, remote.ErrNotFound):
			return true, false, "", nil
		case errors.Is(err, remote.ErrNotAFile):
			return false, false, "", nil
		case errors.Is(err, remote.ErrParentIsFile):
			// No alternative name helps: the directory itself cannot
			// exist. This needs an operator.
			return false, false, "", &conflictError{name: name, parent: true}
		case err != nil:
			return false, false, "", err
		}
		identical, method, err = dest.Compare(ctx, obj, want, mode)
		return false, identical, method, err
	}

	free, identical, method, err := check(natural)
	switch {
	case err != nil:
		return plan{}, err
	case free:
		return plan{name: natural}, nil
	case identical:
		return plan{name: natural, existing: true, method: method}, nil
	}

	// Something different is in the way. It is never overwritten.
	if i.cfg.OnConflict == config.ConflictHold {
		return plan{}, &conflictError{name: natural}
	}
	alt := conflictName(natural, sum)
	if err := lock(alt); err != nil {
		return plan{}, err
	}
	free, identical, method, err = check(alt)
	switch {
	case err != nil:
		return plan{}, err
	case free:
		return plan{name: alt, conflict: true}, nil
	case identical:
		return plan{name: alt, conflict: true, existing: true, method: method}, nil
	}
	return plan{}, fmt.Errorf("the conflict name %q is itself occupied by different content", alt)
}

// commit removes the source of a transfer whose delivery was verified.
//
// The source is not unlinked by path: between the last check and an unlink
// the path could come to name a new, undelivered file. Instead the file is
// first renamed into the quarantine directory, which atomically takes
// whatever the path names out of the reach of writers that go by path. The
// quarantined file is then checked to be the delivered version, and only
// then removed. If it is not, it is moved back.
func (i *Inbox) commit(ctx context.Context, rec *journal.Record) error {
	if err := i.root.MkdirAll(commitDir, 0o700); err != nil {
		return err
	}
	q := quarantineName(rec.Inbox, rec.Rel)
	central := commitDir + "/" + q
	local := localQuarantine(rec.Rel, q)
	// The quarantine must be a real directory of the inbox. A symbolic
	// link in its place could redirect the source somewhere else.
	if err := i.root.CheckParents(central); err != nil {
		return fmt.Errorf("commit quarantine: %w", err)
	}
	for _, slot := range []string{central, local} {
		if _, err := i.root.Lstat(slot); err == nil {
			// Left behind by an interrupted commit of an earlier version
			// of this file. Renaming over it would destroy it.
			go i.requestScan(nil)
			return fmt.Errorf("the commit quarantine slot %s is occupied and awaiting recovery", slot)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if !i.lockCommit(q) {
		return errRecoveryBusy
	}
	defer i.unlockCommit(q)

	// This record is the durable statement that delivery of exactly this
	// version was verified. Recovery relies on it: a file found in the
	// quarantine with such a record only needs to be compared with it.
	rec.State = journal.StateCommitting
	rec.Quarantine = central
	if err := i.e.journal.Put(rec); err != nil {
		return fmt.Errorf("writing journal: %w", err)
	}
	if err := failpoint.Hit(failpoint.AfterCommittingRecord); err != nil {
		return err
	}
	// revert takes back the claim that the source is being committed.
	revert := func() {
		rec.State = journal.StateVerified
		rec.Quarantine = ""
		if err := i.e.journal.Put(rec); err != nil {
			i.log.Error("could not update journal", "file", rec.Rel, "error", err)
		}
	}

	// The last look at the source in its place, immediately before it is
	// taken away, including its inode change time (which the quarantined
	// file can no longer be asked for, as renaming changes it).
	fi, err := i.root.Lstat(rec.Rel)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		i.log.Warn("source disappeared after verified delivery", "file", rec.Rel)
		rec.Quarantine = ""
		return nil
	case err != nil:
		revert()
		return err
	case !fi.Mode().IsRegular() || !fsid.FromFileInfo(fi).Equal(rec.Fingerprint):
		revert()
		return errCommitChanged
	}
	if err := failpoint.Hit(failpoint.BeforeQuarantine); err != nil {
		return err
	}

	err = i.root.Rename(rec.Rel, rec.Quarantine)
	if errors.Is(err, syscall.EXDEV) {
		// The file lives on another filesystem than the inbox root (a
		// nested mount). Quarantine it in its own directory instead, under
		// a name that scans ignore.
		rec.Quarantine = local
		if err := i.e.journal.Put(rec); err != nil {
			return fmt.Errorf("writing journal: %w", err)
		}
		err = i.root.Rename(rec.Rel, rec.Quarantine)
	}
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		// The source disappeared by itself after delivery.
		i.log.Warn("source disappeared after verified delivery", "file", rec.Rel)
		rec.Quarantine = ""
		return nil
	default:
		revert()
		return err
	}
	if err := failpoint.Hit(failpoint.AfterQuarantine); err != nil {
		return err
	}
	return i.finishQuarantined(ctx, rec)
}

// localQuarantine is the quarantine slot of rel inside its own directory.
func localQuarantine(rel, q string) string {
	return path.Join(path.Dir(rel), localQuarantinePrefix+q)
}

// finishQuarantined completes the commit of a file that is in the
// quarantine: if it is the delivered version it is removed, otherwise it is
// moved back to where it came from. It is used by commit and by recovery.
func (i *Inbox) finishQuarantined(ctx context.Context, rec *journal.Record) error {
	qrel := rec.Quarantine
	fi, err := i.root.Lstat(qrel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // already removed
	}
	if err != nil {
		return err
	}
	// Whatever the rename picked up that is not a regular file (the path
	// may have come to name a directory or a symbolic link in the last
	// instant) is certainly not the delivered version.
	same := false
	if fi.Mode().IsRegular() {
		same, err = i.isDeliveredVersion(ctx, qrel, rec, false)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case errors.Is(err, safefs.ErrNotRegular), errors.Is(err, safefs.ErrUnsafePath):
			same = false
		case err != nil:
			// Not established either way, for example because of an I/O
			// error or shutdown. The file stays quarantined and is
			// recovered later.
			return err
		}
	}
	if !same {
		return i.restore(rec, qrel)
	}
	if err := failpoint.Hit(failpoint.BeforeUnlink); err != nil {
		return err
	}
	if err := i.root.RemoveFile(qrel); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return failpoint.Hit(failpoint.AfterUnlink)
}

// isDeliveredVersion reports whether the file at rel is the version of the
// source described by rec. With strict set the inode change time has to be
// unchanged as well, which cannot be asked of a file that was renamed.
func (i *Inbox) isDeliveredVersion(ctx context.Context, rel string, rec *journal.Record, strict bool) (bool, error) {
	f, fi, err := i.root.OpenRegular(rel)
	if err != nil {
		return false, err
	}
	defer f.Close()
	matches := func(fi os.FileInfo) bool {
		got := fsid.FromFileInfo(fi)
		if strict {
			return got.Equal(rec.Fingerprint)
		}
		return got.SameFile(rec.Fingerprint)
	}
	if !matches(fi) {
		return false, nil
	}
	if i.cfg.SourceRecheck != config.RecheckRehash {
		return true, nil
	}
	h := sha256.New()
	buf := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			return false, err
		}
	}
	if hex.EncodeToString(h.Sum(nil)) != rec.SHA256 {
		return false, nil
	}
	if fi, err = f.Stat(); err != nil {
		return false, err
	}
	return matches(fi), nil
}

// restore moves something that was quarantined but is not the delivered
// version back to its place in the inbox, without ever replacing what has
// appeared there in the meantime.
func (i *Inbox) restore(rec *journal.Record, qrel string) error {
	if parent := path.Dir(rec.Rel); parent != "." {
		if err := i.root.MkdirAll(parent, 0o755); err != nil {
			return fmt.Errorf("restoring source from quarantine: %w", err)
		}
	}
	err := i.moveNoReplace(qrel, rec.Rel)
	if errors.Is(err, fs.ErrExist) {
		if i.root.SameFile(qrel, rec.Rel) {
			// An earlier restore got as far as linking the file back.
			err = i.root.RemoveFile(qrel)
		} else {
			// Something new has taken the place. Keep what was
			// quarantined safe where an operator can find it.
			err = i.rescue(rec, qrel)
		}
	}
	if err != nil {
		// The record stays in state "committing": recovery tries again.
		return fmt.Errorf("restoring source from quarantine: %w", err)
	}
	rec.State = journal.StateFailed
	rec.Quarantine = ""
	rec.LastError = errCommitChanged.Error()
	rec.ErrorClass = ClassSource
	if err := i.e.journal.Put(rec); err != nil {
		i.log.Error("could not update journal", "file", rec.Rel, "error", err)
	}
	return errCommitChanged
}

// rescue moves a quarantined entry that can neither be removed nor be put
// back into the rescue directory, under a name that is not taken.
func (i *Inbox) rescue(rec *journal.Record, qrel string) error {
	if err := i.root.MkdirAll(rescuedDir, 0o700); err != nil {
		return err
	}
	q := quarantineName(rec.Inbox, rec.Rel)
	var err error
	for attempt := 0; attempt < 100; attempt++ {
		target := fmt.Sprintf("%s/%s-%d-%s", rescuedDir, q, time.Now().UnixNano(), path.Base(rec.Rel))
		err = i.moveNoReplace(qrel, target)
		if err == nil {
			i.log.Error("a changed source could not be moved back because something new took its place; it was kept aside and needs manual attention",
				"file", rec.Rel, "rescued_to", path.Join(i.rootPath, target))
			return nil
		}
		if !errors.Is(err, fs.ErrExist) {
			break
		}
	}
	return err
}

// moveNoReplace moves from to to, failing with fs.ErrExist if to exists.
func (i *Inbox) moveNoReplace(from, to string) error {
	err := i.root.RenameNoReplace(from, to)
	if err == nil || !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	// No atomic no-replace rename on this filesystem. A hard link fails if
	// the target exists, which gives the same guarantee for files.
	err = i.root.Link(from, to)
	switch {
	case err == nil:
		// Should the removal fail the entry stays quarantined as a second
		// link to the restored file; restore recognises that next time.
		return i.root.RemoveFile(from)
	case errors.Is(err, fs.ErrExist):
		return err
	}
	// Neither is available (for example on FAT). Checking and renaming
	// leaves a minimal window.
	if _, statErr := i.root.Lstat(to); statErr == nil {
		return fs.ErrExist
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return statErr
	}
	return i.root.Rename(from, to)
}

// recoverQuarantine finishes commits that were interrupted by a crash or an
// error, and reconciles the journal with what is in the inbox. It runs at
// startup and with every full scan.
func (i *Inbox) recoverQuarantine(ctx context.Context) {
	name := i.cfg.Name
	records, err := i.e.journal.Active(name)
	if err != nil {
		i.log.Error("could not read journal for recovery", "error", err)
		return
	}

	// Interrupted commits, as recorded in the journal.
	referenced := map[string]bool{}
	for _, rec := range records {
		if rec.State != journal.StateCommitting || rec.Quarantine == "" {
			continue
		}
		referenced[rec.Quarantine] = true
		err := i.recoverRecord(ctx, rec)
		switch {
		case err == nil, errors.Is(err, errRecoveryBusy):
		case ctx.Err() != nil:
			return
		default:
			i.log.Error("could not recover interrupted commit, will try again", "file", rec.Rel, "error", err)
		}
	}

	// Anything else in the quarantine directory is of unknown origin. It is
	// never deleted and never guessed at.
	entries, err := i.root.ReadDir(commitDir)
	switch {
	case err == nil:
		var orphans []string
		for _, entry := range entries {
			if referenced[commitDir+"/"+entry.Name()] || i.commitLocked(entry.Name()) {
				continue
			}
			orphans = append(orphans, entry.Name())
			i.warnOnce("orphan/"+entry.Name(), func(log *slog.Logger) {
				log.Error("unknown entry in the commit quarantine needs manual attention; it is not touched", "path", path.Join(i.rootPath, commitDir, entry.Name()))
			})
		}
		i.setOrphans(orphans)
	case errors.Is(err, fs.ErrNotExist):
		i.setOrphans(nil)
	default:
		i.log.Error("could not read commit quarantine", "error", err)
	}

	// Records whose file is gone from the inbox altogether.
	for _, listed := range records {
		if i.tracked(listed.Rel) {
			continue // the transfer of this file takes care of its record
		}
		rec, err := i.e.journal.Get(name, listed.Rel)
		if err != nil || rec == nil {
			continue // completed in the meantime
		}
		if rec.Quarantine != "" {
			// Only a definite "does not exist" counts as gone.
			if _, err := i.root.Lstat(rec.Quarantine); !errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		if _, err := i.root.Lstat(rec.Rel); !errors.Is(err, fs.ErrNotExist) {
			continue // there, or not known to be gone: the scan decides
		}
		if rec.State == journal.StateCommitting || rec.State == journal.StateVerified {
			// Delivery had been verified and the source is gone, so the
			// commit did happen (or the file was removed by hand).
			i.log.Info("recovered completed transfer", "file", rec.Rel, "dest_name", rec.DestName)
			i.completed(rec)
			i.noteDelivered(rec)
			continue
		}
		// The source disappeared before delivery was verified. There is
		// nothing left to transfer.
		if err := i.e.journal.Delete(name, rec.Rel); err != nil {
			i.log.Error("could not remove stale journal record", "file", rec.Rel, "error", err)
		}
	}
}

// recoverRecord finishes the interrupted commit described by rec, whose
// source file may be sitting in the quarantine.
//
// The record was written in state "committing" only after delivery had been
// verified, so all that is left to establish is whether the quarantined
// file is the delivered version: if so it is removed, otherwise put back.
// It returns errRecoveryBusy if somebody else is working on it right now.
func (i *Inbox) recoverRecord(ctx context.Context, rec *journal.Record) error {
	q := quarantineName(rec.Inbox, rec.Rel)
	if !i.lockCommit(q) {
		return errRecoveryBusy
	}
	defer i.unlockCommit(q)

	// Now that the lock is held, make sure the record still is current.
	cur, err := i.e.journal.Get(rec.Inbox, rec.Rel)
	if err != nil {
		return err
	}
	if cur == nil || cur.State != journal.StateCommitting || cur.Quarantine == "" {
		return nil
	}
	if _, err := i.root.Lstat(cur.Quarantine); errors.Is(err, fs.ErrNotExist) {
		return nil // nothing was quarantined; the source decides what is next
	} else if err != nil {
		return err
	}
	err = i.finishQuarantined(ctx, cur)
	switch {
	case err == nil:
		i.log.Info("recovered interrupted commit", "file", cur.Rel, "dest_name", cur.DestName)
		i.completed(cur)
		i.noteDelivered(cur)
		return nil
	case errors.Is(err, errCommitChanged):
		i.log.Warn("recovered interrupted commit: the source had changed and was put back", "file", cur.Rel)
		i.reobserve(cur.Rel)
		return nil
	default:
		return err
	}
}

// pruneParents removes the directories above rel that have become empty,
// stopping at the first that is not. Only directories uploady has just
// emptied itself are considered.
func (i *Inbox) pruneParents(rel string) {
	for dir := path.Dir(rel); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if err := i.root.RemoveEmptyDir(dir); err != nil {
			return
		}
		i.log.Debug("removed empty directory", "dir", dir)
	}
}
