// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package engine

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"

	"github.com/rclone/rclone/fs/hash"

	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/fsid"
	"github.com/November-Zulu/uploady/internal/remote"
)

// Actions a dry run can report for a file.
const (
	ActionUpload   = "upload"
	ActionExisting = "already-present"
	ActionConflict = "upload-as-conflict-copy"
	ActionHold     = "hold-conflict"
	ActionError    = "error"
	ActionPending  = "would-transfer"
)

// PlanItem says what would happen to one file.
type PlanItem struct {
	File     string `json:"file"`
	Size     int64  `json:"size"`
	Action   string `json:"action"`
	DestName string `json:"dest_name,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// Plan is the result of a dry run of one inbox.
type Plan struct {
	Inbox          string     `json:"inbox"`
	Source         string     `json:"source"`
	Destination    string     `json:"destination"`
	Items          []PlanItem `json:"items"`
	Excluded       int        `json:"excluded"`
	SkippedSpecial int        `json:"skipped_special"`
	Bytes          int64      `json:"bytes"`
}

// DryRun reports what the service would do with the files currently in an
// inbox, without uploading, deleting or recording anything. With offline
// set the destination is not contacted, so collisions are not detected.
func DryRun(ctx context.Context, cfg config.Inbox, offline bool, log *slog.Logger) (*Plan, error) {
	in, err := newInbox(&Engine{log: log}, cfg)
	if err != nil {
		return nil, err
	}
	defer in.root.Close()

	pl := &Plan{Inbox: cfg.Name, Source: cfg.Source, Destination: in.destDisplay()}
	var dest *remote.Dest
	if !offline {
		if dest, err = remote.Open(ctx, cfg.Destination); err != nil {
			return nil, err
		}
		if err := dest.Probe(ctx); err != nil {
			return nil, err
		}
	}

	var walkErr error
	err = in.root.Walk(".", func(rel string, info os.FileInfo, err error) error {
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		if err != nil {
			if rel == "." {
				walkErr = err
				return fs.SkipAll
			}
			pl.Items = append(pl.Items, PlanItem{File: rel, Action: ActionError, Detail: err.Error()})
			return nil
		}
		switch {
		case info.IsDir():
			if in.excludedDir(rel) {
				return fs.SkipDir
			}
		case !info.Mode().IsRegular():
			pl.SkippedSpecial++
		case in.excludedFile(rel):
			pl.Excluded++
		default:
			item := PlanItem{File: rel, Size: info.Size(), Action: ActionPending, DestName: destName(rel)}
			if dest != nil {
				in.planItem(ctx, dest, &item, fsid.FromFileInfo(info))
			}
			pl.Bytes += info.Size()
			pl.Items = append(pl.Items, item)
		}
		return nil
	})
	if err == nil {
		err = walkErr
	}
	if err == nil {
		err = ctx.Err()
	}
	return pl, err
}

func (i *Inbox) planItem(ctx context.Context, dest *remote.Dest, item *PlanItem, fp fsid.Fingerprint) {
	want, err := remote.HashSource(ctx, i.root, item.File, fp, dest.HashTypes())
	if err != nil {
		item.Action, item.Detail = ActionError, err.Error()
		return
	}
	hashes := want.Hashes
	noLock := func(string) error { return nil } // a dry run changes nothing
	p, err := i.resolveName(ctx, dest, destName(item.File), hashes[hash.SHA256], want, noLock)
	var conflict *conflictError
	switch {
	case errors.As(err, &conflict):
		item.Action, item.Detail = ActionHold, err.Error()
	case err != nil:
		item.Action, item.Detail = ActionError, err.Error()
	case p.existing:
		item.Action, item.DestName = ActionExisting, p.name
		item.Detail = "identical content is already at the destination; the source would be removed"
	case p.conflict:
		item.Action, item.DestName = ActionConflict, p.name
		item.Detail = "a different file exists under the natural name"
	default:
		item.Action, item.DestName = ActionUpload, p.name
	}
}
