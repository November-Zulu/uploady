// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package config loads and validates the uploady configuration file.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Duration is a time.Duration that is written as a string such as "10s" or
// "5m" in the configuration file.
type Duration time.Duration

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(text []byte) error {
	v, err := time.ParseDuration(string(text))
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// MarshalText implements encoding.TextMarshaler.
func (d Duration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// Verification modes.
const (
	// VerifyStrict requires a matching checksum reported by the destination
	// and falls back to downloading and comparing the delivered object when
	// the destination cannot provide one.
	VerifyStrict = "strict"
	// VerifyDownload always downloads the delivered object and compares it.
	VerifyDownload = "download"
	// VerifySample is a spot check: size, modification time and the
	// content of the start, the end and a few random blocks of the object
	// (all of it for small files). For destinations without checksums it
	// costs a few megabytes per file instead of a full download, and does
	// not notice a difference confined to the parts that were not sampled.
	VerifySample = "sample"
	// VerifySize compares size and modification time only. It cannot
	// detect corruption and has to be chosen explicitly.
	VerifySize = "size"
)

// Source recheck modes.
const (
	// RecheckRehash reads the source again before it is deleted and
	// requires its content hash to be unchanged.
	RecheckRehash = "rehash"
	// RecheckFingerprint requires the file identity, size, modification
	// time and inode change time to be unchanged.
	RecheckFingerprint = "fingerprint"
)

// Destination collision policies.
const (
	// ConflictRename delivers the file under a deterministic alternative
	// name when a different file of the same name exists at the destination.
	ConflictRename = "rename"
	// ConflictHold keeps the file in the inbox and reports an error.
	ConflictHold = "hold"
)

// Config is the complete service configuration.
type Config struct {
	Service  Service  `toml:"service"`
	Rclone   Rclone   `toml:"rclone"`
	Defaults Settings `toml:"defaults"`
	Inboxes  []Inbox  `toml:"-"`

	// Path is the file the configuration was loaded from.
	Path string `toml:"-"`
}

// Service holds process wide settings.
type Service struct {
	// StateDir holds the transfer journal and the status socket.
	StateDir string `toml:"state_dir"`
	// LogLevel is one of debug, info, warn, error.
	LogLevel string `toml:"log_level"`
	// LogFormat is json or text.
	LogFormat string `toml:"log_format"`
	// MaxTransfers limits the number of files processed concurrently across
	// all inboxes.
	MaxTransfers int `toml:"max_transfers"`
	// StatusSocket is the path of the unix socket serving the status API.
	// "off" disables it. Defaults to <state_dir>/uploady.sock.
	StatusSocket string `toml:"status_socket"`
	// StatusListen optionally serves the status API on a loopback TCP
	// address such as "127.0.0.1:7878".
	StatusListen string `toml:"status_listen"`
	// ShutdownGrace is how long running transfers may continue after a
	// termination signal before they are aborted.
	ShutdownGrace Duration `toml:"shutdown_grace"`
	// HistoryLimit is the number of completed transfers kept in the journal.
	HistoryLimit int `toml:"history_limit"`
}

// Rclone configures the embedded rclone library.
type Rclone struct {
	// Config is the path of the rclone configuration file holding the
	// remotes. Empty selects rclone's default location.
	Config string `toml:"config"`
	// BwLimit is a bandwidth limit or timetable in rclone's --bwlimit
	// syntax, for example "10M" or "08:00,512k 19:00,off".
	BwLimit string `toml:"bwlimit"`
	// Keychain encrypts the file given as Config, which holds the saved
	// connections with their passwords, with a key kept in the macOS
	// Keychain. It needs Config to be set: the file is then no longer
	// readable by the rclone program without that key.
	Keychain bool `toml:"keychain"`
	// Options sets selected rclone global options by their config name, for
	// example low_level_retries or timeout.
	Options map[string]any `toml:"options"`
}

// Settings are the per inbox tunables. Values in [defaults] apply to every
// inbox that does not override them.
type Settings struct {
	// Watch enables native filesystem notifications.
	Watch bool `toml:"watch"`
	// WatchDelay is the event aggregation delay.
	WatchDelay Duration `toml:"watch_delay"`
	// WatchTimeout is the maximum time continuously changing paths are held
	// back. Zero derives it from WatchDelay.
	WatchTimeout Duration `toml:"watch_timeout"`
	// RescanInterval is the period of the full reconciliation scan.
	RescanInterval Duration `toml:"rescan_interval"`
	// StableFor is how long a file must be completely unchanged before it
	// is considered ready for transfer.
	StableFor Duration `toml:"stable_for"`
	// Transfers limits concurrent transfers of this inbox.
	Transfers int `toml:"transfers"`
	// Verify selects how delivery is verified: strict, download, sample or
	// size.
	Verify string `toml:"verify"`
	// SourceRecheck selects how the source is rechecked before deletion:
	// rehash or fingerprint.
	SourceRecheck string `toml:"source_recheck"`
	// OnConflict selects the destination collision policy: rename or hold.
	OnConflict string `toml:"on_conflict"`
	// Exclude lists rclone filter patterns of files that are never
	// transferred.
	Exclude []string `toml:"exclude"`
	// DefaultExcludes adds the built in exclusions for temporary and
	// partial files.
	DefaultExcludes bool `toml:"default_excludes"`
	// RetryMin and RetryMax bound the exponential retry backoff.
	RetryMin Duration `toml:"retry_min"`
	RetryMax Duration `toml:"retry_max"`
	// ProbeInterval is the maximum interval between connectivity probes
	// while a destination is unreachable.
	ProbeInterval Duration `toml:"probe_interval"`
	// PruneEmptyDirs removes directories that became empty after their
	// files were delivered.
	PruneEmptyDirs bool `toml:"prune_empty_dirs"`
}

// Inbox maps a local source directory to a remote destination.
type Inbox struct {
	Name        string `toml:"name"`
	Source      string `toml:"source"`
	Destination string `toml:"destination"`
	// Paused keeps the inbox from starting transfers. Its files are still
	// found and counted.
	Paused bool `toml:"paused"`
	Settings
}

// DefaultExcludePatterns are the rclone filter patterns excluded when
// default_excludes is enabled. They cover the temporary names used by common
// tools while a file is still being written.
var DefaultExcludePatterns = []string{
	"*.partial",
	"*.part",
	"*.tmp",
	"*.temp",
	"*.crdownload",
	"*.download/**",
	"*.filepart",
	"*.swp",
	"*.swx",
	"*~",
	".~*",
	"~$*",
	".DS_Store",
	"._*",
	".Spotlight-V100/**",
	".Trashes/**",
	".fseventsd/**",
	".TemporaryItems/**",
	"Thumbs.db",
	"desktop.ini",
	".syncthing.*",
	".nfs*",
	".goutputstream-*",
	".rsync-partial/**",
	"lost+found/**",
}

// StateDirName is the name of the directory uploady keeps inside every inbox
// for its commit quarantine. It is always excluded.
const StateDirName = ".uploady"

// DefaultSettings returns the built in defaults.
func DefaultSettings() Settings {
	return Settings{
		Watch:           true,
		WatchDelay:      Duration(2 * time.Second),
		RescanInterval:  Duration(5 * time.Minute),
		StableFor:       Duration(10 * time.Second),
		Transfers:       2,
		Verify:          VerifyStrict,
		SourceRecheck:   RecheckRehash,
		OnConflict:      ConflictRename,
		DefaultExcludes: true,
		RetryMin:        Duration(5 * time.Second),
		RetryMax:        Duration(15 * time.Minute),
		ProbeInterval:   Duration(time.Minute),
		PruneEmptyDirs:  true,
	}
}

// Default returns a configuration holding only the built in defaults.
func Default() *Config {
	return &Config{
		Service: Service{
			LogLevel:      "info",
			LogFormat:     "text",
			MaxTransfers:  4,
			ShutdownGrace: Duration(30 * time.Second),
			HistoryLimit:  1000,
		},
		Defaults: DefaultSettings(),
	}
}

// rawConfig mirrors Config for decoding, deferring the inbox tables so that
// they can be decoded on top of the resolved defaults.
type rawConfig struct {
	Service  Service          `toml:"service"`
	Rclone   Rclone           `toml:"rclone"`
	Defaults Settings         `toml:"defaults"`
	Inboxes  []toml.Primitive `toml:"inbox"`
}

// Load reads, resolves and validates the configuration file at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg, err := Parse(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cfg.Path = path
	return cfg, nil
}

// Parse resolves and validates configuration text.
func Parse(text string) (*Config, error) {
	cfg := Default()
	raw := rawConfig{Service: cfg.Service, Rclone: cfg.Rclone, Defaults: cfg.Defaults}
	md, err := toml.Decode(text, &raw)
	if err != nil {
		return nil, err
	}
	cfg.Service, cfg.Rclone, cfg.Defaults = raw.Service, raw.Rclone, raw.Defaults
	for i, prim := range raw.Inboxes {
		inbox := Inbox{Settings: cfg.Defaults}
		// Give every inbox its own copy of the exclusion list.
		inbox.Exclude = append([]string(nil), cfg.Defaults.Exclude...)
		if err := md.PrimitiveDecode(prim, &inbox); err != nil {
			return nil, fmt.Errorf("inbox #%d: %w", i+1, err)
		}
		cfg.Inboxes = append(cfg.Inboxes, inbox)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, k := range undecoded {
			keys[i] = k.String()
		}
		sort.Strings(keys)
		return nil, fmt.Errorf("unknown configuration keys: %s", strings.Join(keys, ", "))
	}
	if err := cfg.resolve(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// resolve expands paths and fills derived defaults.
func (c *Config) resolve() error {
	var err error
	if c.Service.StateDir == "" {
		c.Service.StateDir, err = DefaultStateDir()
		if err != nil {
			return err
		}
	} else if c.Service.StateDir, err = expandPath(c.Service.StateDir); err != nil {
		return fmt.Errorf("service.state_dir: %w", err)
	}
	switch c.Service.StatusSocket {
	case "":
		c.Service.StatusSocket = filepath.Join(c.Service.StateDir, "uploady.sock")
	case "off":
	default:
		if c.Service.StatusSocket, err = expandPath(c.Service.StatusSocket); err != nil {
			return fmt.Errorf("service.status_socket: %w", err)
		}
	}
	if c.Rclone.Config != "" {
		if c.Rclone.Config, err = expandPath(c.Rclone.Config); err != nil {
			return fmt.Errorf("rclone.config: %w", err)
		}
	}
	for i := range c.Inboxes {
		in := &c.Inboxes[i]
		if in.Source != "" {
			if in.Source, err = expandPath(in.Source); err != nil {
				return fmt.Errorf("inbox %q: source: %w", in.Name, err)
			}
		}
		if IsLocalDestination(in.Destination) {
			if in.Destination, err = expandPath(in.Destination); err != nil {
				return fmt.Errorf("inbox %q: destination: %w", in.Name, err)
			}
		}
	}
	return nil
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Validate checks the configuration for errors that do not require touching
// the filesystem or the network.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	switch c.Service.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		add("service.log_level: must be one of debug, info, warn, error")
	}
	switch c.Service.LogFormat {
	case "json", "text":
	default:
		add("service.log_format: must be json or text")
	}
	if c.Service.MaxTransfers < 1 {
		add("service.max_transfers: must be at least 1")
	}
	if c.Service.ShutdownGrace < 0 {
		add("service.shutdown_grace: must not be negative")
	}
	if c.Service.HistoryLimit < 0 {
		add("service.history_limit: must not be negative")
	}
	if c.Service.StatusListen != "" {
		if err := checkLoopback(c.Service.StatusListen); err != nil {
			add("service.status_listen: %v", err)
		}
	}
	if c.Rclone.Keychain && runtime.GOOS != "darwin" {
		add("rclone.keychain: the Keychain is only available on macOS")
	}
	if c.Rclone.Keychain && c.Rclone.Config == "" {
		add("rclone.keychain: needs rclone.config to name the connections file to encrypt (a file of uploady's own, such as ~/.config/uploady/connections.conf)")
	}
	for key := range c.Rclone.Options {
		if _, ok := AllowedRcloneOptions[key]; !ok {
			add("rclone.options: %q is not a supported option (supported: %s)", key, strings.Join(allowedRcloneOptionNames(), ", "))
		}
	}
	// A configuration without any inbox is valid: the service then idles
	// until one is added through its API.

	names := map[string]bool{}
	for i := range c.Inboxes {
		in := &c.Inboxes[i]
		label := fmt.Sprintf("inbox %q", in.Name)
		if !nameRe.MatchString(in.Name) {
			label = fmt.Sprintf("inbox #%d", i+1)
			add("%s: name must be 1-64 characters of letters, digits, '.', '_' or '-'", label)
		} else if names[in.Name] {
			add("%s: duplicate name", label)
		}
		names[in.Name] = true

		if in.Source == "" {
			add("%s: source is required", label)
		} else if !filepath.IsAbs(in.Source) {
			add("%s: source must be an absolute path", label)
		}
		if in.Destination == "" {
			add("%s: destination is required", label)
		}
		for _, err := range in.Settings.validate() {
			add("%s: %v", label, err)
		}
		if in.Source != "" && pathContains(in.Source, c.Service.StateDir) {
			add("%s: service.state_dir must not be inside the source directory", label)
		}
		if in.Source != "" && IsLocalDestination(in.Destination) {
			if pathContains(in.Source, in.Destination) || pathContains(in.Destination, in.Source) {
				add("%s: source and local destination must not contain each other", label)
			}
		}
	}
	for i := range c.Inboxes {
		for j := range c.Inboxes {
			a, b := c.Inboxes[i], c.Inboxes[j]
			if i == j || a.Source == "" || b.Source == "" {
				continue
			}
			if i < j && a.Source == b.Source {
				add("inboxes %q and %q: share the same source directory", a.Name, b.Name)
			} else if a.Source != b.Source && pathContains(a.Source, b.Source) {
				add("inboxes %q and %q: source directories must not be nested", a.Name, b.Name)
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Settings) validate() []error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	switch s.Verify {
	case VerifyStrict, VerifyDownload, VerifySample, VerifySize:
	default:
		add("verify: must be one of strict, download, sample, size")
	}
	switch s.SourceRecheck {
	case RecheckRehash, RecheckFingerprint:
	default:
		add("source_recheck: must be rehash or fingerprint")
	}
	switch s.OnConflict {
	case ConflictRename, ConflictHold:
	default:
		add("on_conflict: must be rename or hold")
	}
	if s.Transfers < 1 {
		add("transfers: must be at least 1")
	}
	if s.StableFor < 0 {
		add("stable_for: must not be negative")
	}
	if s.WatchDelay.D() < 10*time.Millisecond {
		add("watch_delay: must be at least 10ms")
	}
	if s.WatchTimeout < 0 {
		add("watch_timeout: must not be negative")
	}
	if s.RescanInterval < 0 {
		add("rescan_interval: must not be negative")
	}
	if !s.Watch && s.RescanInterval == 0 {
		add("watch and rescan_interval: at least one must be enabled")
	}
	if s.RetryMin.D() < 100*time.Millisecond {
		add("retry_min: must be at least 100ms")
	}
	if s.RetryMax < s.RetryMin {
		add("retry_max: must not be smaller than retry_min")
	}
	if s.ProbeInterval.D() < time.Second {
		add("probe_interval: must be at least 1s")
	}
	for _, pattern := range s.Exclude {
		if strings.TrimSpace(pattern) == "" {
			add("exclude: patterns must not be empty")
		}
	}
	return errs
}

// AllowedRcloneOptions lists the rclone global options that may be set in
// [rclone.options]. Options that would weaken verification, change what is
// transferred or make rclone interactive are deliberately not available.
var AllowedRcloneOptions = map[string]struct{}{
	"low_level_retries":       {},
	"timeout":                 {},
	"contimeout":              {},
	"expect_continue_timeout": {},
	"multi_thread_streams":    {},
	"multi_thread_cutoff":     {},
	"multi_thread_chunk_size": {},
	"buffer_size":             {},
	"use_mmap":                {},
	"user_agent":              {},
	"ca_cert":                 {},
	"client_cert":             {},
	"client_key":              {},
	"tpslimit":                {},
	"tpslimit_burst":          {},
	"password_command":        {},
	"partial_suffix":          {},
	"disable_http2":           {},
	"max_connections":         {},
}

func allowedRcloneOptionNames() []string {
	names := make([]string, 0, len(AllowedRcloneOptions))
	for name := range AllowedRcloneOptions {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// IsLocalDestination reports whether the destination is a plain local path
// rather than an rclone remote.
func IsLocalDestination(dest string) bool {
	if dest == "" {
		return false
	}
	if strings.HasPrefix(dest, "/") || strings.HasPrefix(dest, "~") || strings.HasPrefix(dest, ".") {
		return true
	}
	return !strings.Contains(dest, ":")
}

// DefaultStateDir returns the platform specific default state directory.
func DefaultStateDir() (string, error) {
	if dir := os.Getenv("UPLOADY_STATE_DIR"); dir != "" {
		return expandPath(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine the home directory, set service.state_dir: %w", err)
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "uploady"), nil
	}
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" && filepath.IsAbs(dir) {
		return filepath.Join(dir, "uploady"), nil
	}
	return filepath.Join(home, ".local", "state", "uploady"), nil
}

// DefaultPath returns the configuration file used when none is given: the
// first existing of $UPLOADY_CONFIG, ~/.config/uploady/config.toml and
// /etc/uploady/config.toml.
func DefaultPath() string {
	if path := os.Getenv("UPLOADY_CONFIG"); path != "" {
		return path
	}
	var candidates []string
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".config", "uploady", "config.toml"))
	}
	candidates = append(candidates, "/etc/uploady/config.toml")
	for _, candidate := range candidates {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return candidates[0]
}

// expandPath expands a leading "~" and requires the result to be absolute.
// A service has no meaningful working directory, so relative paths are
// rejected rather than resolved against wherever it happened to be started.
func expandPath(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, strings.TrimPrefix(path, "~"))
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%q must be an absolute path (or start with ~/)", path)
	}
	return filepath.Clean(path), nil
}

// pathContains reports whether child is parent or lies below it.
func pathContains(parent, child string) bool {
	if parent == "" || child == "" {
		return false
	}
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
