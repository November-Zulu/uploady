// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

const minimal = `
[[inbox]]
name = "docs"
source = "/srv/inbox/docs"
destination = "remote:docs"
`

func TestDefaults(t *testing.T) {
	cfg, err := Parse(`
[service]
state_dir = "/var/lib/uploady"
` + minimal)
	if err != nil {
		t.Fatal(err)
	}
	in := cfg.Inboxes[0]
	// Strict verification and the content rehash before deletion are the
	// defaults; so is never overwriting.
	if in.Verify != VerifyStrict || in.SourceRecheck != RecheckRehash || in.OnConflict != ConflictRename {
		t.Errorf("unsafe defaults: %+v", in.Settings)
	}
	if !in.Watch || !in.DefaultExcludes || in.StableFor.D() != 10*time.Second || in.RescanInterval.D() != 5*time.Minute {
		t.Errorf("unexpected defaults: %+v", in.Settings)
	}
	if cfg.Service.StatusSocket != "/var/lib/uploady/uploady.sock" || cfg.Service.MaxTransfers != 4 {
		t.Errorf("unexpected service defaults: %+v", cfg.Service)
	}
}

func TestInheritanceAndOverride(t *testing.T) {
	cfg, err := Parse(`
[service]
state_dir = "/var/lib/uploady"

[defaults]
stable_for = "30s"
verify = "download"
exclude = ["*.bak"]

[[inbox]]
name = "a"
source = "/srv/a"
destination = "remote:a"

[[inbox]]
name = "b"
source = "/srv/b"
destination = "/mnt/nas/b"
stable_for = "1s"
on_conflict = "hold"
exclude = ["*.iso"]
`)
	if err != nil {
		t.Fatal(err)
	}
	a, b := cfg.Inboxes[0], cfg.Inboxes[1]
	if a.StableFor.D() != 30*time.Second || a.Verify != VerifyDownload || len(a.Exclude) != 1 || a.Exclude[0] != "*.bak" {
		t.Errorf("inbox a did not inherit the defaults: %+v", a.Settings)
	}
	if b.StableFor.D() != time.Second || b.OnConflict != ConflictHold || b.Verify != VerifyDownload || b.Exclude[0] != "*.iso" {
		t.Errorf("inbox b did not override: %+v", b.Settings)
	}
	if a.OnConflict != ConflictRename {
		t.Errorf("an override leaked into another inbox")
	}
}

func TestValidation(t *testing.T) {
	cases := map[string]string{
		"unknown key":          minimal + `stabel_for = "1s"`,
		"unknown section":      "[servce]\nx = 1\n" + minimal,
		"bad verify":           minimal + `verify = "none"`,
		"bad recheck":          minimal + `source_recheck = "never"`,
		"overwrite not a mode": minimal + `on_conflict = "overwrite"`,
		"bad duration":         minimal + `stable_for = "soon"`,
		"relative source":      "[[inbox]]\nname = \"x\"\nsource = \"relative/dir\"\ndestination = \"r:\"",
		"missing destination":  "[[inbox]]\nname = \"x\"\nsource = \"/a\"",
		"relative destination": "[[inbox]]\nname = \"x\"\nsource = \"/a\"\ndestination = \"gdrive\"",
		"relative state dir":   "[service]\nstate_dir = \"state\"\n" + minimal,
		"bad name":             "[[inbox]]\nname = \"has space\"\nsource = \"/a\"\ndestination = \"r:\"",
		"duplicate name":       minimal + minimal,
		"nested sources":       minimal + "[[inbox]]\nname = \"n\"\nsource = \"/srv/inbox/docs/sub\"\ndestination = \"r:\"",
		"same source":          minimal + "[[inbox]]\nname = \"n\"\nsource = \"/srv/inbox/docs\"\ndestination = \"r:\"",
		"dest inside source":   "[[inbox]]\nname = \"x\"\nsource = \"/a\"\ndestination = \"/a/out\"",
		"source inside dest":   "[[inbox]]\nname = \"x\"\nsource = \"/a/in\"\ndestination = \"/a\"",
		"state in source":      "[service]\nstate_dir = \"/srv/inbox/docs/.state\"\n" + minimal,
		"no watch no rescan":   minimal + "watch = false\nrescan_interval = \"0s\"",
		"zero transfers":       minimal + "transfers = 0",
		"public status listen": "[service]\nstatus_listen = \"0.0.0.0:7878\"\n" + minimal,
		"routable status addr": "[service]\nstatus_listen = \"192.168.1.5:7878\"\n" + minimal,
		"unsafe rclone option": "[rclone.options]\nignore_checksum = true\n" + minimal,
		"retry max below min":  minimal + "retry_min = \"10s\"\nretry_max = \"1s\"",
	}
	for name, text := range cases {
		if _, err := Parse(text); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	ok := map[string]string{
		"loopback listen":    "[service]\nstatus_listen = \"127.0.0.1:7878\"\n" + minimal,
		"localhost listen":   "[service]\nstatus_listen = \"localhost:7878\"\n" + minimal,
		"safe rclone option": "[rclone.options]\nlow_level_retries = 5\ntimeout = \"2m\"\n" + minimal,
		"socket off":         "[service]\nstatus_socket = \"off\"\n" + minimal,
		"no inbox yet":       "[service]\nstate_dir = \"/x\"\n",
		"sample verify":      minimal + "verify = \"sample\"\npaused = true\n",
	}
	for name, text := range ok {
		if _, err := Parse(text); err != nil {
			t.Errorf("%s: unexpected error: %v", name, err)
		}
	}
}

func TestErrorsAreCollected(t *testing.T) {
	_, err := Parse(minimal + "verify = \"x\"\non_conflict = \"y\"\ntransfers = 0\n")
	if err == nil || strings.Count(err.Error(), "\n") < 2 {
		t.Errorf("expected all problems to be reported at once, got: %v", err)
	}
}

func TestIsLocalDestination(t *testing.T) {
	local := []string{"/mnt/nas/in", "~/uploads", "./rel", "relative/dir", "gdrive"}
	remote := []string{"gdrive:photos", "s3:bucket/path", ":s3,provider=AWS:bucket", "remote:"}
	for _, d := range local {
		if !IsLocalDestination(d) {
			t.Errorf("%q should be local", d)
		}
	}
	for _, d := range remote {
		if IsLocalDestination(d) {
			t.Errorf("%q should be remote", d)
		}
	}
}

// The example configuration that is shipped and installed must be valid.
func TestExampleConfigIsValid(t *testing.T) {
	t.Setenv("HOME", "/home/example")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("UPLOADY_STATE_DIR", "")
	cfg, err := Load("../../examples/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Inboxes) != 3 {
		t.Fatalf("example has %d inboxes, want 3", len(cfg.Inboxes))
	}
	docs, camera, nas := cfg.Inboxes[0], cfg.Inboxes[1], cfg.Inboxes[2]
	if docs.Source != "/home/example/Inbox/documents" || docs.Destination != "nas:home/Inbox/documents" {
		t.Errorf("unexpected first inbox: %+v", docs)
	}
	// Everything that is commented out in the example claims to be the
	// default; the inbox without overrides must therefore equal them.
	if !reflect.DeepEqual(docs.Settings, withExclude(DefaultSettings(), []string{})) && !reflect.DeepEqual(docs.Settings, DefaultSettings()) {
		t.Errorf("first inbox does not carry the defaults: %+v", docs.Settings)
	}
	if camera.StableFor.D() != 30*time.Second || camera.Transfers != 4 || len(camera.Exclude) != 2 {
		t.Errorf("unexpected camera inbox: %+v", camera.Settings)
	}
	if nas.OnConflict != ConflictHold || !IsLocalDestination(nas.Destination) {
		t.Errorf("unexpected nas inbox: %+v", nas)
	}
}

func withExclude(s Settings, exclude []string) Settings {
	s.Exclude = exclude
	return s
}
