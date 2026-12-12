// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package keystore keeps the key that encrypts the saved server connections
// somewhere other than next to them: in the macOS Keychain.
package keystore

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ErrNotFound is returned by Get when no key has been stored yet.
var ErrNotFound = errors.New("no key stored")

// ErrUnsupported is returned where there is no key store for the platform.
var ErrUnsupported = errors.New("no key store is available on this system")

// Store holds one secret key.
type Store interface {
	// Get returns the stored key, or ErrNotFound.
	Get() (string, error)
	// Create generates a new random key, stores it and returns it. It
	// fails rather than replace a key that is already stored.
	Create() (string, error)
	// Describe says where the key is kept, for messages.
	Describe() string
}

// NewKey returns a new random key of 256 bits, as text.
func NewKey() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// File returns a store that keeps the key in a file readable by its owner
// only. It exists for tests and for systems without a Keychain where an
// operator accepts keeping the key in a file elsewhere than the data.
func File(path string) Store { return fileStore(path) }

type fileStore string

func (f fileStore) Describe() string { return "the key file " + string(f) }

func (f fileStore) Get() (string, error) {
	data, err := os.ReadFile(string(f))
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", ErrNotFound
	}
	return key, nil
}

func (f fileStore) Create() (string, error) {
	key, err := NewKey()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(string(f)), 0o700); err != nil {
		return "", err
	}
	// O_EXCL: never replace an existing key.
	file, err := os.OpenFile(string(f), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := file.WriteString(key + "\n"); err != nil {
		file.Close()
		return "", err
	}
	return key, file.Close()
}
