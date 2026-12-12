// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package manage changes the configuration of a running service: it adds,
// alters and removes inboxes and settings, writes the change to the
// configuration file, and applies it to the engine without a restart.
//
// The configuration file stays the single source of truth and stays
// hand-editable: changes are made to its text in place (see package
// tomledit), so comments and layout survive. Every change is validated by
// parsing the edited text with the real configuration parser before it is
// written; text that does not parse to what was intended is never written.
package manage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
	"golang.org/x/sys/unix"

	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/engine"
	"github.com/November-Zulu/uploady/internal/fsid"
	"github.com/November-Zulu/uploady/internal/redact"
	"github.com/November-Zulu/uploady/internal/remote"
	"github.com/November-Zulu/uploady/internal/tomledit"
)

// Manager owns the configuration of a running service.
type Manager struct {
	eng *engine.Engine
	log *slog.Logger

	// OnRestart, if set before the manager is used, restarts the service.
	OnRestart func()

	mu   sync.Mutex
	path string // configuration file; empty if the configuration is not persisted
	text string
	cfg  *config.Config
}

// New returns a manager for the engine running cfg. text is the content of
// the configuration file cfg was parsed from.
func New(cfg *config.Config, text string, eng *engine.Engine, log *slog.Logger) *Manager {
	return &Manager{eng: eng, log: log, path: cfg.Path, text: text, cfg: cfg}
}

// Error is a problem with a request, as opposed to a failure of the
// service. Its Problems are meant to be shown to the user.
type Error struct {
	Problems []string
	// NotFound is set when the request addressed something that does not
	// exist; Conflict when it clashes with the current state.
	NotFound bool
	Conflict bool
}

func (e *Error) Error() string { return strings.Join(e.Problems, "; ") }

func invalid(format string, args ...any) *Error {
	return &Error{Problems: []string{redact.String(fmt.Sprintf(format, args...))}}
}

func notFound(format string, args ...any) *Error {
	return &Error{Problems: []string{fmt.Sprintf(format, args...)}, NotFound: true}
}

// Pair is an inbox as seen through the API: a source folder, a destination
// and how files get from one to the other.
type Pair struct {
	Name        string `json:"name"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Paused      bool   `json:"paused"`
	// Settings are the settings in effect, the inherited ones included.
	Settings map[string]any `json:"settings"`
	// Overrides names the settings this pair sets itself instead of
	// inheriting them from the defaults.
	Overrides []string `json:"overrides"`
	// Status is absent in the answer to a dry run.
	Status *engine.InboxStatus `json:"status,omitempty"`
}

// PairRequest describes a pair to create.
type PairRequest struct {
	// Name identifies the pair. Left empty, one is derived from the source
	// folder.
	Name        string `json:"name"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Paused      bool   `json:"paused"`
	// Settings override the defaults for this pair.
	Settings map[string]any `json:"settings"`
	// DryRun checks the request and reports what the pair would start with,
	// without creating it.
	DryRun bool `json:"dry_run"`
}

// PairPatch describes changes to a pair. Absent fields stay as they are.
type PairPatch struct {
	Destination *string `json:"destination"`
	Paused      *bool   `json:"paused"`
	// Settings sets overrides; a null value removes an override, so that
	// the default applies again.
	Settings map[string]any `json:"settings"`
}

// Preview says what a pair would start with.
type Preview struct {
	// Files and Bytes count what is in the source folder now and would be
	// uploaded and then removed from it.
	Files          int      `json:"files"`
	Bytes          int64    `json:"bytes"`
	Excluded       int      `json:"excluded"`
	SkippedSpecial int      `json:"skipped_special"`
	Examples       []string `json:"examples,omitempty"`
	// DestinationReachable is false if the destination could not be
	// reached just now; DestinationError says why.
	DestinationReachable bool   `json:"destination_reachable"`
	DestinationError     string `json:"destination_error,omitempty"`
}

// PairResult is the answer to creating a pair.
type PairResult struct {
	Pair     Pair     `json:"pair"`
	Created  bool     `json:"created"`
	Warnings []string `json:"warnings,omitempty"`
	Preview  *Preview `json:"preview,omitempty"`
}

// settingKeys are the names of the per-pair settings, from the TOML tags of
// config.Settings.
var settingKeys = func() map[string]bool {
	keys := map[string]bool{}
	t := reflect.TypeOf(config.Settings{})
	for i := range t.NumField() {
		keys[t.Field(i).Tag.Get("toml")] = true
	}
	return keys
}()

// SettingKeys returns the names of the per-pair settings.
func SettingKeys() []string {
	keys := make([]string, 0, len(settingKeys))
	for key := range settingKeys {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// settingsMap renders settings the way they are written in the file.
func settingsMap(s config.Settings) map[string]any {
	out := map[string]any{}
	v := reflect.ValueOf(s)
	for i := range v.NumField() {
		key := v.Type().Field(i).Tag.Get("toml")
		switch value := v.Field(i).Interface().(type) {
		case config.Duration:
			out[key] = value.D().String()
		case []string:
			if value == nil {
				value = []string{}
			}
			out[key] = value
		default:
			out[key] = value
		}
	}
	return out
}

// tomlValue renders a JSON value as TOML text for the setting key.
func tomlValue(key string, value any) (string, error) {
	switch v := value.(type) {
	case string:
		return tomledit.String(v), nil
	case bool:
		return tomledit.Bool(v), nil
	case float64:
		if v != float64(int64(v)) {
			return "", fmt.Errorf("%s: must be a whole number", key)
		}
		return tomledit.Int(int64(v)), nil
	case int:
		return tomledit.Int(int64(v)), nil
	case []string:
		return tomledit.Strings(v), nil
	case []any:
		list := make([]string, len(v))
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return "", fmt.Errorf("%s: must be a list of strings", key)
			}
			list[i] = s
		}
		return tomledit.Strings(list), nil
	default:
		return "", fmt.Errorf("%s: unsupported value", key)
	}
}

// rawInboxes decodes the inbox tables of the text generically, to see which
// keys each sets itself.
func rawInboxes(text string) []map[string]any {
	var raw struct {
		Inbox []map[string]any `toml:"inbox"`
	}
	_, _ = toml.Decode(text, &raw)
	return raw.Inbox
}

func (m *Manager) pair(index int, withStatus bool) Pair {
	in := m.cfg.Inboxes[index]
	p := Pair{
		Name:        in.Name,
		Source:      in.Source,
		Destination: redact.Remote(in.Destination),
		Paused:      in.Paused,
		Settings:    settingsMap(in.Settings),
		Overrides:   []string{},
	}
	if raw := rawInboxes(m.text); index < len(raw) {
		for key := range raw[index] {
			if settingKeys[key] {
				p.Overrides = append(p.Overrides, key)
			}
		}
		sort.Strings(p.Overrides)
	}
	if withStatus {
		for _, is := range m.eng.Status().Inboxes {
			if is.Name == in.Name {
				p.Status = &is
			}
		}
	}
	return p
}

func (m *Manager) index(name string) (int, bool) {
	for i, in := range m.cfg.Inboxes {
		if in.Name == name {
			return i, true
		}
	}
	return 0, false
}

// Pairs lists the configured pairs with their status.
func (m *Manager) Pairs() []Pair {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Pair, len(m.cfg.Inboxes))
	for i := range m.cfg.Inboxes {
		out[i] = m.pair(i, true)
	}
	return out
}

// Pair returns one pair.
func (m *Manager) Pair(name string) (Pair, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i, ok := m.index(name)
	if !ok {
		return Pair{}, notFound("no pair called %q", name)
	}
	return m.pair(i, true), nil
}

var nameCleaner = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// deriveName makes a pair name out of a folder name that is not taken yet.
func (m *Manager) deriveName(source string) string {
	base := strings.Trim(nameCleaner.ReplaceAllString(filepath.Base(source), "-"), "-._")
	if base == "" {
		base = "pair"
	}
	if len(base) > 48 {
		base = base[:48]
	}
	name := base
	for n := 2; ; n++ {
		if _, taken := m.index(name); !taken {
			return name
		}
		name = fmt.Sprintf("%s-%d", base, n)
	}
}

// parse validates edited configuration text.
func (m *Manager) parse(text string) (*config.Config, error) {
	cfg, err := config.Parse(text)
	if err != nil {
		problems := strings.Split(err.Error(), "\n")
		for i := range problems {
			problems[i] = redact.String(problems[i])
		}
		return nil, &Error{Problems: problems}
	}
	cfg.Path = m.path
	return cfg, nil
}

// checkPair checks what the configuration parser cannot: the directories
// and the connection of a pair, as they are right now.
func checkPair(in config.Inbox) (problems, warnings []string) {
	fi, err := os.Stat(in.Source)
	switch {
	case err != nil:
		problems = append(problems, fmt.Sprintf("the source folder cannot be used: %v", err))
	case !fi.IsDir():
		problems = append(problems, fmt.Sprintf("the source %s is not a folder", in.Source))
	default:
		if err := unix.Access(in.Source, unix.R_OK|unix.W_OK|unix.X_OK); err != nil {
			problems = append(problems, fmt.Sprintf("uploady cannot read and write the source folder %s (files are removed from it after delivery): %v", in.Source, err))
		}
	}
	if config.IsLocalDestination(in.Destination) {
		switch fi, err := os.Stat(in.Destination); {
		case err != nil:
			problems = append(problems, fmt.Sprintf("the destination folder must exist: %v", err))
		case !fi.IsDir():
			problems = append(problems, fmt.Sprintf("the destination %s is not a folder", in.Destination))
		default:
			if parent, err := os.Stat(filepath.Dir(in.Destination)); err == nil && fsid.FromFileInfo(parent).Dev != fsid.FromFileInfo(fi).Dev {
				warnings = append(warnings, fmt.Sprintf("the destination %s is the top of a mounted volume: if the volume is not mounted, files would be delivered to the disk underneath. A folder inside the volume is safer", in.Destination))
			}
		}
	} else if err := remote.CheckSpec(in.Destination); err != nil {
		problems = append(problems, fmt.Sprintf("the destination %s cannot be used: %v", redact.Remote(in.Destination), err))
	}
	if in.Verify == config.VerifySize {
		warnings = append(warnings, `verify = "size" compares size and timestamp only and cannot detect a corrupted upload`)
	}
	return problems, warnings
}

// AddPair creates a pair, or with DryRun checks the request and reports
// what the pair would start with.
func (m *Manager) AddPair(ctx context.Context, req PairRequest) (*PairResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if strings.TrimSpace(req.Source) == "" || strings.TrimSpace(req.Destination) == "" {
		return nil, invalid("source and destination are required")
	}
	name := req.Name
	if name == "" {
		name = m.deriveName(req.Source)
	} else if _, taken := m.index(name); taken {
		return nil, &Error{Problems: []string{fmt.Sprintf("a pair called %q already exists", name)}, Conflict: true}
	}

	body := []string{
		"name = " + tomledit.String(name),
		"source = " + tomledit.String(req.Source),
		"destination = " + tomledit.String(req.Destination),
	}
	if req.Paused {
		body = append(body, "paused = true")
	}
	keys := make([]string, 0, len(req.Settings))
	for key := range req.Settings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !settingKeys[key] {
			return nil, invalid("unknown setting %q (known: %s)", key, strings.Join(SettingKeys(), ", "))
		}
		value, err := tomlValue(key, req.Settings[key])
		if err != nil {
			return nil, invalid("%v", err)
		}
		body = append(body, key+" = "+value)
	}

	text := tomledit.Append(m.text, "inbox", body)
	cfg, err := m.parse(text)
	if err != nil {
		return nil, err
	}
	index := len(cfg.Inboxes) - 1
	if index < 0 || cfg.Inboxes[index].Name != name {
		return nil, errors.New("the configuration file could not be edited automatically; add the pair by hand")
	}
	in := cfg.Inboxes[index]
	problems, warnings := checkPair(in)
	if len(problems) > 0 {
		return nil, &Error{Problems: problems}
	}

	result := &PairResult{Warnings: warnings}
	if req.DryRun {
		result.Preview = preview(ctx, in, m.log)
		// Describe the pair as it would be, from the edited text.
		probe := &Manager{eng: m.eng, log: m.log, text: text, cfg: cfg}
		result.Pair = probe.pair(index, false)
		return result, nil
	}

	if err := m.write(text); err != nil {
		return nil, err
	}
	m.text, m.cfg = text, cfg
	if err := m.eng.AddInbox(in); err != nil {
		return nil, err
	}
	m.log.Info("pair added", "inbox", name, "source", in.Source, "destination", redact.Remote(in.Destination), "paused", in.Paused)
	result.Pair = m.pair(index, true)
	result.Created = true
	return result, nil
}

// preview counts what is in the source of a pair and probes its
// destination.
func preview(ctx context.Context, in config.Inbox, log *slog.Logger) *Preview {
	pv := &Preview{}
	if plan, err := engine.DryRun(ctx, in, true, log); err == nil {
		pv.Files, pv.Bytes = len(plan.Items), plan.Bytes
		pv.Excluded, pv.SkippedSpecial = plan.Excluded, plan.SkippedSpecial
		for i := 0; i < len(plan.Items) && i < 20; i++ {
			pv.Examples = append(pv.Examples, plan.Items[i].File)
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	dest, err := remote.Open(probeCtx, in.Destination)
	if err == nil {
		err = dest.Probe(probeCtx)
	}
	if err != nil {
		pv.DestinationError = redact.String(err.Error())
	} else {
		pv.DestinationReachable = true
	}
	return pv
}

// UpdatePair changes a pair.
func (m *Manager) UpdatePair(ctx context.Context, name string, patch PairPatch) (*PairResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	index, ok := m.index(name)
	if !ok {
		return nil, notFound("no pair called %q", name)
	}
	table := tomledit.Element("inbox", index)
	text := m.text
	var err error
	set := func(key, value string) {
		if err == nil {
			text, err = tomledit.Set(text, table, key, value)
		}
	}
	if patch.Destination != nil {
		if strings.TrimSpace(*patch.Destination) == "" {
			return nil, invalid("the destination must not be empty")
		}
		set("destination", tomledit.String(*patch.Destination))
	}
	if patch.Paused != nil {
		if *patch.Paused {
			set("paused", "true")
		} else if err == nil {
			text, err = tomledit.Unset(text, table, "paused")
		}
	}
	for key, value := range patch.Settings {
		if !settingKeys[key] {
			return nil, invalid("unknown setting %q (known: %s)", key, strings.Join(SettingKeys(), ", "))
		}
		if value == nil {
			if err == nil {
				text, err = tomledit.Unset(text, table, key)
			}
			continue
		}
		encoded, encErr := tomlValue(key, value)
		if encErr != nil {
			return nil, invalid("%v", encErr)
		}
		set(key, encoded)
	}
	if err != nil {
		return nil, fmt.Errorf("editing the configuration: %w", err)
	}
	cfg, err := m.parse(text)
	if err != nil {
		return nil, err
	}
	if index >= len(cfg.Inboxes) || cfg.Inboxes[index].Name != name {
		return nil, errors.New("the configuration file could not be edited automatically; change the pair by hand")
	}
	before, after := m.cfg.Inboxes[index], cfg.Inboxes[index]
	result := &PairResult{}
	if patch.Destination != nil || patch.Settings != nil {
		problems, warnings := checkPair(after)
		if len(problems) > 0 {
			return nil, &Error{Problems: problems}
		}
		result.Warnings = warnings
	}
	if err := m.write(text); err != nil {
		return nil, err
	}
	m.text, m.cfg = text, cfg

	// Apply: a change of nothing but the pause does not need a restart of
	// the pair.
	pausedOnly := before
	pausedOnly.Paused = after.Paused
	switch {
	case reflect.DeepEqual(before, after):
	case reflect.DeepEqual(pausedOnly, after):
		err = m.eng.SetPaused(name, after.Paused)
	default:
		err = m.eng.UpdateInbox(ctx, after)
	}
	if err != nil {
		return nil, err
	}
	m.log.Info("pair changed", "inbox", name)
	result.Pair = m.pair(index, true)
	return result, nil
}

// RemovePair stops a pair and removes it from the configuration. Transfers
// in flight finish first. Files still in the source folder stay there.
func (m *Manager) RemovePair(ctx context.Context, name string) (*engine.Removal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	index, ok := m.index(name)
	if !ok {
		return nil, notFound("no pair called %q", name)
	}
	text, err := tomledit.Remove(m.text, tomledit.Element("inbox", index))
	if err != nil {
		return nil, fmt.Errorf("editing the configuration: %w", err)
	}
	cfg, err := m.parse(text)
	if err != nil {
		return nil, err
	}
	for _, in := range cfg.Inboxes {
		if in.Name == name {
			return nil, errors.New("the configuration file could not be edited automatically; remove the pair by hand")
		}
	}
	if len(cfg.Inboxes) != len(m.cfg.Inboxes)-1 {
		return nil, errors.New("the configuration file could not be edited automatically; remove the pair by hand")
	}
	// Stop it first: if that fails, nothing has been written.
	removal, err := m.eng.RemoveInbox(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := m.write(text); err != nil {
		return removal, fmt.Errorf("the pair was stopped, but %w; it will be back after a restart", err)
	}
	m.text, m.cfg = text, cfg
	m.log.Info("pair removed", "inbox", name)
	return removal, nil
}

// SetPaused pauses or resumes one pair, or all if name is empty, and
// records it in the configuration so that it survives a restart.
func (m *Manager) SetPaused(ctx context.Context, name string, paused bool) error {
	if name != "" {
		_, err := m.UpdatePair(ctx, name, PairPatch{Paused: &paused})
		return err
	}
	m.mu.Lock()
	names := make([]string, len(m.cfg.Inboxes))
	for i, in := range m.cfg.Inboxes {
		names[i] = in.Name
	}
	m.mu.Unlock()
	for _, each := range names {
		if _, err := m.UpdatePair(ctx, each, PairPatch{Paused: &paused}); err != nil {
			return err
		}
	}
	return nil
}

// Settings are the service-wide settings that can be read and changed
// through the API.
type Settings struct {
	MaxTransfers int    `json:"max_transfers"`
	BwLimit      string `json:"bwlimit"`
	// Defaults are the settings pairs inherit.
	Defaults map[string]any `json:"defaults"`

	// Read-only information.
	ConfigFile   string `json:"config_file"`
	StateDir     string `json:"state_dir"`
	RcloneConfig string `json:"rclone_config"`
	// ConnectionsEncrypted says whether the saved connections are
	// encrypted at rest; ConnectionsProblem why they cannot be used, if
	// they cannot be decrypted.
	ConnectionsEncrypted bool   `json:"connections_encrypted"`
	ConnectionsProblem   string `json:"connections_problem,omitempty"`
	Backends             string `json:"backends"`
	Version              string `json:"version"`
}

// SettingsPatch changes service-wide settings. Absent fields stay as they
// are.
type SettingsPatch struct {
	MaxTransfers *int    `json:"max_transfers"`
	BwLimit      *string `json:"bwlimit"`
	// Defaults sets defaults; a null value restores the built-in default.
	Defaults map[string]any `json:"defaults"`
}

// SettingsResult is the answer to changing settings.
type SettingsResult struct {
	Settings Settings `json:"settings"`
	// RestartRequired lists changes that only take effect when the service
	// is restarted.
	RestartRequired []string `json:"restart_required,omitempty"`
}

func (m *Manager) settings() Settings {
	return Settings{
		MaxTransfers:         m.cfg.Service.MaxTransfers,
		BwLimit:              m.cfg.Rclone.BwLimit,
		Defaults:             settingsMap(m.cfg.Defaults),
		ConfigFile:           m.path,
		StateDir:             m.cfg.Service.StateDir,
		RcloneConfig:         m.cfg.Rclone.Config,
		ConnectionsEncrypted: remote.ConnectionsEncrypted(),
		ConnectionsProblem:   remote.ConnectionsProblem(),
		Backends:             remote.Backends,
		Version:              engine.Version,
	}
}

// Settings returns the service-wide settings.
func (m *Manager) Settings() Settings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings()
}

// UpdateSettings changes service-wide settings and applies them.
func (m *Manager) UpdateSettings(ctx context.Context, patch SettingsPatch) (*SettingsResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	text := m.text
	var err error
	if patch.MaxTransfers != nil {
		text, err = tomledit.Set(text, tomledit.Plain("service"), "max_transfers", tomledit.Int(int64(*patch.MaxTransfers)))
		if err != nil {
			return nil, err
		}
	}
	if patch.BwLimit != nil {
		if *patch.BwLimit == "" {
			text, err = tomledit.Unset(text, tomledit.Plain("rclone"), "bwlimit")
		} else {
			if err := remote.CheckBwLimit(*patch.BwLimit); err != nil {
				return nil, invalid("bwlimit: %v", err)
			}
			text, err = tomledit.Set(text, tomledit.Plain("rclone"), "bwlimit", tomledit.String(*patch.BwLimit))
		}
		if err != nil {
			return nil, err
		}
	}
	for key, value := range patch.Defaults {
		if !settingKeys[key] {
			return nil, invalid("unknown setting %q (known: %s)", key, strings.Join(SettingKeys(), ", "))
		}
		if value == nil {
			text, err = tomledit.Unset(text, tomledit.Plain("defaults"), key)
		} else {
			var encoded string
			if encoded, err = tomlValue(key, value); err != nil {
				return nil, invalid("%v", err)
			}
			text, err = tomledit.Set(text, tomledit.Plain("defaults"), key, encoded)
		}
		if err != nil {
			return nil, err
		}
	}
	cfg, err := m.parse(text)
	if err != nil {
		return nil, err
	}
	if len(cfg.Inboxes) != len(m.cfg.Inboxes) {
		return nil, errors.New("the configuration file could not be edited automatically; change the settings by hand")
	}
	if err := m.write(text); err != nil {
		return nil, err
	}
	old := m.cfg
	m.text, m.cfg = text, cfg

	result := &SettingsResult{}
	if cfg.Service.MaxTransfers != old.Service.MaxTransfers {
		m.eng.SetMaxTransfers(cfg.Service.MaxTransfers)
	}
	if cfg.Rclone.BwLimit != old.Rclone.BwLimit {
		if live, err := remote.SetBwLimit(cfg.Rclone.BwLimit); err != nil {
			return nil, err
		} else if !live {
			result.RestartRequired = append(result.RestartRequired, "bwlimit (a timetable takes effect at the next start)")
		}
	}
	// Pairs whose effective settings changed are restarted with them.
	for i, in := range cfg.Inboxes {
		if !reflect.DeepEqual(in, old.Inboxes[i]) {
			if err := m.eng.UpdateInbox(ctx, in); err != nil {
				return nil, err
			}
		}
	}
	m.log.Info("settings changed")
	result.Settings = m.settings()
	return result, nil
}

// PairsUsing returns the names of the pairs whose destination is on the
// connection called name.
func (m *Manager) PairsUsing(connection string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, in := range m.cfg.Inboxes {
		if !config.IsLocalDestination(in.Destination) && strings.HasPrefix(in.Destination, connection+":") {
			out = append(out, in.Name)
		}
	}
	return out
}

// write stores the configuration text atomically, keeping the previous
// version as a backup next to it.
func (m *Manager) write(text string) error {
	if m.path == "" {
		return nil
	}
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(m.path); err == nil {
		mode = fi.Mode().Perm()
		if previous, err := os.ReadFile(m.path); err == nil {
			_ = os.WriteFile(m.path+".bak", previous, mode)
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(m.path), ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("the configuration could not be written: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(text); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), mode)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), m.path)
	}
	if err != nil {
		return fmt.Errorf("the configuration could not be written: %w", err)
	}
	return nil
}
