// Copyright (C) 2016 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at http://mozilla.org/MPL/2.0/.

// Adapted for uploady from Syncthing v2.2.0, lib/fs/basicfs_watch_test.go.
// The scenarios TestWatchIgnore, TestWatchRename, TestWatchOverflow,
// TestWatchSymlinkedRoot and TestUnrootedChecked and the event matching
// helper were ported to the free function Watch and temporary directories;
// the Windows specific scenarios were dropped. TestWatchRecursive and
// TestWatchSkipsIgnoredDirectories are additions.

//go:build linux || (darwin && cgo && !ios) || dragonfly || freebsd || netbsd || openbsd

package stwatch

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func noIgnore(string) (bool, bool) { return false, false }

func testRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Let the creation of the directory itself drain from the event stream
	// of the platform (FSEvents reports recent history).
	time.Sleep(100 * time.Millisecond)
	return root
}

func createTestFile(t *testing.T, root, file string) {
	t.Helper()
	path := filepath.Join(root, file)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	handle, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	handle.Close()
}

// watchScenario watches root, runs testCase and waits until all expected
// events were received. Events that are neither expected nor allowed fail
// the test. An empty allowed list allows nothing; allowOthers allows
// everything.
func watchScenario(t *testing.T, root string, ignore IgnoreFunc, testCase func(), expectedEvents, allowedEvents []Event, allowOthers bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	eventChan, errChan, err := Watch(ctx, root, ignore, false)
	if err != nil {
		t.Fatal(err)
	}

	expected := make(map[Event]struct{})
	for _, ev := range expectedEvents {
		expected[ev] = struct{}{}
	}
	allowed := make(map[Event]struct{})
	for _, ev := range allowedEvents {
		allowed[ev] = struct{}{}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		var last Event
		for len(expected) > 0 {
			var received Event
			select {
			case <-ctx.Done():
				return
			case received = <-eventChan:
			}
			// apparently the backend sometimes sends repeat events
			if last == received {
				continue
			}
			if _, ok := expected[received]; !ok {
				if _, ok := allowed[received]; ok || allowOthers {
					if allowOthers {
						time.Sleep(100 * time.Millisecond) // To facilitate overflow
					}
					continue
				}
				t.Errorf("Received unexpected event %v expected one of %v", received, expected)
				return
			}
			delete(expected, received)
			last = received
		}
	}()

	testCase()

	select {
	case <-time.After(10 * time.Second):
		t.Errorf("Timed out before receiving all expected events, missing %v", expected)
	case err := <-errChan:
		t.Error("Received fatal watch error:", err)
	case <-done:
	}
}

func TestWatchIgnore(t *testing.T) {
	root := testRoot(t)
	ignore := func(rel string) (bool, bool) { return rel == "ignored", true }
	testCase := func() {
		createTestFile(t, root, "file")
		createTestFile(t, root, "ignored")
	}
	watchScenario(t, root, ignore, testCase, []Event{{"file", NonRemove}}, []Event{{".", NonRemove}}, false)
}

func TestWatchRename(t *testing.T) {
	root := testRoot(t)
	createTestFile(t, root, "oldfile")
	time.Sleep(200 * time.Millisecond)

	testCase := func() {
		if err := os.Rename(filepath.Join(root, "oldfile"), filepath.Join(root, "newfile")); err != nil {
			t.Fatal(err)
		}
	}
	destEvent := Event{"newfile", Remove}
	// Only on these platforms the removed file can be differentiated from
	// the created file during renaming
	if runtime.GOOS == "linux" || runtime.GOOS == "freebsd" {
		destEvent = Event{"newfile", NonRemove}
	}
	expected := []Event{{"oldfile", Remove}, destEvent}
	// We might get the create of "oldfile" initially.
	allowed := []Event{{".", NonRemove}, {"oldfile", NonRemove}}
	watchScenario(t, root, noIgnore, testCase, expected, allowed, false)
}

// TestWatchRecursive checks that files in directories created after the
// watch was set up are reported, at any depth.
func TestWatchRecursive(t *testing.T) {
	root := testRoot(t)
	deep := filepath.Join("a", "b", "c", "file")
	testCase := func() {
		if err := os.MkdirAll(filepath.Join(root, "a", "b", "c"), 0o755); err != nil {
			t.Fatal(err)
		}
		// Give inotify the time to add watches for the new directories.
		time.Sleep(200 * time.Millisecond)
		createTestFile(t, root, deep)
	}
	watchScenario(t, root, noIgnore, testCase, []Event{{deep, NonRemove}}, nil, true)
}

// TestWatchSkipsIgnoredDirectories checks that nothing below a directory
// that can be skipped is reported.
func TestWatchSkipsIgnoredDirectories(t *testing.T) {
	root := testRoot(t)
	if err := os.MkdirAll(filepath.Join(root, ".uploady", "commit"), 0o755); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	ignore := func(rel string) (bool, bool) {
		internal := rel == ".uploady" || strings.HasPrefix(rel, ".uploady"+string(filepath.Separator))
		return internal, internal
	}
	testCase := func() {
		createTestFile(t, root, filepath.Join(".uploady", "commit", "quarantined"))
		createTestFile(t, root, "visible")
	}
	watchScenario(t, root, ignore, testCase, []Event{{"visible", NonRemove}}, []Event{{".", NonRemove}}, false)
}

func TestWatchOverflow(t *testing.T) {
	old := backendBuffer
	backendBuffer = 10
	defer func() { backendBuffer = old }()

	root := testRoot(t)
	testCase := func() {
		for i := 0; i < 5*backendBuffer; i++ {
			createTestFile(t, root, "file"+strconv.Itoa(i))
		}
	}
	// The "." event tells the consumer that events were lost and the whole
	// tree has to be scanned.
	watchScenario(t, root, noIgnore, testCase, []Event{{".", NonRemove}}, nil, true)
}

func TestWatchSymlinkedRoot(t *testing.T) {
	base := testRoot(t)
	root := filepath.Join(base, "root")
	if err := os.MkdirAll(root, 0o777); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)

	// Events arrive with the real path; they must be mapped back onto
	// paths relative to the root instead of being rejected as outside it.
	testCase := func() { createTestFile(t, link, "foo") }
	watchScenario(t, link, noIgnore, testCase, []Event{{"foo", NonRemove}}, []Event{{".", NonRemove}}, false)
}

func TestUnrootedChecked(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "some", "root")
	if unrooted, err := unrootedChecked(filepath.Join(string(filepath.Separator), "random", "other", "path"), []string{root}); err == nil {
		t.Error("unrootedChecked did not return an error on outside path, but returned", unrooted)
	}
	// A sibling sharing the prefix is outside as well.
	if unrooted, err := unrootedChecked(root+"-sibling", []string{root}); err == nil {
		t.Error("unrootedChecked did not return an error on sibling path, but returned", unrooted)
	}
	if unrooted, err := unrootedChecked(filepath.Join(root, "a", "b"), []string{root}); err != nil || unrooted != filepath.Join("a", "b") {
		t.Errorf("unrootedChecked = %q, %v", unrooted, err)
	}
	if unrooted, err := unrootedChecked(root, []string{root}); err != nil || unrooted != "." {
		t.Errorf("unrootedChecked of the root itself = %q, %v", unrooted, err)
	}
}

func TestWatchStopsWithContext(t *testing.T) {
	root := testRoot(t)
	ctx, cancel := context.WithCancel(context.Background())
	events, _, err := Watch(ctx, root, noIgnore, true)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	time.Sleep(100 * time.Millisecond)
	createTestFile(t, root, "after-cancel")
	select {
	case ev := <-events:
		t.Errorf("received %v after the watch was cancelled", ev)
	case <-time.After(300 * time.Millisecond):
	}
}
