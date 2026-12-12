// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package tomledit

import (
	"os"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

const sample = `# Top comment.
title = "x"

[service]
# how many at once
max_transfers = 4   # keep this comment
log_level = "info"

[rclone]
bwlimit = "off"

[defaults]
exclude = [
  "*.bak",   # backups [not a table]
  "a]b",
]
note = """
[not a table either]
"""
stable_for = "10s"

# First inbox,
# described in two lines.
[[inbox]]
name = "one"
source = "/a"   # where from
destination = "r:a"

[[inbox]]
name = "two"
source = "/b"
destination = "r:b"
exclude = ["x", "y"]

# trailing comment
`

// decode parses TOML text into a generic map, failing the test if it is not
// valid TOML.
func decode(t *testing.T, text string) map[string]any {
	t.Helper()
	var out map[string]any
	if _, err := toml.Decode(text, &out); err != nil {
		t.Fatalf("result is not valid TOML: %v\n%s", err, text)
	}
	return out
}

func inboxes(t *testing.T, text string) []map[string]any {
	t.Helper()
	raw, _ := decode(t, text)["inbox"].([]map[string]any)
	return raw
}

// changedLines returns the lines that are in exactly one of the two texts.
func changedLines(a, b string) (removed, added []string) {
	count := map[string]int{}
	for _, line := range strings.Split(a, "\n") {
		count[line]++
	}
	for _, line := range strings.Split(b, "\n") {
		if count[line] > 0 {
			count[line]--
		} else {
			added = append(added, line)
		}
	}
	for line, n := range count {
		for ; n > 0; n-- {
			removed = append(removed, line)
		}
	}
	return removed, added
}

func TestSetExistingKeyKeepsEverythingElse(t *testing.T) {
	out, err := Set(sample, Plain("service"), "max_transfers", Int(8))
	if err != nil {
		t.Fatal(err)
	}
	removed, added := changedLines(sample, out)
	if len(removed) != 1 || len(added) != 1 || added[0] != "max_transfers = 8 # keep this comment" {
		t.Errorf("unexpected change: -%q +%q", removed, added)
	}
	if got := decode(t, out)["service"].(map[string]any)["max_transfers"]; got != int64(8) {
		t.Errorf("max_transfers = %v", got)
	}
}

func TestSetAddsKeyAndTable(t *testing.T) {
	out, err := Set(sample, Plain("rclone"), "config", String("/x/rclone.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if got := decode(t, out)["rclone"].(map[string]any); got["config"] != "/x/rclone.conf" || got["bwlimit"] != "off" {
		t.Errorf("rclone table = %v", got)
	}
	if _, added := changedLines(sample, out); len(added) != 1 {
		t.Errorf("more than one line was added: %q", added)
	}

	// A table that does not exist is created before the array of tables,
	// not inside its last element.
	out, err = Set(sample, Plain("rclone.options"), "timeout", String("2m"))
	if err != nil {
		t.Fatal(err)
	}
	parsed := decode(t, out)
	if got := parsed["rclone"].(map[string]any)["options"].(map[string]any)["timeout"]; got != "2m" {
		t.Errorf("rclone.options.timeout = %v", got)
	}
	if list := inboxes(t, out); len(list) != 2 || list[1]["name"] != "two" || len(list[1]) != 4 {
		t.Errorf("inboxes were disturbed: %v", list)
	}
	if strings.Index(out, "[rclone.options]") > strings.Index(out, "# First inbox,") {
		t.Error("the new table was placed after the comment of the first inbox")
	}
}

func TestSetMultiLineValue(t *testing.T) {
	out, err := Set(sample, Plain("defaults"), "exclude", Strings([]string{"*.iso"}))
	if err != nil {
		t.Fatal(err)
	}
	defaults := decode(t, out)["defaults"].(map[string]any)
	if list := defaults["exclude"].([]any); len(list) != 1 || list[0] != "*.iso" {
		t.Errorf("exclude = %v", defaults["exclude"])
	}
	// The values after the replaced multi-line array are intact.
	if defaults["stable_for"] != "10s" || !strings.Contains(defaults["note"].(string), "[not a table either]") {
		t.Errorf("following keys were damaged: %v", defaults)
	}
}

func TestArrayElements(t *testing.T) {
	// Set a key in the second element only.
	out, err := Set(sample, Element("inbox", 1), "paused", Bool(true))
	if err != nil {
		t.Fatal(err)
	}
	list := inboxes(t, out)
	if list[1]["paused"] != true || list[0]["paused"] != nil {
		t.Errorf("paused was set in the wrong element: %v", list)
	}
	// Replace a key that exists in both, in the first only, keeping its
	// comment.
	out, err = Set(out, Element("inbox", 0), "source", String("/new"))
	if err != nil {
		t.Fatal(err)
	}
	list = inboxes(t, out)
	if list[0]["source"] != "/new" || list[1]["source"] != "/b" || !strings.Contains(out, `source = "/new" # where from`) {
		t.Errorf("source was not replaced in place: %v", list)
	}
	out, err = Unset(out, Element("inbox", 1), "exclude")
	if err != nil {
		t.Fatal(err)
	}
	if list = inboxes(t, out); list[1]["exclude"] != nil || list[1]["paused"] != true {
		t.Errorf("unset failed: %v", list[1])
	}
	if _, err := Set(sample, Element("inbox", 2), "paused", Bool(true)); err == nil {
		t.Error("setting a key in a missing element must fail")
	}
}

func TestAppendAndRemove(t *testing.T) {
	out := Append(sample, "inbox", []string{`name = ` + String("three"), `source = ` + String(`/c "quoted" \ path`), `destination = "r:c"`})
	list := inboxes(t, out)
	if len(list) != 3 || list[2]["name"] != "three" || list[2]["source"] != `/c "quoted" \ path` {
		t.Fatalf("append failed: %v", list)
	}
	if !strings.Contains(out, "# trailing comment") || !strings.HasPrefix(out, sample[:len(sample)-1]) {
		t.Error("append changed existing text")
	}

	// Removing the first element takes its comment block with it and
	// nothing else.
	out, err := Remove(out, Element("inbox", 0))
	if err != nil {
		t.Fatal(err)
	}
	list = inboxes(t, out)
	if len(list) != 2 || list[0]["name"] != "two" || list[1]["name"] != "three" {
		t.Fatalf("remove failed: %v", list)
	}
	if strings.Contains(out, "First inbox") || strings.Contains(out, "where from") {
		t.Error("the comment of the removed element was left behind")
	}
	if !strings.Contains(out, "# trailing comment") || !strings.Contains(out, "# how many at once") {
		t.Error("an unrelated comment was removed")
	}
	if strings.Contains(out, "\n\n\n") {
		t.Error("removal left a gap of several blank lines")
	}
	if decode(t, out)["defaults"].(map[string]any)["stable_for"] != "10s" {
		t.Error("the table before the removed element was damaged")
	}
	if _, err := Remove(out, Element("inbox", 5)); err == nil {
		t.Error("removing a missing element must fail")
	}

	// Remove the rest; appending to a document without elements works.
	out, _ = Remove(out, Element("inbox", 0))
	out, _ = Remove(out, Element("inbox", 0))
	if len(inboxes(t, out)) != 0 {
		t.Fatal("elements left")
	}
	out = Append(out, "inbox", []string{`name = "again"`})
	if list := inboxes(t, out); len(list) != 1 || list[0]["name"] != "again" {
		t.Errorf("append after removing all: %v", list)
	}
	if got := Append("", "inbox", []string{`name = "first"`}); len(inboxes(t, got)) != 1 {
		t.Error("append to an empty document failed")
	}
}

func TestStringEscaping(t *testing.T) {
	for _, s := range []string{"plain", `quote " and \ backslash`, "tab\tnewline\n", "ünïcödé 日本", "\x01\x7f"} {
		var out struct{ V string }
		if _, err := toml.Decode("v = "+String(s), &out); err != nil || out.V != s {
			t.Errorf("String(%q) round trip = %q, %v", s, out.V, err)
		}
	}
}

// The shipped example configuration, which is mostly comments, survives
// edits with every comment in place.
func TestExampleConfigurationKeepsItsComments(t *testing.T) {
	data, err := os.ReadFile("../../examples/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	original := string(data)
	comments := strings.Count(original, "#")

	out := Append(original, "inbox", []string{`name = "new"`, `source = "/srv/new"`, `destination = "/mnt/x/new"`})
	out, err = Set(out, Element("inbox", 1), "paused", Bool(true))
	if err != nil {
		t.Fatal(err)
	}
	out, err = Set(out, Plain("service"), "max_transfers", Int(2))
	if err != nil {
		t.Fatal(err)
	}
	out, err = Set(out, Plain("defaults"), "verify", String("sample"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out, "#"); got != comments {
		t.Errorf("the edits changed the number of comment characters from %d to %d", comments, got)
	}
	parsed := decode(t, out)
	if parsed["service"].(map[string]any)["max_transfers"] != int64(2) || parsed["defaults"].(map[string]any)["verify"] != "sample" {
		t.Errorf("settings were not applied: %v %v", parsed["service"], parsed["defaults"])
	}
	list := inboxes(t, out)
	if len(list) != 4 || list[1]["paused"] != true || list[3]["name"] != "new" {
		t.Errorf("inboxes = %v", list)
	}
	removed, _ := changedLines(original, out)
	if len(removed) != 0 {
		t.Errorf("lines were lost: %q", removed)
	}
}
