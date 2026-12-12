// Copyright (C) 2016 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at http://mozilla.org/MPL/2.0/.

// Adapted for uploady from Syncthing v2.2.0, lib/fs/basicfs_watch.go,
// lib/fs/basicfs_unix.go (watchPaths) and lib/fs/basicfs.go
// (unrootedChecked). Modifications: package renamed; Watch is a free function
// taking the root directory instead of a method on BasicFilesystem; the
// ignore matcher is a plain function; the Windows/Solaris specific paths were
// dropped. The event loop, overflow handling and outside-root detection are
// unchanged.

//go:build linux || (darwin && cgo && !ios) || dragonfly || freebsd || netbsd || openbsd

package stwatch

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/syncthing/notify"
)

// Notify does not block on sending to channel, so the channel must be buffered.
// The actual number is magic.
// Not meant to be changed, but must be changeable for tests
var backendBuffer = 500

// Supported reports whether native filesystem watching is available in this
// build.
const Supported = true

// Watch starts watching the directory tree below root recursively using the
// native notification mechanism of the platform. Events carry paths relative
// to root. A "." event means events were lost and the whole tree needs to be
// rescanned. A value on the error channel means the watch has stopped and
// must be restarted by the caller.
func Watch(ctx context.Context, root string, ignore IgnoreFunc, ignorePerms bool) (<-chan Event, <-chan error, error) {
	watchPath, roots, err := watchPaths(root)
	if err != nil {
		return nil, nil, err
	}

	outChan := make(chan Event)
	backendChan := make(chan notify.EventInfo, backendBuffer)

	eventMask := subEventMask
	if !ignorePerms {
		eventMask |= permEventMask
	}

	absShouldIgnore := func(absPath string) bool {
		if !utf8.ValidString(absPath) {
			return true
		}

		rel, err := unrootedChecked(absPath, roots)
		if err != nil {
			return true
		}
		_, skipDir := ignore(rel)
		return skipDir
	}
	err = notify.WatchWithFilter(watchPath, backendChan, absShouldIgnore, eventMask)
	if err != nil {
		notify.Stop(backendChan)
		if reachedMaxUserWatches(err) {
			err = errors.New("failed to set up inotify handler: please increase the inotify limits (fs.inotify.max_user_watches)")
		}
		return nil, nil, err
	}

	errChan := make(chan error)
	go watchLoop(ctx, root, roots, backendChan, outChan, errChan, ignore)

	return outChan, errChan, nil
}

func watchLoop(ctx context.Context, name string, roots []string, backendChan chan notify.EventInfo, outChan chan<- Event, errChan chan<- error, ignore IgnoreFunc) {
	for {
		// Detect channel overflow
		if len(backendChan) == backendBuffer {
		outer:
			for {
				select {
				case <-backendChan:
				default:
					break outer
				}
			}
			// When next scheduling a scan, do it on the entire folder as events have been lost.
			select {
			case outChan <- Event{Name: ".", Type: NonRemove}:
			case <-ctx.Done():
				notify.Stop(backendChan)
				return
			}
			debugln(name, "Watch: Event overflow, send \".\"")
		}

		select {
		case ev := <-backendChan:
			evPath := ev.Path()

			if !utf8.ValidString(evPath) {
				debugln(name, "Watch: Ignoring invalid UTF-8")
				continue
			}

			relPath, err := unrootedChecked(evPath, roots)
			if err != nil {
				select {
				case errChan <- err:
					debugln(name, "Watch: Sending error", err)
				case <-ctx.Done():
				}
				notify.Stop(backendChan)
				debugln(name, "Watch: Stopped due to", err)
				return
			}

			if ignored, _ := ignore(relPath); ignored {
				debugln(name, "Watch: Ignoring", relPath)
				continue
			}
			evType := eventType(ev.Event())
			select {
			case outChan <- Event{Name: relPath, Type: evType}:
				debugln(name, "Watch: Sending", relPath, evType)
			case <-ctx.Done():
				notify.Stop(backendChan)
				debugln(name, "Watch: Stopped")
				return
			}
		case <-ctx.Done():
			notify.Stop(backendChan)
			debugln(name, "Watch: Stopped")
			return
		}
	}
}

func eventType(notifyType notify.Event) EventType {
	if notifyType&rmEventMask != 0 {
		return Remove
	}
	return NonRemove
}

// watchPaths adjust the folder root for use with the notify backend and the
// corresponding absolute path to be passed to notify to watch name.
func watchPaths(root string) (string, []string, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", nil, err
	}

	return filepath.Join(root, "..."), []string{root}, nil
}

// unrootedChecked returns the path relative to the first matching root, or
// an error if absPath is not below any of the roots.
func unrootedChecked(absPath string, roots []string) (string, error) {
	for _, root := range roots {
		// Make sure the root ends with precisely one path separator, to
		// ease prefix comparisons.
		sepRoot := strings.TrimRight(root, string(filepath.Separator)) + string(filepath.Separator)
		if absPath+string(filepath.Separator) == sepRoot {
			return ".", nil
		}
		if strings.HasPrefix(absPath, sepRoot) {
			return strings.TrimPrefix(absPath, sepRoot), nil
		}
	}
	return "", &EventOutsideRootError{msg: fmt.Sprintf("watching for changes encountered an event outside of the filesystem root: roots==%v, path==%v", roots, absPath)}
}
