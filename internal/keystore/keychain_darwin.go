// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

//go:build darwin

package keystore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Keychain returns a store that keeps the key as a generic password in the
// default Keychain of the user, which is the login Keychain unless the user
// has made another one the default, under the given service and account
// names.
//
// The Keychain is reached through /usr/bin/security, the tool macOS ships
// for it. That makes "security" the program the Keychain trusts with the
// item, which matters for a background service: the item stays readable
// without a prompt when the service program itself is replaced by an
// update. The key is handed to the tool on its standard input, never as a
// command line argument, where other processes could see it.
func Keychain(service, account string) Store {
	return keychain{service: service, account: account}
}

type keychain struct{ service, account string }

// securityTool is a variable for the tests.
var securityTool = "/usr/bin/security"

// keychainTimeout bounds every call of the tool. A locked Keychain makes
// the tool wait for a password dialog that a background service may never
// get an answer to; the service has to start regardless.
var keychainTimeout = 15 * time.Second

// tool prepares a call of the security tool that ends after
// keychainTimeout at the latest.
func tool(args ...string) (*exec.Cmd, context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), keychainTimeout)
	cmd := exec.CommandContext(ctx, securityTool, args...)
	// Do not wait for output of a tool that had to be stopped.
	cmd.WaitDelay = time.Second
	return cmd, ctx, cancel
}

// failure describes a failed call of the tool: what it printed, or failing
// that the error, and never the key.
func failure(ctx context.Context, err error, printed string, secrets ...string) string {
	if ctx.Err() != nil {
		return fmt.Sprintf("the Keychain did not answer within %s; it may be locked", keychainTimeout)
	}
	text := strings.TrimSpace(printed)
	if text == "" {
		text = err.Error()
	}
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "(the key)")
		}
	}
	return text
}

// Exit codes of the security tool.
const (
	exitNotFound  = 44
	exitDuplicate = 45
)

func (k keychain) Describe() string {
	return fmt.Sprintf("the Keychain item %q (account %q)", k.service, k.account)
}

func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func (k keychain) Get() (string, error) {
	cmd, ctx, cancel := tool("find-generic-password", "-s", k.service, "-a", k.account, "-w")
	defer cancel()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() == nil && exitCode(err) == exitNotFound {
			return "", ErrNotFound
		}
		// What the tool printed on its standard output would be the key.
		return "", fmt.Errorf("reading the Keychain: %s", failure(ctx, err, stderr.String(), strings.TrimSpace(string(out))))
	}
	key := strings.TrimSpace(string(out))
	if key == "" {
		return "", ErrNotFound
	}
	return key, nil
}

func (k keychain) Create() (string, error) {
	key, err := NewKey()
	if err != nil {
		return "", err
	}
	// The interactive mode of the tool takes commands on standard input.
	// The key is base64, so it needs no quoting; the names are quoted.
	command := fmt.Sprintf("add-generic-password -s %s -a %s -l %s -j %s -w %s\n",
		quote(k.service), quote(k.account), quote("Uploady connections key"),
		quote("Encrypts the server connections saved by Uploady. Without it they have to be entered again."), key)
	cmd, ctx, cancel := tool("-i")
	defer cancel()
	cmd.Stdin = strings.NewReader(command)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		if ctx.Err() == nil && exitCode(err) == exitDuplicate {
			return "", errors.New("a key is already stored in the Keychain")
		}
		// The tool may repeat a command it does not accept, and the
		// command contains the key.
		return "", fmt.Errorf("writing to the Keychain: %s", failure(ctx, err, output.String(), key))
	}
	// Read it back: what protects the connections must be retrievable.
	stored, err := k.Get()
	if err != nil {
		return "", fmt.Errorf("the key could not be read back from the Keychain: %w", err)
	}
	if stored != key {
		return "", errors.New("the Keychain returned a different key than was stored")
	}
	return key, nil
}

// Delete removes the item. It is used by tests.
func (k keychain) Delete() error {
	cmd, ctx, cancel := tool("delete-generic-password", "-s", k.service, "-a", k.account)
	defer cancel()
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil && (ctx.Err() != nil || exitCode(err) != exitNotFound) {
		return fmt.Errorf("removing from the Keychain: %s", failure(ctx, err, output.String()))
	}
	return nil
}

// quote quotes s for the command language of the security tool.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", " ").Replace(s) + `"`
}
