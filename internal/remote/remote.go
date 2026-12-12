// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package remote integrates the rclone library: it opens destinations from
// existing rclone remote configurations, uploads files with
// operations.Copy and independently verifies what was delivered.
package remote

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	rcconfig "github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/configstruct"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/fs/operations"
	"github.com/rclone/rclone/fs/rc"
	"github.com/rclone/rclone/lib/atexit"

	"github.com/November-Zulu/uploady/internal/keystore"
	"github.com/November-Zulu/uploady/internal/redact"
)

// Options configures the embedded rclone library.
type Options struct {
	// ConfigFile is the rclone configuration file. Empty selects rclone's
	// default.
	ConfigFile string
	// BwLimit is a limit or timetable in rclone's --bwlimit syntax.
	BwLimit string
	// Options are rclone global options keyed by their config name.
	Options map[string]string
	// Logger receives rclone's own log output.
	Logger *slog.Logger
	// KeyStore, if set, makes the saved connections encrypted at rest with
	// a key kept in it.
	KeyStore keystore.Store
	// ReadOnly keeps Init from creating a key or rewriting the connections
	// file: for commands that only inspect.
	ReadOnly bool
}

var (
	initMu   sync.Mutex
	initDone bool
)

// Init configures the rclone library. rclone keeps its configuration in
// process wide state, so only the first call has an effect.
func Init(o Options) error {
	initMu.Lock()
	defer initMu.Unlock()
	if initDone {
		return nil
	}
	ctx := context.Background()

	// rclone installs its own SIGINT/SIGTERM handler the first time a
	// transfer starts, and that handler exits the process. The service
	// does its own graceful shutdown, so rclone's handler must never be
	// installed.
	atexit.IgnoreSignals()

	if o.Logger != nil {
		fs.SetLogger(&logHandler{logger: o.Logger})
	}

	if o.ConfigFile != "" {
		if err := rcconfig.SetConfigPath(o.ConfigFile); err != nil {
			return fmt.Errorf("rclone config: %w", err)
		}
	}
	// A service must never block on a terminal prompt, which is what
	// rclone would do for the password of an encrypted configuration.
	fs.GetConfig(ctx).AskPassword = false

	if path := rcconfig.GetConfigPath(); path != "" && path != os.DevNull && !o.ReadOnly {
		if err := tidyInterruptedSave(path); err != nil {
			return err
		}
	}
	key, migrate := "", false
	if o.KeyStore != nil {
		path := rcconfig.GetConfigPath()
		if path == "" {
			return errors.New("encrypting the saved connections needs a connections file (rclone.config)")
		}
		var lockedOut bool
		var err error
		key, migrate, lockedOut, err = unlock(path, o.KeyStore, o.ReadOnly)
		if err != nil {
			return err
		}
		if lockedOut {
			// rclone ends the process if it cannot read its configuration.
			// Keep it away from the file; the service runs without saved
			// connections and says why.
			if o.Logger != nil {
				o.Logger.Error("the saved connections cannot be unlocked; running without them", "reason", ConnectionsProblem())
			}
			if err := rcconfig.SetConfigPath(""); err != nil {
				return err
			}
		}
	}
	installStorage(key)
	if migrate {
		// The file was written before encryption was switched on. Load it
		// and write it back, now encrypted and private.
		path := rcconfig.GetConfigPath()
		err := rcconfig.LoadedData().Save()
		if err == nil {
			err = guard.saveResult()
		}
		switch {
		case err == nil:
			if o.Logger != nil {
				o.Logger.Info("the saved connections are now encrypted", "file", path, "key", o.KeyStore.Describe())
			}
		default:
			encryptionMu.Lock()
			encrypted = false
			encryptionMu.Unlock()
			if o.Logger != nil {
				o.Logger.Error("the saved connections could not be encrypted and are still stored as they were", "file", path, "error", err)
			}
		}
	}

	ci := fs.GetConfig(ctx)
	if len(o.Options) > 0 {
		if err := configstruct.Set(configmap.Simple(o.Options), ci); err != nil {
			return fmt.Errorf("rclone options: %w", err)
		}
		if _, ok := o.Options["multi_thread_streams"]; ok {
			ci.MultiThreadSet = true
		}
	}
	// A service must never block on a terminal prompt.
	ci.AskPassword = false
	// rclone's own post-transfer checks stay enabled; uploady verifies
	// delivery independently on top of them.
	ci.IgnoreChecksum = false
	ci.IgnoreSize = false
	ci.DryRun = false
	// rclone reports each transferred file at INFO; uploady logs its own
	// lifecycle events, so only pass on notices and above unless debugging.
	ci.LogLevel = fs.LogLevelNotice
	if o.Logger != nil && o.Logger.Enabled(ctx, slog.LevelDebug) {
		ci.LogLevel = fs.LogLevelDebug
	}
	if o.BwLimit != "" {
		if err := ci.BwLimit.Set(o.BwLimit); err != nil {
			return fmt.Errorf("rclone bwlimit: %w", err)
		}
	}

	// Starts the bandwidth limiter and the transfer statistics.
	accounting.Start(ctx)
	initDone = true
	return nil
}

// ConfigFilePath returns the rclone configuration file in use.
func ConfigFilePath() string {
	return rcconfig.GetConfigPath()
}

// CheckSpec checks, without contacting the remote, that the destination
// refers to a remote that exists in the rclone configuration or is
// otherwise well formed.
func CheckSpec(spec string) error {
	_, _, _, _, err := fs.ConfigFs(spec)
	if err != nil {
		return errors.New(redact.String(err.Error()))
	}
	return nil
}

// ErrNotFound is returned by Stat when no object exists at a name.
var ErrNotFound = errors.New("object not found at destination")

// ErrNotAFile is returned by Stat when something other than a file, such as
// a directory, occupies a name.
var ErrNotAFile = errors.New("destination name is occupied by something that is not a file")

// ErrUnavailable is returned when a local destination directory is missing
// or is no longer the directory that was found when it was last probed, as
// happens when the volume it lives on is unmounted.
var ErrUnavailable = errors.New("local destination directory is not available")

// ErrNotOurs is returned by RemoveIfOurs when the object at a name does not
// look like the one this process uploaded.
var ErrNotOurs = errors.New("object at the destination was not created by this transfer")

// ErrParentIsFile is returned by Stat when a file exists at the destination
// where the name needs a directory.
var ErrParentIsFile = errors.New("a file exists at the destination where a directory is needed")

// Dest is an opened destination.
type Dest struct {
	f       fs.Fs
	display string

	mu       sync.Mutex
	rootInfo os.FileInfo // identity of a local destination directory
}

// Opener opens the rclone Fs for a destination specification. Tests replace
// it to inject faults.
var Opener = func(ctx context.Context, spec string) (fs.Fs, error) {
	return fs.NewFs(ctx, spec)
}

// Open opens the destination described by spec, which is either an rclone
// remote path such as "remote:dir" or a local directory.
func Open(ctx context.Context, spec string) (*Dest, error) {
	f, err := Opener(ctx, spec)
	if err != nil {
		if errors.Is(err, fs.ErrorIsFile) {
			return nil, &ConfigError{Err: fmt.Errorf("destination %s is a file, not a directory", redact.Remote(spec))}
		}
		if errors.Is(err, fs.ErrorNotFoundInConfigFile) {
			return nil, &ConfigError{Err: fmt.Errorf("destination %s: remote is not defined in the rclone configuration %s", redact.Remote(spec), ConfigFilePath())}
		}
		return nil, err
	}
	return &Dest{f: f, display: redact.Remote(spec)}, nil
}

// NewDest wraps an already opened rclone Fs.
func NewDest(f fs.Fs, display string) *Dest {
	return &Dest{f: f, display: display}
}

// ConfigError is a destination error that retrying cannot fix.
type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return e.Err.Error() }
func (e *ConfigError) Unwrap() error { return e.Err }

// Display returns the destination specification with credentials removed.
func (d *Dest) Display() string { return d.display }

// Fs returns the underlying rclone Fs.
func (d *Dest) Fs() fs.Fs { return d.f }

// IsLocal reports whether the destination is a local filesystem.
func (d *Dest) IsLocal() bool { return d.f.Features().IsLocal }

// HashTypes returns the checksum types the destination can report.
func (d *Dest) HashTypes() hash.Set { return d.f.Hashes() }

// Probe checks that the destination is reachable.
//
// For remote backends it asks for an object that does not exist, which is
// the cheapest request that exercises authentication and connectivity. For
// local destinations the directory must already exist: it is never created
// implicitly, so that an unmounted volume is treated as an unreachable
// destination instead of being silently replaced by a directory on the
// local disk.
func (d *Dest) Probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if d.IsLocal() {
		fi, err := os.Stat(d.f.Root())
		if err != nil {
			return fmt.Errorf("%w (it is never created automatically): %v", ErrUnavailable, err)
		}
		if !fi.IsDir() {
			return &ConfigError{Err: fmt.Errorf("local destination %s is not a directory", d.f.Root())}
		}
		// Remember which directory this is; CheckAvailable compares.
		d.mu.Lock()
		d.rootInfo = fi
		d.mu.Unlock()
		return nil
	}
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	_, err := d.f.NewObject(ctx, ".uploady-probe-"+hex.EncodeToString(nonce[:]))
	if err == nil || errors.Is(err, fs.ErrorObjectNotFound) || errors.Is(err, fs.ErrorDirNotFound) {
		return nil
	}
	return err
}

// CheckAvailable verifies, for a local destination, that its directory
// still is the directory that was probed. Without this check a volume that
// is unmounted while the service runs would be silently replaced: rclone
// would recreate the directory tree on the disk underneath the mount point
// and "deliver" into it. It is a no-op for remote destinations.
func (d *Dest) CheckAvailable() error {
	if !d.IsLocal() {
		return nil
	}
	d.mu.Lock()
	known := d.rootInfo
	d.mu.Unlock()
	fi, err := os.Stat(d.f.Root())
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if known == nil || !os.SameFile(known, fi) {
		return fmt.Errorf("%w: %s was replaced", ErrUnavailable, d.f.Root())
	}
	return nil
}

// localPath returns the path of name below a local destination.
func (d *Dest) localPath(name string) string {
	return filepath.Join(d.f.Root(), filepath.FromSlash(name))
}

// Durable makes sure a delivered object survives a power failure. Remote
// backends acknowledge an upload once it is stored; a local filesystem
// (including a mounted network share) does not: rclone's local backend
// leaves the data in the page cache. So for local destinations the file and
// its directory are synced to stable storage before the source may go.
func (d *Dest) Durable(name string) error {
	if !d.IsLocal() {
		return nil
	}
	path := d.localPath(name)
	for _, p := range []string{path, filepath.Dir(path)} {
		f, err := os.Open(p)
		if err != nil {
			return fmt.Errorf("syncing delivered file: %w", err)
		}
		err = f.Sync()
		_ = f.Close()
		// Directories cannot be synced on every filesystem; that the file
		// itself can is what matters.
		if err != nil && p == path {
			return fmt.Errorf("syncing delivered file: %w", err)
		}
	}
	return nil
}

// Stat returns the object at name. It returns ErrNotFound if there is none
// and ErrNotAFile if the name is taken by something that is not a regular
// file, such as a directory.
func (d *Dest) Stat(ctx context.Context, name string) (fs.Object, error) {
	obj, err := d.f.NewObject(ctx, name)
	switch {
	case err == nil:
		return obj, nil
	case errors.Is(err, fs.ErrorObjectNotFound), errors.Is(err, fs.ErrorDirNotFound):
		if d.IsLocal() {
			// rclone's local backend does not report symbolic links and
			// other special files, yet an upload would replace them.
			if _, lerr := os.Lstat(d.localPath(name)); lerr == nil {
				return nil, ErrNotAFile
			}
		}
		return nil, ErrNotFound
	case errors.Is(err, fs.ErrorIsDir), errors.Is(err, fs.ErrorNotAFile):
		return nil, ErrNotAFile
	case errors.Is(err, syscall.ENOTDIR):
		return nil, fmt.Errorf("%w (%s)", ErrParentIsFile, name)
	default:
		return nil, err
	}
}

// Upload transfers src to name using rclone's operations.Copy, which
// provides low level retries, uploads under a temporary name where the
// backend needs it, bandwidth limiting, statistics and rclone's own
// post-transfer size and checksum comparison.
//
// The caller must have established that nothing exists at name: Upload
// never updates an existing object.
func (d *Dest) Upload(ctx context.Context, name string, src *Source) error {
	_, err := operations.Copy(ctx, d.f, nil, name, src)
	if err != nil && src.changed.Load() {
		// Make sure a change of the source is reported as such, whatever
		// the backend made of the read error.
		return fmt.Errorf("%w (%v)", ErrSourceChanged, err)
	}
	return err
}

// RemoveIfOurs deletes the object at name if it carries the modification
// time of the source that was just uploaded there. It is used to clean up
// an object uploaded by this process that failed verification, as rclone
// does with a copy that fails its own check.
//
// The modification time is the evidence that the object is the one this
// transfer created: rclone stamps every upload with the modification time
// of its source, and an object some other writer put at the name in the
// meantime will not share it. An object that does not match, or a
// destination that does not store modification times, yields ErrNotOurs and
// nothing is deleted.
func (d *Dest) RemoveIfOurs(ctx context.Context, name string, modTime time.Time) error {
	obj, err := d.f.NewObject(ctx, name)
	if errors.Is(err, fs.ErrorObjectNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	precision := d.f.Precision()
	if precision == fs.ModTimeNotSupported {
		return fmt.Errorf("%w: the destination does not record modification times", ErrNotOurs)
	}
	delta := obj.ModTime(ctx).Sub(modTime)
	if delta < 0 {
		delta = -delta
	}
	if delta > precision {
		return fmt.Errorf("%w: modification time differs by %v", ErrNotOurs, delta)
	}
	return obj.Remove(ctx)
}

// Progress is the progress of one upload in flight.
type Progress struct {
	Bytes    int64
	Percent  int
	SpeedBps float64
}

// GroupStats are rclone's transfer statistics of one statistics group.
type GroupStats struct {
	// SpeedBps is the current transfer rate of the group.
	SpeedBps float64
	// Transfers holds the uploads in flight by source name.
	Transfers map[string]Progress
}

// Stats returns rclone's transfer statistics of a statistics group.
func Stats(group string) GroupStats {
	out := GroupStats{Transfers: map[string]Progress{}}
	stats, err := accounting.StatsGroup(context.Background(), group).RemoteStats(false)
	if err != nil {
		return out
	}
	out.SpeedBps, _ = stats["speed"].(float64)
	list, _ := stats["transferring"].([]rc.Params)
	for _, tr := range list {
		name, _ := tr["name"].(string)
		var p Progress
		p.Bytes, _ = tr["bytes"].(int64)
		p.Percent, _ = tr["percentage"].(int)
		p.SpeedBps, _ = tr["speed"].(float64)
		out.Transfers[name] = p
	}
	if len(list) == 0 {
		// rclone reports the average speed of the finished transfers
		// while nothing is in flight; the current rate is zero.
		out.SpeedBps = 0
	}
	return out
}

// WithStatsGroup returns a context whose transfers are accounted in group.
func WithStatsGroup(ctx context.Context, group string) context.Context {
	return accounting.WithStatsGroup(ctx, group)
}

// logHandler forwards rclone's log records to the service logger.
type logHandler struct {
	logger *slog.Logger
}

func (h *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.logger.Enabled(ctx, mapLevel(level))
}

func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	attrs := []slog.Attr{slog.String("component", "rclone")}
	r.Attrs(func(a slog.Attr) bool {
		if a.Value.Kind() == slog.KindString {
			a.Value = slog.StringValue(redact.String(a.Value.String()))
		}
		attrs = append(attrs, a)
		return true
	})
	h.logger.LogAttrs(ctx, mapLevel(r.Level), redact.String(strings.TrimSpace(r.Message)), attrs...)
	return nil
}

func (h *logHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *logHandler) WithGroup(_ string) slog.Handler      { return h }

// mapLevel maps rclone's levels, which include NOTICE between INFO and
// WARNING, onto the standard ones.
func mapLevel(level slog.Level) slog.Level {
	switch {
	case level >= slog.LevelError:
		return slog.LevelError
	case level >= slog.LevelWarn:
		return slog.LevelWarn
	case level >= slog.LevelInfo:
		return slog.LevelInfo
	default:
		return slog.LevelDebug
	}
}
