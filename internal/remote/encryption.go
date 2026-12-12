// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package remote

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	rcconfig "github.com/rclone/rclone/fs/config"

	"github.com/November-Zulu/uploady/internal/keystore"
)

// The saved connections, with their passwords, live in rclone's
// configuration file. With a key store configured that file is encrypted by
// rclone's own configuration encryption: NaCl secretbox, which is
// XSalsa20-Poly1305 under a 256-bit key. The key is derived from a random
// 256-bit secret that is kept in the key store (the macOS Keychain) and
// never written next to the file.
//
// This is symmetric encryption with a 256-bit key, which is what
// "quantum-safe" means for data at rest: the best known quantum attack on a
// symmetric cipher, Grover's algorithm, halves the effective key length,
// leaving 128 bits. There is no public-key step that a quantum computer
// could break.

// encryptionHeader is the first line of a configuration file encrypted by
// rclone.
const encryptionHeader = "RCLONE_ENCRYPT_V0:"

var (
	encryptionMu sync.Mutex
	// encrypted is true when the connections file is, or will be when it is
	// first written, encrypted.
	encrypted bool
	// locked holds the reason the saved connections cannot be used, if they
	// could not be decrypted when the service started.
	locked string
	// unreadable holds the reason the saved connections cannot be changed,
	// if the file was changed since into one that cannot be decrypted. What
	// was read before stays in use.
	unreadable string
)

// ConnectionsEncrypted reports whether the saved connections are encrypted
// at rest.
func ConnectionsEncrypted() bool {
	encryptionMu.Lock()
	defer encryptionMu.Unlock()
	return encrypted
}

// ConnectionsProblem returns why the saved connections cannot be used, or
// an empty string if they can.
func ConnectionsProblem() string {
	encryptionMu.Lock()
	defer encryptionMu.Unlock()
	if locked != "" {
		return locked
	}
	return unreadable
}

// ErrConnectionsLocked is returned by operations on the saved connections
// while they cannot be decrypted.
var ErrConnectionsLocked = errors.New("the saved connections cannot be unlocked")

func connectionsUsable() error {
	if problem := ConnectionsProblem(); problem != "" {
		return fmt.Errorf("%w: %s", ErrConnectionsLocked, problem)
	}
	return nil
}

// isEncryptedConfig reports whether data is a configuration file encrypted
// by rclone: its first line that is neither empty nor a comment is the
// header.
func isEncryptedConfig(data []byte) bool {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		return line == encryptionHeader
	}
	return false
}

// unlock prepares rclone to read and write the connections file at path
// encrypted with the key from store. It must run before rclone loads the
// file. With readOnly set nothing is created or changed.
//
// It returns migrate if the file exists unencrypted and should be written
// again, encrypted, once it is loaded.
//
// If the file is encrypted and cannot be decrypted (the key is gone from
// the store, or is not the right one), unlock records the reason and
// returns lockedOut: the caller must then keep rclone away from the file,
// because rclone ends the process when it cannot read its configuration.
// The file itself is never touched in that case.
func unlock(path string, store keystore.Store, readOnly bool) (key string, migrate, lockedOut bool, err error) {
	data, readErr := os.ReadFile(path)
	exists := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return "", false, false, fmt.Errorf("reading %s: %w", path, readErr)
	}
	isEncrypted := exists && isEncryptedConfig(data)

	lock := func(reason string) (string, bool, bool, error) {
		encryptionMu.Lock()
		locked = reason
		encrypted = isEncrypted
		encryptionMu.Unlock()
		return "", false, true, nil
	}

	key, err = store.Get()
	switch {
	case err == nil:
	case errors.Is(err, keystore.ErrNotFound) && isEncrypted:
		// Making a new key would only hide the problem.
		return lock(fmt.Sprintf("the connections in %s are encrypted, and their key is not in %s. Restore the key, or move the file away and connect to your servers again", path, store.Describe()))
	case errors.Is(err, keystore.ErrNotFound):
		if readOnly {
			return "", false, false, nil // nothing to decrypt, nothing to create
		}
		if key, err = store.Create(); err != nil {
			// Without a key nothing may be saved, but that is no reason
			// not to run: folders that deliver to a disk need no
			// connection.
			return lock(fmt.Sprintf("a key for the saved connections could not be created in %s: %v. Server connections cannot be used until uploady is restarted and can use it", store.Describe(), err))
		}
	default:
		// For example a locked Keychain. The connections are there and
		// are left alone; the service runs without them and says why.
		return lock(fmt.Sprintf("the key for the connections in %s could not be read from %s: %v. Server connections cannot be used until uploady is restarted and can read it", path, store.Describe(), err))
	}

	if err := rcconfig.SetConfigPassword(key); err != nil {
		return "", false, false, err
	}
	if isEncrypted {
		// Try it here, where a failure is an error and not the end of the
		// process.
		if _, err := rcconfig.Decrypt(bytes.NewReader(data)); err != nil {
			rcconfig.ClearConfigPassword()
			return lock(fmt.Sprintf("the connections in %s could not be decrypted with the key from %s. Restore the right key, or move the file away and connect to your servers again", path, store.Describe()))
		}
		// Decrypt consumes the key it was given when it fails, and may
		// replace it; set it again for rclone's own load.
		if err := rcconfig.SetConfigPassword(key); err != nil {
			return "", false, false, err
		}
	}
	encryptionMu.Lock()
	encrypted = true
	encryptionMu.Unlock()
	return key, exists && !isEncrypted && !readOnly, false, nil
}

// tidyInterruptedSave puts right what a save of the connections file leaves
// behind if the process ends in the middle of it. rclone writes the new
// file beside the old one as "<name><digits>", moves the old one to
// "<name>.old<digits>", moves the new one into place and removes the old
// one. So:
//
//   - if the file is there, anything left beside it is either unfinished or
//     superseded, and may hold the connections as they were before they
//     were encrypted: it is removed;
//   - if the file is missing and an old one is there, the save ended
//     between the two moves: the old one is put back.
func tidyInterruptedSave(path string) error {
	dir, name := filepath.Split(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	digits := func(s string) bool {
		return s != "" && strings.Trim(s, "0123456789") == ""
	}
	var unfinished, old []string
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), name)
		if !ok || !e.Type().IsRegular() {
			continue
		}
		if suffix, isOld := strings.CutPrefix(rest, ".old"); isOld && digits(suffix) {
			old = append(old, filepath.Join(dir, e.Name()))
		} else if digits(rest) {
			unfinished = append(unfinished, filepath.Join(dir, e.Name()))
		}
	}
	if len(old) == 0 && len(unfinished) == 0 {
		return nil
	}
	_, statErr := os.Lstat(path)
	switch {
	case statErr == nil:
	case errors.Is(statErr, os.ErrNotExist):
		// Put back the most recent old file that has anything in it.
		var best string
		var bestTime time.Time
		for _, p := range old {
			if fi, err := os.Stat(p); err == nil && fi.Size() > 0 && (best == "" || fi.ModTime().After(bestTime)) {
				best, bestTime = p, fi.ModTime()
			}
		}
		if best == "" {
			break
		}
		if err := os.Rename(best, path); err != nil {
			return fmt.Errorf("restoring the connections file after an interrupted save: %w", err)
		}
	default:
		return statErr
	}
	for _, p := range append(old, unfinished...) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("removing what an interrupted save left behind: %w", err)
		}
	}
	return nil
}
