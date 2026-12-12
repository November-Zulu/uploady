// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

//go:build !darwin

package keystore

// Keychain is only available on macOS.
func Keychain(_, _ string) Store { return unsupported{} }

type unsupported struct{}

func (unsupported) Get() (string, error)    { return "", ErrUnsupported }
func (unsupported) Create() (string, error) { return "", ErrUnsupported }
func (unsupported) Describe() string        { return "the Keychain (macOS only)" }
