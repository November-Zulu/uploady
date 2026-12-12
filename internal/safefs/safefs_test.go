// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

//go:build unix

package safefs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func setup(t *testing.T) (*Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, dir
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestValidRel(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "../x", "a/../b", "/abs", "a//b", "a/./b", "a/", "bad\x00name", "bad\xffutf8"} {
		if err := ValidRel(bad); !errors.Is(err, ErrUnsafePath) {
			t.Errorf("ValidRel(%q) = %v, want ErrUnsafePath", bad, err)
		}
	}
	for _, good := range []string{"a", "a/b/c.txt", "with space/ü.txt", "..hidden", "a..b", ".dot"} {
		if err := ValidRel(good); err != nil {
			t.Errorf("ValidRel(%q) = %v", good, err)
		}
	}
}

func TestOpenRegularRefusesEverythingButPlainFiles(t *testing.T) {
	root, dir := setup(t)
	outside := t.TempDir()
	write(t, filepath.Join(outside, "secret"), "secret")
	write(t, filepath.Join(outside, "d", "inner"), "inner")
	write(t, filepath.Join(dir, "plain"), "plain")
	write(t, filepath.Join(dir, "sub", "plain"), "plain")
	must(t, os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "link-out")))
	must(t, os.Symlink("plain", filepath.Join(dir, "link-in")))
	must(t, os.Symlink(filepath.Join(outside, "d"), filepath.Join(dir, "dirlink-out")))
	must(t, os.Symlink("sub", filepath.Join(dir, "dirlink-in")))

	for _, ok := range []string{"plain", "sub/plain"} {
		f, fi, err := root.OpenRegular(ok)
		if err != nil {
			t.Errorf("OpenRegular(%q): %v", ok, err)
			continue
		}
		if fi.Size() != 5 {
			t.Errorf("OpenRegular(%q): size %d", ok, fi.Size())
		}
		f.Close()
	}
	refused := []string{
		"link-out",          // symlink leaving the root
		"link-in",           // symlink staying inside is still a symlink
		"dirlink-out/inner", // through a symlinked directory, outside
		"dirlink-in/plain",  // through a symlinked directory, inside
		"sub",               // a directory
		"../" + filepath.Base(outside) + "/secret",
		filepath.Join(outside, "secret"),
		"missing",
	}
	for _, rel := range refused {
		if f, _, err := root.OpenRegular(rel); err == nil {
			f.Close()
			t.Errorf("OpenRegular(%q) succeeded", rel)
		}
	}
}

func TestWalkDoesNotFollowSymlinks(t *testing.T) {
	root, dir := setup(t)
	outside := t.TempDir()
	write(t, filepath.Join(outside, "d", "inner"), "inner")
	write(t, filepath.Join(dir, "a"), "a")
	write(t, filepath.Join(dir, "sub", "b"), "b")
	write(t, filepath.Join(dir, "sub", "deep", "c"), "c")
	write(t, filepath.Join(dir, "skipped", "d"), "d")
	must(t, os.Symlink(filepath.Join(outside, "d"), filepath.Join(dir, "dirlink")))
	must(t, os.Symlink(dir, filepath.Join(dir, "sub", "loop")))

	var files, links []string
	err := root.Walk(".", func(rel string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			if rel == "skipped" {
				return fs.SkipDir
			}
		case info.Mode()&os.ModeSymlink != 0:
			links = append(links, rel)
		default:
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	sort.Strings(links)
	if got, want := files, []string{"a", "sub/b", "sub/deep/c"}; !equal(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
	if got, want := links, []string{"dirlink", "sub/loop"}; !equal(got, want) {
		t.Errorf("links = %v, want %v", got, want)
	}
}

func TestRemoveEmptyDirOnlyRemovesEmptyDirectories(t *testing.T) {
	root, dir := setup(t)
	write(t, filepath.Join(dir, "full", "file"), "x")
	write(t, filepath.Join(dir, "afile"), "x")
	must(t, os.Mkdir(filepath.Join(dir, "empty"), 0o755))

	if err := root.RemoveEmptyDir("full"); err == nil {
		t.Error("removed a directory that is not empty")
	}
	if err := root.RemoveEmptyDir("afile"); err == nil {
		t.Error("removed a file as if it were a directory")
	}
	if err := root.RemoveEmptyDir("empty"); err != nil {
		t.Errorf("RemoveEmptyDir(empty): %v", err)
	}
	if err := root.RemoveFile("full"); err == nil {
		t.Error("RemoveFile removed a directory")
	}
	if _, err := os.Stat(filepath.Join(dir, "full", "file")); err != nil {
		t.Errorf("file is gone: %v", err)
	}
	if err := root.RemoveFile("afile"); err != nil {
		t.Errorf("RemoveFile(afile): %v", err)
	}
}

func TestLinkDoesNotReplace(t *testing.T) {
	root, dir := setup(t)
	write(t, filepath.Join(dir, "a"), "a")
	write(t, filepath.Join(dir, "b"), "b")
	if err := root.Link("a", "b"); !errors.Is(err, fs.ErrExist) {
		t.Errorf("Link over an existing file = %v, want ErrExist", err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "b")); string(data) != "b" {
		t.Error("Link replaced an existing file")
	}
	if err := root.Link("a", "c"); err != nil {
		t.Errorf("Link: %v", err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRenameNoReplace(t *testing.T) {
	root, dir := setup(t)
	write(t, filepath.Join(dir, "a"), "a")
	write(t, filepath.Join(dir, "b"), "b")
	write(t, filepath.Join(dir, "d1", "inner"), "inner")
	write(t, filepath.Join(dir, "sub", "x"), "x")

	err := root.RenameNoReplace("a", "b")
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip("this filesystem has no atomic no-replace rename")
	}
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("RenameNoReplace over an existing file = %v, want ErrExist", err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "b")); string(data) != "b" {
		t.Fatal("RenameNoReplace replaced an existing file")
	}
	if _, err := os.Stat(filepath.Join(dir, "a")); err != nil {
		t.Fatal("the source of a refused rename is gone")
	}
	if err := root.RenameNoReplace("a", "sub/c"); err != nil {
		t.Fatalf("RenameNoReplace: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "sub", "c")); string(data) != "a" {
		t.Fatal("renamed file has wrong content")
	}
	// Directories can be moved the same way, and are not merged into an
	// existing one.
	if err := root.RenameNoReplace("d1", "sub"); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("RenameNoReplace of a directory over a directory = %v, want ErrExist", err)
	}
	if err := root.RenameNoReplace("d1", "d2"); err != nil {
		t.Fatalf("RenameNoReplace of a directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "d2", "inner")); err != nil {
		t.Fatal("directory content lost in rename")
	}
}

func TestRenameRefusesSymlinkedParents(t *testing.T) {
	root, dir := setup(t)
	write(t, filepath.Join(dir, "a"), "a")
	write(t, filepath.Join(dir, "real", "keep"), "keep")
	must(t, os.Symlink("real", filepath.Join(dir, "link")))
	if err := root.Rename("a", "link/a"); !errors.Is(err, ErrUnsafePath) {
		t.Errorf("Rename through a symlinked directory = %v, want ErrUnsafePath", err)
	}
	if err := root.RenameNoReplace("a", "link/a"); !errors.Is(err, ErrUnsafePath) {
		t.Errorf("RenameNoReplace through a symlinked directory = %v, want ErrUnsafePath", err)
	}
	if err := root.Link("a", "link/a"); !errors.Is(err, ErrUnsafePath) {
		t.Errorf("Link through a symlinked directory = %v, want ErrUnsafePath", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a")); err != nil {
		t.Error("file was moved through a symlinked directory")
	}
}
