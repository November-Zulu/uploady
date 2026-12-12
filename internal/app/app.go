// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package app wires the service together: logging, the rclone library, the
// journal, the engine and the status API.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/November-Zulu/uploady/internal/api"
	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/engine"
	"github.com/November-Zulu/uploady/internal/fsid"
	"github.com/November-Zulu/uploady/internal/journal"
	"github.com/November-Zulu/uploady/internal/keystore"
	"github.com/November-Zulu/uploady/internal/manage"
	"github.com/November-Zulu/uploady/internal/redact"
	"github.com/November-Zulu/uploady/internal/remote"
)

// NewLogger builds the structured logger described by the configuration.
// Every string attribute passes through the credential scrubber.
func NewLogger(cfg *config.Config, w io.Writer) *slog.Logger {
	var level slog.Level
	switch cfg.Service.LogLevel {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			switch a.Value.Kind() {
			case slog.KindString:
				a.Value = slog.StringValue(redact.String(a.Value.String()))
			case slog.KindAny:
				if err, ok := a.Value.Any().(error); ok {
					a.Value = slog.StringValue(redact.String(err.Error()))
				}
			}
			return a
		},
	}
	if cfg.Service.LogFormat == "json" {
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}

// InitRemote configures the embedded rclone library from the configuration.
func InitRemote(cfg *config.Config, log *slog.Logger) error {
	return initRemote(cfg, log, false)
}

// InspectRemote is InitRemote for commands that only look: it never
// creates the key of the saved connections or rewrites their file.
func InspectRemote(cfg *config.Config, log *slog.Logger) error {
	return initRemote(cfg, log, true)
}

// KeyStore, if set, replaces the Keychain as the place the key of the saved
// connections is kept. Tests set it.
var KeyStore keystore.Store

// KeychainService is the name of the Keychain item holding the key of the
// saved connections. Its account is the path of the connections file, so
// that separate installations have separate keys.
const KeychainService = "Uploady"

func initRemote(cfg *config.Config, log *slog.Logger, readOnly bool) error {
	options := map[string]string{}
	for key, value := range cfg.Rclone.Options {
		options[key] = fmt.Sprint(value)
	}
	var store keystore.Store
	if cfg.Rclone.Keychain {
		store = KeyStore
		if store == nil {
			store = keystore.Keychain(KeychainService, cfg.Rclone.Config)
		}
	}
	return remote.Init(remote.Options{
		ConfigFile: cfg.Rclone.Config,
		BwLimit:    cfg.Rclone.BwLimit,
		Options:    options,
		Logger:     log,
		KeyStore:   store,
		ReadOnly:   readOnly,
	})
}

// JournalPath returns the location of the transfer journal.
func JournalPath(cfg *config.Config) string {
	return filepath.Join(cfg.Service.StateDir, "journal.db")
}

// ErrRestart is returned by Run when a restart was requested through the
// API. The process exits and the service manager (launchd) starts
// it again.
var ErrRestart = errors.New("restart requested")

// RunOptions modify how the service runs.
type RunOptions struct {
	// Once makes the service process what is in the inboxes and exit
	// instead of running until it is stopped.
	Once bool
}

// Run runs the service until ctx is done or, with Once, until the inboxes
// are drained.
func Run(ctx context.Context, cfg *config.Config, log *slog.Logger, opts RunOptions) error {
	if err := os.MkdirAll(cfg.Service.StateDir, 0o700); err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	if err := InitRemote(cfg, log); err != nil {
		return err
	}
	j, err := journal.Open(JournalPath(cfg), cfg.Service.HistoryLimit)
	if err != nil {
		return err
	}
	defer j.Close()

	if opts.Once {
		// A one-shot run settles and drains what is there; it does not
		// need to be told about changes.
		for i := range cfg.Inboxes {
			cfg.Inboxes[i].Watch = false
		}
	}
	for _, in := range cfg.Inboxes {
		if in.Verify == config.VerifySize {
			log.Warn("verify = \"size\" cannot detect corrupted uploads; sources are deleted on the strength of a size comparison only", "inbox", in.Name)
		}
	}

	eng := engine.New(cfg, j, log)
	log.Info("uploady starting", "version", engine.Version, "config", cfg.Path, "state_dir", cfg.Service.StateDir,
		"rclone_config", remote.ConfigFilePath(), "inboxes", len(cfg.Inboxes), "max_transfers", cfg.Service.MaxTransfers)

	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	var restart atomic.Bool
	if !opts.Once {
		// The manager changes the configuration file in place, so it needs
		// the text it was parsed from.
		text := ""
		if cfg.Path != "" {
			data, err := os.ReadFile(cfg.Path)
			if err != nil {
				return err
			}
			text = string(data)
		}
		onRestart := func() {
			log.Info("restart requested through the API")
			restart.Store(true)
			stop()
		}
		manager := manage.New(cfg, text, eng, log)
		manager.OnRestart = onRestart
		server, err := api.Start(eng, manager, cfg.Service.StatusSocket, cfg.Service.StatusListen, log)
		if err != nil {
			return err
		}
		defer server.Close()
	}

	done := make(chan error, 1)
	go func() { done <- eng.Run(runCtx) }()

	var result error
	if opts.Once {
		result = eng.WaitIdle(ctx)
		if errors.Is(result, context.Canceled) {
			result = nil
		}
		stop()
	}
	err = <-done
	log.Info("uploady stopped")
	if restart.Load() && result == nil && err == nil {
		return ErrRestart
	}
	return errors.Join(result, err)
}

// WithSignals returns a context that is cancelled by SIGINT or SIGTERM. A
// second signal calls abort, to stop without waiting for transfers in
// flight.
func WithSignals(parent context.Context, log *slog.Logger) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		defer signal.Stop(ch)
		select {
		case sig := <-ch:
			log.Info("signal received, shutting down; transfers in flight are given time to finish", "signal", sig.String())
			cancel()
		case <-ctx.Done():
			return
		}
		<-ch
		log.Warn("second signal received, exiting immediately")
		os.Exit(1)
	}()
	return ctx, cancel
}

// Problem is something Validate found.
type Problem struct {
	Inbox   string
	Message string
	// Warning marks findings that do not prevent the service from running.
	Warning bool
}

func (p Problem) String() string {
	kind := "error"
	if p.Warning {
		kind = "warning"
	}
	if p.Inbox != "" {
		return fmt.Sprintf("%s: inbox %s: %s", kind, p.Inbox, p.Message)
	}
	return fmt.Sprintf("%s: %s", kind, p.Message)
}

// Validate checks everything about a configuration that can be checked
// without changing anything: that the source directories exist and can be
// read and written, and that the destinations refer to remotes that exist
// in the rclone configuration. With probe set it also contacts every
// destination.
func Validate(ctx context.Context, cfg *config.Config, log *slog.Logger, probe bool) []Problem {
	var problems []Problem
	add := func(inbox string, warning bool, format string, args ...any) {
		problems = append(problems, Problem{Inbox: inbox, Warning: warning, Message: redact.String(fmt.Sprintf(format, args...))})
	}
	if err := InspectRemote(cfg, log); err != nil {
		add("", false, "%v", err)
		return problems
	}
	if problem := remote.ConnectionsProblem(); problem != "" {
		add("", false, "%s", problem)
	}
	if path := remote.ConfigFilePath(); path != "" {
		if fi, err := os.Stat(path); err != nil {
			add("", true, "rclone configuration %s cannot be read: %v", path, err)
		} else if fi.Mode().Perm()&0o077 != 0 {
			add("", true, "rclone configuration %s is readable by other users (mode %04o); it holds credentials, consider chmod 600", path, fi.Mode().Perm())
		}
	}
	if cfg.Path != "" {
		if fi, err := os.Stat(cfg.Path); err == nil && fi.Mode().Perm()&0o022 != 0 {
			add("", true, "configuration %s is writable by other users (mode %04o)", cfg.Path, fi.Mode().Perm())
		}
	}
	for _, in := range cfg.Inboxes {
		fi, err := os.Stat(in.Source)
		switch {
		case err != nil:
			add(in.Name, false, "source directory: %v", err)
		case !fi.IsDir():
			add(in.Name, false, "source %s is not a directory", in.Source)
		default:
			if err := unix.Access(in.Source, unix.R_OK|unix.W_OK|unix.X_OK); err != nil {
				add(in.Name, false, "source directory %s must be readable and writable (files are removed from it after delivery): %v", in.Source, err)
			}
		}
		if err := remote.CheckSpec(in.Destination); err != nil {
			add(in.Name, false, "destination %s: %v (rclone configuration: %s)", redact.Remote(in.Destination), err, remote.ConfigFilePath())
			continue
		}
		if in.Verify == config.VerifySize {
			add(in.Name, true, "verify = \"size\" cannot detect corrupted uploads")
		}
		if config.IsLocalDestination(in.Destination) {
			switch fi, err := os.Stat(in.Destination); {
			case err != nil:
				add(in.Name, false, "local destination directory must exist (it is never created automatically, so that an unmounted volume is not mistaken for an empty destination): %v", err)
			case !fi.IsDir():
				add(in.Name, false, "local destination %s is not a directory", in.Destination)
			default:
				if parent, err := os.Stat(filepath.Dir(in.Destination)); err == nil && fsid.FromFileInfo(parent).Dev != fsid.FromFileInfo(fi).Dev {
					add(in.Name, true, "local destination %s is a mount point: if the volume is not mounted, files would be delivered to the disk underneath. Use a directory inside the volume instead", in.Destination)
				}
			}
		}
		if strings.HasPrefix(in.Destination, ":") && strings.Contains(in.Destination, ",") {
			add(in.Name, true, "the destination is a connection string with inline parameters; keep credentials in the rclone configuration instead")
		}
		if probe {
			dest, err := remote.Open(ctx, in.Destination)
			if err == nil {
				err = dest.Probe(ctx)
			}
			if err != nil {
				add(in.Name, false, "destination %s is not reachable: %v", redact.Remote(in.Destination), err)
			}
		}
	}
	return problems
}
