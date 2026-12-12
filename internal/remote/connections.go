// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package remote

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/cache"
	rcconfig "github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configfile"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/fspath"
	"github.com/rclone/rclone/fs/rc"

	"github.com/November-Zulu/uploady/internal/redact"
)

// A connection is a saved rclone remote: a name, the type of storage and
// how to reach it and sign in. Connections live in rclone's configuration
// file, where rclone itself and "rclone config" find them too. Passwords
// are stored there in rclone's obscured form and are never returned by any
// function in this file.

// TypeSMB is the storage type of connections to SMB servers.
const TypeSMB = "smb"

// Connection describes a saved connection, without its secrets.
type Connection struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Host   string `json:"host,omitempty"`
	User   string `json:"user,omitempty"`
	Domain string `json:"domain,omitempty"`
	Port   string `json:"port,omitempty"`
	// Usable is false if this build of uploady does not include the storage
	// backend of the connection.
	Usable bool `json:"usable"`
}

// SMBParams are the settings of a connection to an SMB server.
type SMBParams struct {
	Name     string `json:"name"`
	Host     string `json:"host"`
	User     string `json:"user"`
	Password string `json:"password,omitempty"`
	Domain   string `json:"domain,omitempty"`
	Port     string `json:"port,omitempty"`
}

// ErrNoConnection is returned for a connection name that is not saved.
var ErrNoConnection = errors.New("no such connection")

// ErrConnectionExists is returned when a connection name is taken.
var ErrConnectionExists = errors.New("a connection of this name already exists")

// browseTimeout bounds how long listing a server may take.
const browseTimeout = 30 * time.Second

func describe(name string) Connection {
	get := func(key string) string {
		value, _ := rcconfig.FileGetValue(name, key)
		return value
	}
	c := Connection{Name: name, Type: get("type"), Host: get("host"), User: get("user"), Domain: get("domain"), Port: get("port")}
	_, err := fs.Find(c.Type)
	c.Usable = err == nil
	return c
}

// Connections lists the saved connections.
func Connections() []Connection {
	names := rcconfig.FileSections()
	sort.Strings(names)
	out := make([]Connection, 0, len(names))
	for _, name := range names {
		out = append(out, describe(name))
	}
	return out
}

// GetConnection returns one saved connection.
func GetConnection(name string) (Connection, error) {
	for _, section := range rcconfig.FileSections() {
		if section == name {
			return describe(name), nil
		}
	}
	return Connection{}, fmt.Errorf("%w: %q", ErrNoConnection, name)
}

func (p SMBParams) validate(requireName bool) error {
	if requireName {
		// "." and ".." are valid for rclone and unusable in the path of a
		// request.
		if err := fspath.CheckConfigName(p.Name); err != nil || p.Name == "" || p.Name == "." || p.Name == ".." {
			return errors.New("the connection name may contain letters, digits, spaces, '_', '-', '.', '+' and '@', and must not start with '-' or a space")
		}
	}
	if strings.TrimSpace(p.Host) == "" {
		return errors.New("the server (host) is required")
	}
	if strings.ContainsAny(p.Host, "/\\ ") {
		return errors.New("the server is a host name or address, without smb:// or a share")
	}
	if strings.Contains(strings.TrimSpace(p.Host), ":") && net.ParseIP(strings.TrimSpace(p.Host)) == nil {
		return errors.New("the server is a host name or address; the port goes in its own field")
	}
	if p.Port != "" {
		if n, err := strconv.Atoi(p.Port); err != nil || n < 1 || n > 65535 {
			return errors.New("the port is a number from 1 to 65535")
		}
	}
	// What the connections file cannot hold is refused here: it would
	// otherwise be left out of the saved connection without a word.
	for field, value := range map[string]string{"server": p.Host, "user name": p.User, "domain": p.Domain} {
		if err := configfile.CheckValue(value); err != nil || strings.ContainsAny(value, "\r\n\x00") {
			return fmt.Errorf("the %s contains characters that cannot be saved (line breaks, or text such as %%(name)s)", field)
		}
	}
	if strings.ContainsAny(p.Password, "\r\n\x00") {
		return errors.New("the password contains a line break")
	}
	return nil
}

func (p SMBParams) params(obscured bool) rc.Params {
	out := rc.Params{"host": strings.TrimSpace(p.Host)}
	if p.User != "" {
		out["user"] = p.User
	}
	if p.Domain != "" {
		out["domain"] = p.Domain
	}
	if p.Port != "" {
		out["port"] = p.Port
	}
	if p.Password != "" {
		if obscured {
			out["pass"] = obscure.MustObscure(p.Password)
		} else {
			out["pass"] = p.Password
		}
	}
	return out
}

// CreateSMB saves a new connection to an SMB server.
func CreateSMB(ctx context.Context, p SMBParams) error {
	if err := p.validate(true); err != nil {
		return err
	}
	return mutate(p.Name, func() error {
		if _, err := GetConnection(p.Name); err == nil {
			return fmt.Errorf("%w: %q", ErrConnectionExists, p.Name)
		}
		_, err := rcconfig.CreateRemote(ctx, p.Name, TypeSMB, p.params(false), rcconfig.UpdateRemoteOpt{
			NonInteractive: true,
			Obscure:        true, // the password arrives in plain text and is obscured for storage
			NoOutput:       true,
		})
		cache.ClearConfig(p.Name)
		if err != nil {
			return errors.New(redact.String(err.Error()))
		}
		return nil
	})
}

// UpdateSMB changes a saved connection to an SMB server. An empty password
// keeps the saved one.
func UpdateSMB(ctx context.Context, name string, p SMBParams) error {
	return mutate(name, func() error {
		existing, err := GetConnection(name)
		if err != nil {
			return err
		}
		if existing.Type != TypeSMB {
			return fmt.Errorf("connection %q is of type %q, not an SMB connection", name, existing.Type)
		}
		if err := p.validate(false); err != nil {
			return err
		}
		params := p.params(false)
		// Fields that were cleared have to be removed, not left as they were.
		for key, value := range map[string]string{"user": p.User, "domain": p.Domain, "port": p.Port} {
			if value == "" {
				params[key] = ""
			}
		}
		_, err = rcconfig.UpdateRemote(ctx, name, params, rcconfig.UpdateRemoteOpt{NonInteractive: true, Obscure: true, NoOutput: true})
		// Forget cached handles that still hold the old settings.
		cache.ClearConfig(name)
		if err != nil {
			return errors.New(redact.String(err.Error()))
		}
		return nil
	})
}

// DeleteConnection removes a saved connection.
func DeleteConnection(name string) error {
	return mutate(name, func() error {
		if _, err := GetConnection(name); err != nil {
			return err
		}
		rcconfig.DeleteRemote(name)
		cache.ClearConfig(name)
		return nil
	})
}

// TrySMB connects to an SMB server with settings that are not saved, and
// returns the names of its shares. It is how a connection is tested before
// it is created.
func TrySMB(ctx context.Context, p SMBParams) ([]string, error) {
	if err := p.validate(false); err != nil {
		return nil, err
	}
	info, err := fs.Find(TypeSMB)
	if err != nil {
		return nil, err
	}
	settings := configmap.Simple{}
	for key, value := range p.params(true) {
		settings[key] = fmt.Sprint(value)
	}
	ctx, cancel := context.WithTimeout(ctx, browseTimeout)
	defer cancel()
	// The settings take the place of a section of the configuration file;
	// defaults come from the backend.
	f, err := info.NewFs(ctx, "uploady-probe", "", fs.ConfigMap(info.Prefix, info.Options, "", settings))
	if err != nil {
		return nil, errors.New(redact.String(err.Error()))
	}
	return listDirs(ctx, f, "")
}

// ListFolders lists the folders at path on a saved connection. For an SMB
// connection the folders at the top are its shares.
func ListFolders(ctx context.Context, name, path string) ([]string, error) {
	f, err := connectionFs(ctx, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, browseTimeout)
	defer cancel()
	return listDirs(ctx, f, strings.Trim(path, "/"))
}

// MakeFolder creates the folder path on a saved connection, with its
// parents. On an SMB connection it has to be below a share.
func MakeFolder(ctx context.Context, name, path string) error {
	path = strings.Trim(path, "/")
	if path == "" {
		return errors.New("a folder path is required")
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("%q is not a valid folder path", path)
		}
	}
	f, err := connectionFs(ctx, name)
	if err != nil {
		return err
	}
	if describe(name).Type == TypeSMB && !strings.Contains(path, "/") {
		return errors.New("a share cannot be created; choose a folder inside an existing share")
	}
	ctx, cancel := context.WithTimeout(ctx, browseTimeout)
	defer cancel()
	if err := f.Mkdir(ctx, path); err != nil {
		return errors.New(redact.String(err.Error()))
	}
	return nil
}

// connectionFs opens the top of a saved connection. Handles are cached by
// rclone for a few minutes, which makes browsing a folder tree cheap.
func connectionFs(ctx context.Context, name string) (fs.Fs, error) {
	c, err := GetConnection(name)
	if err != nil {
		return nil, err
	}
	if !c.Usable {
		return nil, fmt.Errorf("connection %q is of type %q, which this build of uploady does not include", name, c.Type)
	}
	ctx, cancel := context.WithTimeout(ctx, browseTimeout)
	defer cancel()
	f, err := cache.Get(ctx, name+":")
	if err != nil {
		return nil, errors.New(redact.String(err.Error()))
	}
	return f, nil
}

func listDirs(ctx context.Context, f fs.Fs, dir string) ([]string, error) {
	entries, err := f.List(ctx, dir)
	if err != nil {
		if errors.Is(err, fs.ErrorDirNotFound) {
			return nil, fmt.Errorf("folder %q does not exist", dir)
		}
		return nil, errors.New(redact.String(err.Error()))
	}
	names := []string{}
	for _, entry := range entries {
		if _, isDir := entry.(fs.Directory); isDir {
			remote := entry.Remote()
			names = append(names, remote[strings.LastIndex(remote, "/")+1:])
		}
	}
	sort.Slice(names, func(a, b int) bool { return strings.ToLower(names[a]) < strings.ToLower(names[b]) })
	return names, nil
}
