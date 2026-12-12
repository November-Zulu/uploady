// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package manage

import (
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/November-Zulu/uploady/internal/engine"
	"github.com/November-Zulu/uploady/internal/remote"
)

// Kinds of attention items.
const (
	KindSource      = "source-unavailable"
	KindDestination = "destination-unreachable"
	KindHeld        = "held"
	KindFailing     = "failing"
	KindRescued     = "rescued"
	KindOrphan      = "orphan"
	KindUnreadable  = "unreadable"
	KindWatcher     = "watcher-failed"
	KindConnections = "connections-locked"
)

// Actions that can be taken on an attention item.
const (
	// ActionRetry retries the failed files of the pair now.
	ActionRetry = "retry"
	// ActionRestore moves a stranded source file back into its folder, so
	// that it is transferred again.
	ActionRestore = "restore"
	// ActionRescan scans the folder of the pair now.
	ActionRescan = "rescan"
	// ActionRestart restarts the service, which makes it try again what it
	// only does when it starts.
	ActionRestart = "restart"
)

// failingAfter is the number of failed attempts from which a file that
// keeps failing is brought to attention.
const failingAfter = 3

// Item is one thing that needs a person: something uploady cannot or must
// not resolve by itself.
type Item struct {
	ID    string `json:"id"`
	Pair  string `json:"pair"`
	Kind  string `json:"kind"`
	Title string `json:"title"`
	// Detail explains what happened and what can be done about it.
	Detail string `json:"detail"`
	// File is the file concerned, relative to the source folder, and Path
	// its absolute path, if the item is about one file.
	File string `json:"file,omitempty"`
	Path string `json:"path,omitempty"`
	// Actions lists what POST /v1/attention/resolve can do for this item.
	Actions []string `json:"actions"`
}

func itemID(kind, pair, key string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(kind + "\x00" + pair + "\x00" + key))
}

func parseItemID(id string) (kind, pair, key string, ok bool) {
	raw, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil {
		return "", "", "", false
	}
	parts := strings.SplitN(string(raw), "\x00", 3)
	if len(parts) != 3 {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

// Attention lists everything that currently needs a person.
func (m *Manager) Attention() []Item {
	items := []Item{}
	add := func(item Item, key string) {
		item.ID = itemID(item.Kind, item.Pair, key)
		if item.Actions == nil {
			item.Actions = []string{}
		}
		items = append(items, item)
	}
	if problem := remote.ConnectionsProblem(); problem != "" {
		item := Item{
			Kind: KindConnections, Title: "Saved servers cannot be unlocked",
			Detail: problem + ". Folders that upload to a server wait until this is resolved; nothing is lost.",
		}
		if m.OnRestart != nil {
			item.Actions = []string{ActionRestart}
		}
		add(item, "")
	}
	stranded := m.eng.Stranded()
	for _, in := range m.eng.Status().Inboxes {
		switch {
		case in.SourceError != "":
			add(Item{
				Pair: in.Name, Kind: KindSource, Title: "Source folder is not available",
				Detail: in.SourceError + ". Transfers resume by themselves when the folder is back. If it is a protected folder, check Full Disk Access in Settings.",
				Path:   in.Source,
			}, "")
		case !in.Online && in.DestinationError != "":
			add(Item{
				Pair: in.Name, Kind: KindDestination, Title: "Destination cannot be reached",
				Detail: in.DestinationError + ". Files wait in the source folder and are delivered when it is back.",
			}, "")
		}
		if in.Watcher == engine.WatchError {
			add(Item{
				Pair: in.Name, Kind: KindWatcher, Title: "Folder is not being watched",
				Detail:  in.WatcherError + ". New files are still found by the periodic scan, just later.",
				Actions: []string{ActionRescan},
			}, "")
		}
		if in.ScanProblems > 0 {
			detail := fmt.Sprintf("%d entr(y/ies) could not be read or have names that cannot be transferred. They stay in the folder.", in.ScanProblems)
			if len(in.ScanProblemSamples) > 0 {
				detail += " For example: " + strings.Join(in.ScanProblemSamples[:min(3, len(in.ScanProblemSamples))], "; ")
			}
			add(Item{Pair: in.Name, Kind: KindUnreadable, Title: "Some entries cannot be transferred", Detail: detail, Actions: []string{ActionRescan}}, "")
		}
		for _, fe := range in.Errors {
			switch {
			case fe.Held:
				add(Item{
					Pair: in.Name, Kind: KindHeld, Title: "File is held back", File: fe.File,
					Path:    filepath.Join(in.Source, filepath.FromSlash(fe.File)),
					Detail:  fe.Error + ". Resolve it at the destination, then retry.",
					Actions: []string{ActionRetry},
				}, fe.File)
			case fe.Attempts >= failingAfter:
				add(Item{
					Pair: in.Name, Kind: KindFailing, Title: "File keeps failing", File: fe.File,
					Path:    filepath.Join(in.Source, filepath.FromSlash(fe.File)),
					Detail:  fmt.Sprintf("%d attempts, last error: %s. It stays in the folder and is retried automatically.", fe.Attempts, fe.Error),
					Actions: []string{ActionRetry},
				}, fe.File)
			}
		}
		for _, rel := range stranded[in.Name].Rescued {
			add(Item{
				Pair: in.Name, Kind: KindRescued, Title: "A changed file was kept aside", File: rel,
				Path:    filepath.Join(in.Source, filepath.FromSlash(rel)),
				Detail:  "This source file changed in the instant it was being removed and could not be put back because a new file had taken its name. It is intact. Restoring moves it back into the folder so that it is uploaded.",
				Actions: []string{ActionRestore},
			}, rel)
		}
		for _, rel := range stranded[in.Name].Orphans {
			add(Item{
				Pair: in.Name, Kind: KindOrphan, Title: "Unknown file in the commit area", File: rel,
				Path:    filepath.Join(in.Source, filepath.FromSlash(rel)),
				Detail:  "uploady has no record of this file, typically because its state was reset while a transfer was finishing. It is a source file and may or may not be at the destination. Restoring moves it back into the folder so that it is uploaded (as a copy, if it is already there).",
				Actions: []string{ActionRestore},
			}, rel)
		}
	}
	return items
}

// Resolution is the answer to resolving an attention item.
type Resolution struct {
	Result string `json:"result"`
	// RestoredAs is the name a restored file was given in its folder.
	RestoredAs string `json:"restored_as,omitempty"`
}

// Resolve takes an action on an attention item.
func (m *Manager) Resolve(id, action string) (*Resolution, error) {
	kind, pair, key, ok := parseItemID(id)
	if !ok {
		return nil, invalid("not a valid attention item id")
	}
	// The item must still exist, and offer the action.
	var item *Item
	for _, candidate := range m.Attention() {
		if candidate.ID == id {
			item = &candidate
		}
	}
	if item == nil {
		return nil, notFound("this item no longer needs attention")
	}
	allowed := false
	for _, a := range item.Actions {
		allowed = allowed || a == action
	}
	if !allowed {
		return nil, invalid("action %q is not available for this item (available: %s)", action, strings.Join(item.Actions, ", "))
	}
	switch action {
	case ActionRetry:
		n, err := m.eng.RetryNow(pair)
		if err != nil {
			return nil, err
		}
		return &Resolution{Result: fmt.Sprintf("retrying %d file(s) now", n)}, nil
	case ActionRescan:
		if err := m.eng.Reconcile(pair); err != nil {
			return nil, err
		}
		return &Resolution{Result: "scan scheduled"}, nil
	case ActionRestart:
		if m.OnRestart == nil {
			return nil, invalid("this service cannot restart itself")
		}
		go func() {
			time.Sleep(200 * time.Millisecond) // let the response out
			m.OnRestart()
		}()
		return &Resolution{Result: "restarting; transfers in flight finish first"}, nil
	case ActionRestore:
		if kind != KindRescued && kind != KindOrphan {
			return nil, invalid("this item cannot be restored")
		}
		name, err := m.eng.RestoreStranded(pair, key)
		if err != nil {
			return nil, err
		}
		return &Resolution{Result: "moved back into the folder", RestoredAs: name}, nil
	}
	return nil, invalid("unknown action %q", action)
}
