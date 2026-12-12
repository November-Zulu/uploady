// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

//go:build unix

// Package safefs confines all local filesystem access of an inbox to its
// root directory.
//
// Every operation goes through an os.Root, so no path can escape the inbox
// by way of "..", absolute paths or symbolic links. On top of that
// containment the package refuses to traverse symbolic links at all: a
// symlinked directory inside the inbox is never descended into and a
// symlinked file is never opened.
package safefs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// ErrUnsafePath is returned for paths uploady refuses to touch.
var ErrUnsafePath = errors.New("unsafe path")

// ErrNotRegular is returned when a path is not a regular file.
var ErrNotRegular = errors.New("not a regular file")

// Root is an inbox root directory.
type Root struct {
	r    *os.Root
	path string
}

// OpenRoot opens the directory at path as a root.
func OpenRoot(dir string) (*Root, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Root{r: r, path: dir}, nil
}

// Path returns the path the root was opened with.
func (r *Root) Path() string { return r.path }

// Stat returns information about the root directory itself, as it was
// opened. Comparing it with a fresh stat of Path reveals that the directory
// was replaced, for example because a volume was remounted.
func (r *Root) Stat() (os.FileInfo, error) { return r.r.Stat(".") }

// Close releases the root.
func (r *Root) Close() error { return r.r.Close() }

// ValidRel checks that rel is a clean, relative, slash separated path made
// of ordinary name components.
func ValidRel(rel string) error {
	switch {
	case rel == "" || rel == ".":
		return fmt.Errorf("%w: empty path", ErrUnsafePath)
	case !utf8.ValidString(rel):
		return fmt.Errorf("%w: name is not valid UTF-8", ErrUnsafePath)
	case strings.ContainsRune(rel, 0):
		return fmt.Errorf("%w: name contains a NUL byte", ErrUnsafePath)
	case !fs.ValidPath(rel):
		// Rejects absolute paths, empty, "." and ".." elements.
		return fmt.Errorf("%w: %q is not a clean relative path", ErrUnsafePath, rel)
	}
	return nil
}

// Lstat returns information about rel without following a final symlink.
func (r *Root) Lstat(rel string) (os.FileInfo, error) {
	if err := ValidRel(rel); err != nil {
		return nil, err
	}
	return r.r.Lstat(rel)
}

// CheckParents verifies that every directory leading to rel is a real
// directory and not a symbolic link.
func (r *Root) CheckParents(rel string) error {
	if err := ValidRel(rel); err != nil {
		return err
	}
	dir := path.Dir(rel)
	if dir == "." {
		return nil
	}
	parts := strings.Split(dir, "/")
	for i := range parts {
		prefix := strings.Join(parts[:i+1], "/")
		fi, err := r.r.Lstat(prefix)
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %q is a symbolic link", ErrUnsafePath, prefix)
		}
		if !fi.IsDir() {
			return fmt.Errorf("%w: %q is not a directory", ErrUnsafePath, prefix)
		}
	}
	return nil
}

// OpenRegular opens the regular file rel for reading. It fails if rel or
// any of its parent directories is a symbolic link, or if rel is anything
// but a regular file. The returned FileInfo describes the opened file
// itself.
func (r *Root) OpenRegular(rel string) (*os.File, os.FileInfo, error) {
	if err := r.CheckParents(rel); err != nil {
		return nil, nil, err
	}
	before, err := r.r.Lstat(rel)
	if err != nil {
		return nil, nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%w: %q", ErrNotRegular, rel)
	}
	// O_NONBLOCK makes sure the open cannot hang should the path have been
	// replaced by a FIFO in the meantime; it has no effect on regular files.
	f, err := r.r.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	after, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	// The opened file must be the very file that was inspected: this
	// closes the window in which the path could have been swapped for a
	// symbolic link or another file.
	if !after.Mode().IsRegular() || !os.SameFile(before, after) {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%w: %q changed while it was being opened", ErrUnsafePath, rel)
	}
	return f, after, nil
}

// MkdirAll creates the directory rel and its parents.
func (r *Root) MkdirAll(rel string, perm os.FileMode) error {
	return r.r.MkdirAll(rel, perm)
}

// Rename atomically renames oldRel to newRel within the root, replacing
// newRel if it exists. Neither path may lead through a symbolic link.
func (r *Root) Rename(oldRel, newRel string) error {
	if err := r.checkBoth(oldRel, newRel); err != nil {
		return err
	}
	return r.r.Rename(oldRel, newRel)
}

// RenameNoReplace atomically renames oldRel to newRel, failing with an
// error matching fs.ErrExist if newRel exists. It works for directories as
// well as files. If the platform or the filesystem cannot do this, the
// error matches errors.ErrUnsupported and nothing was changed.
func (r *Root) RenameNoReplace(oldRel, newRel string) error {
	if err := r.checkBoth(oldRel, newRel); err != nil {
		return err
	}
	oldDir, err := r.r.Open(path.Dir(oldRel))
	if err != nil {
		return err
	}
	defer oldDir.Close()
	newDir, err := r.r.Open(path.Dir(newRel))
	if err != nil {
		return err
	}
	defer newDir.Close()
	for {
		err = renameNoReplace(int(oldDir.Fd()), path.Base(oldRel), int(newDir.Fd()), path.Base(newRel))
		if err != unix.EINTR {
			break
		}
	}
	if err == nil {
		return nil
	}
	// ENOTSUP and EOPNOTSUPP are the same value on some platforms, hence
	// no switch. Linux reports EINVAL for filesystems that do not know
	// the flag.
	if err == unix.ENOTSUP || err == unix.EOPNOTSUPP || err == unix.EINVAL || err == unix.ENOSYS {
		return fmt.Errorf("rename without replacing %q: %w", newRel, errors.ErrUnsupported)
	}
	return &os.PathError{Op: "rename", Path: newRel, Err: err}
}

// Link creates newRel as a hard link to oldRel. Unlike Rename it fails if
// newRel already exists, which makes it a no-replace move when followed by
// removal of oldRel.
func (r *Root) Link(oldRel, newRel string) error {
	if err := r.checkBoth(oldRel, newRel); err != nil {
		return err
	}
	return r.r.Link(oldRel, newRel)
}

func (r *Root) checkBoth(a, b string) error {
	if err := r.CheckParents(a); err != nil {
		return err
	}
	return r.CheckParents(b)
}

// SameFile reports whether both paths name the same file object.
func (r *Root) SameFile(a, b string) bool {
	fa, err := r.Lstat(a)
	if err != nil {
		return false
	}
	fb, err := r.Lstat(b)
	if err != nil {
		return false
	}
	return os.SameFile(fa, fb)
}

// RemoveFile removes the non-directory rel.
func (r *Root) RemoveFile(rel string) error {
	return r.unlinkat(rel, 0)
}

// RemoveEmptyDir removes the directory rel if, and only if, it is an empty
// directory.
func (r *Root) RemoveEmptyDir(rel string) error {
	return r.unlinkat(rel, unix.AT_REMOVEDIR)
}

func (r *Root) unlinkat(rel string, flags int) error {
	if err := r.CheckParents(rel); err != nil {
		return err
	}
	parent, err := r.r.Open(path.Dir(rel))
	if err != nil {
		return err
	}
	defer parent.Close()
	for {
		err = unix.Unlinkat(int(parent.Fd()), path.Base(rel), flags)
		if err != unix.EINTR {
			break
		}
	}
	if err != nil {
		return &os.PathError{Op: "unlinkat", Path: rel, Err: err}
	}
	return nil
}

// ReadDir returns the entries of the directory rel ("." for the root).
func (r *Root) ReadDir(rel string) ([]os.DirEntry, error) {
	d, err := r.r.Open(rel)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.ReadDir(-1)
}

// WalkFunc is called by Walk for every entry below the root. rel is the
// slash separated path relative to the root; info is the result of an lstat.
// If err is set the entry (or the directory rel) could not be read.
// Returning fs.SkipDir for a directory skips its contents.
type WalkFunc func(rel string, info os.FileInfo, err error) error

// Walk walks the tree below the directory start ("." for the root) without
// ever following symbolic links. Entries are visited in directory order.
func (r *Root) Walk(start string, fn WalkFunc) error {
	if start != "." {
		if err := r.CheckParents(start); err != nil {
			return fn(start, nil, err)
		}
		fi, err := r.r.Lstat(start)
		if err != nil {
			return fn(start, nil, err)
		}
		if !fi.IsDir() {
			return fn(start, fi, nil)
		}
	}
	err := r.walkDir(start, fn)
	if errors.Is(err, fs.SkipAll) {
		return nil
	}
	return err
}

func (r *Root) walkDir(dir string, fn WalkFunc) error {
	d, err := r.r.Open(dir)
	if err != nil {
		return fn(dir, nil, err)
	}
	defer d.Close()
	for {
		// Read in batches so that huge directories do not need to be held
		// in memory at once.
		entries, err := d.ReadDir(256)
		for _, entry := range entries {
			rel := entry.Name()
			if dir != "." {
				rel = dir + "/" + entry.Name()
			}
			if ValidRel(rel) != nil {
				if err := fn(rel, nil, fmt.Errorf("%w: invalid name", ErrUnsafePath)); err != nil {
					return err
				}
				continue
			}
			info, err := r.r.Lstat(rel)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue // vanished while walking
				}
				if err := fn(rel, nil, err); err != nil {
					return err
				}
				continue
			}
			err = fn(rel, info, nil)
			if info.IsDir() {
				if errors.Is(err, fs.SkipDir) {
					continue
				}
				if err != nil {
					return err
				}
				if err := r.walkDir(rel, fn); err != nil {
					return err
				}
				continue
			}
			if errors.Is(err, fs.SkipDir) {
				return nil // skip the rest of this directory
			}
			if err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fn(dir, nil, err)
		}
	}
}
