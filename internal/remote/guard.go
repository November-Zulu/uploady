// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package remote

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"sync"

	rcconfig "github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configfile"
)

// guardedStorage stands between rclone and its configuration file, which is
// where the saved connections are.
//
// rclone keeps the key of an encrypted configuration in a global variable.
// Whenever it reads a setting it looks whether the file has changed and
// loads it again if so; if that file does not decrypt, rclone discards the
// key, carries on with what it had in memory, and writes the file without
// encryption the next time it saves. With a key of our own (the one from
// the key store) that must never happen. So every access goes through
// here, one at a time:
//
//   - before each access the key is given to rclone again, so that a file
//     which is readable again is read;
//   - after each access, a key that rclone has discarded means the file
//     could not be read: that is recorded as the reason the connections
//     cannot be changed, until a later access succeeds;
//   - a save is refused while the file on disk is one the key does not
//     open, so that a file we cannot read is never written over, and after
//     a save the file is checked to be encrypted and private.
//
// It also records whether a save worked: rclone only logs a failed one.
type guardedStorage struct {
	mu    sync.Mutex
	inner rcconfig.Storage
	// key is the secret from the key store; empty if the file is not
	// encrypted by us.
	key string
	// loaded is set once rclone has been made to read the file. Until it
	// has, rclone's storage has nothing to look settings up in, not even
	// an empty configuration, and it only reads the file by itself if
	// there is one.
	loaded bool
	// flagged is set while the file on disk is one the key does not open.
	flagged bool
	// saved and saveErr are the outcome of the saves since resetSaves.
	saved   bool
	saveErr error
}

// guard is the storage in use, if rclone was given a file to keep its
// configuration in.
var guard *guardedStorage

// installStorage makes rclone use its configuration file through a guard.
// With a key the file is kept encrypted with it.
func installStorage(key string) {
	g := &guardedStorage{inner: &configfile.Storage{}, key: key}
	rcconfig.SetData(g)
	if rcconfig.Data() == rcconfig.Storage(g) {
		guard = g
	}
}

// errUnreadable is the reason given while the file cannot be decrypted.
func errUnreadable(path string) string {
	return fmt.Sprintf("the connections file %s was changed outside uploady and cannot be decrypted with the key it was encrypted with. Put back the file as it was, or move it away and restart uploady, then connect to your servers again", path)
}

// arm gives rclone the key. mu must be held.
func (g *guardedStorage) arm() {
	if g.key != "" {
		_ = rcconfig.SetConfigPassword(g.key)
	}
}

// settle records whether the file can be read. mu must be held.
//
// A key that rclone has discarded means it has just failed to decrypt the
// file. Once that has happened rclone does not look at the file again
// until it changes, so from then on the file is looked at here, and when
// it can be read again rclone is made to load it.
func (g *guardedStorage) settle() {
	if g.key == "" {
		return
	}
	path := rcconfig.GetConfigPath()
	bad := !rcconfig.IsEncrypted()
	if !bad && g.flagged {
		if g.readable(path) != nil {
			bad = true
		} else {
			g.arm()
			if err := g.inner.Load(); err != nil && !errors.Is(err, rcconfig.ErrorConfigFileNotFound) {
				bad = true
			}
		}
	}
	g.flagged = bad
	reason := ""
	if bad {
		reason = errUnreadable(path)
	}
	encryptionMu.Lock()
	unreadable = reason
	encryptionMu.Unlock()
}

// ensureLoaded makes rclone read the file before its first use. A file
// that is not there yet is an empty configuration; one that cannot be
// read is found by settle. mu must be held.
func (g *guardedStorage) ensureLoaded() {
	if g.loaded {
		return
	}
	g.loaded = true
	g.arm()
	_ = g.inner.Load()
}

func (g *guardedStorage) access(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureLoaded()
	g.arm()
	f()
	g.settle()
}

func (g *guardedStorage) GetSectionList() (out []string) {
	g.access(func() { out = g.inner.GetSectionList() })
	return out
}

func (g *guardedStorage) HasSection(section string) (out bool) {
	g.access(func() { out = g.inner.HasSection(section) })
	return out
}

func (g *guardedStorage) DeleteSection(section string) {
	g.access(func() { g.inner.DeleteSection(section) })
}

func (g *guardedStorage) GetKeyList(section string) (out []string) {
	g.access(func() { out = g.inner.GetKeyList(section) })
	return out
}

func (g *guardedStorage) GetValue(section, key string) (value string, found bool) {
	g.access(func() { value, found = g.inner.GetValue(section, key) })
	return value, found
}

func (g *guardedStorage) SetValue(section, key, value string) {
	g.access(func() { g.inner.SetValue(section, key, value) })
}

func (g *guardedStorage) DeleteKey(section, key string) (out bool) {
	g.access(func() { out = g.inner.DeleteKey(section, key) })
	return out
}

func (g *guardedStorage) Load() (err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.loaded = true
	g.arm()
	err = g.inner.Load()
	g.settle()
	return err
}

func (g *guardedStorage) Serialize() (out string, err error) {
	g.access(func() { out, err = g.inner.Serialize() })
	return out, err
}

// Save writes the configuration file. A save that is refused because the
// file on disk cannot be read is reported by saveResult and not returned,
// because rclone would try it again and again.
func (g *guardedStorage) Save() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ensureLoaded()
	if g.key == "" {
		err := g.inner.Save()
		g.note(err)
		return err
	}
	path := rcconfig.GetConfigPath()
	if err := g.readable(path); err != nil {
		g.settle()
		g.note(err)
		return nil
	}
	g.arm()
	err := g.inner.Save()
	if err == nil {
		err = g.checkWritten(path)
		if err != nil {
			// The key was there and the file is not encrypted: this is
			// not supposed to be possible. Write it once more.
			g.arm()
			if err = g.inner.Save(); err == nil {
				err = g.checkWritten(path)
			}
		}
	}
	g.settle()
	g.note(err)
	encryptionMu.Lock()
	encrypted = err == nil
	encryptionMu.Unlock()
	return err
}

// readable reports whether the file on disk may be written over: it is
// missing, or not encrypted yet, or encrypted with our key. mu must be
// held.
func (g *guardedStorage) readable(path string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	if !isEncryptedConfig(data) {
		return nil
	}
	g.arm()
	if _, err := rcconfig.Decrypt(bytes.NewReader(data)); err != nil {
		return fmt.Errorf("%w: %s", ErrConnectionsLocked, errUnreadable(path))
	}
	return nil
}

// checkWritten makes sure the file just written is encrypted and readable
// by its owner only. rclone keeps the permissions a file had, and a file
// from before encryption may have been readable by others.
func (g *guardedStorage) checkWritten(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("checking %s after writing it: %w", path, err)
	}
	if !isEncryptedConfig(data) {
		return fmt.Errorf("%s was written without encryption", path)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("making %s private: %w", path, err)
	}
	return nil
}

func (g *guardedStorage) note(err error) {
	if err == nil {
		g.saved = true
		g.saveErr = nil
	} else {
		g.saveErr = err
	}
}

// resetSaves forgets the outcome of earlier saves.
func (g *guardedStorage) resetSaves() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.saved, g.saveErr = false, nil
}

// saveResult returns nil if the configuration was saved since resetSaves
// and the last save worked.
func (g *guardedStorage) saveResult() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.saveErr != nil:
		return g.saveErr
	case !g.saved:
		return errors.New("the connections file was not saved")
	}
	return nil
}

// mutationMu makes changes to the saved connections happen one at a time:
// each is a sequence of look, change and save.
var mutationMu sync.Mutex

// mutate runs a change to the saved connection name and reports whether
// it reached the disk. If it did not, the connection is put back in memory
// as it was, so that what is shown is what is saved.
func mutate(name string, change func() error) error {
	mutationMu.Lock()
	defer mutationMu.Unlock()
	if err := connectionsUsable(); err != nil {
		return err
	}
	if guard == nil {
		// rclone keeps its configuration in memory only.
		return change()
	}
	existed := guard.HasSection(name)
	before := map[string]string{}
	for _, key := range guard.GetKeyList(name) {
		before[key], _ = guard.GetValue(name, key)
	}
	// Reading can have found the file unreadable.
	if err := connectionsUsable(); err != nil {
		return err
	}
	guard.resetSaves()
	err := change()
	if err == nil {
		err = guard.saveResult()
	}
	if err != nil {
		guard.DeleteSection(name)
		if existed {
			for key, value := range before {
				guard.SetValue(name, key, value)
			}
		}
		if !errors.Is(err, ErrConnectionsLocked) && !errors.Is(err, ErrConnectionExists) && !errors.Is(err, ErrNoConnection) {
			err = fmt.Errorf("the connection could not be saved: %w", err)
		}
	}
	return err
}
