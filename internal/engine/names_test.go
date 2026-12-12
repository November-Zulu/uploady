// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package engine

import (
	"strings"
	"testing"
	"time"
)

func TestConflictName(t *testing.T) {
	const sum = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cases := map[string]string{
		"report.pdf":                        "report.conflict-0123456789ab.pdf",
		"dir/sub/report.pdf":                "dir/sub/report.conflict-0123456789ab.pdf",
		"archive.tar.gz":                    "archive.tar.conflict-0123456789ab.gz",
		"README":                            "README.conflict-0123456789ab",
		".bashrc":                           ".bashrc.conflict-0123456789ab",
		"dir.d/noext":                       "dir.d/noext.conflict-0123456789ab",
		"a.this-is-not-really-an-extension": "a.this-is-not-really-an-extension.conflict-0123456789ab",
	}
	for in, want := range cases {
		if got := conflictName(in, sum); got != want {
			t.Errorf("conflictName(%q) = %q, want %q", in, got, want)
		}
	}
	// Deterministic, and different content gives a different name.
	if conflictName("a.txt", sum) != conflictName("a.txt", sum) {
		t.Error("conflictName is not deterministic")
	}
	if conflictName("a.txt", sum) == conflictName("a.txt", strings.Repeat("f", 64)) {
		t.Error("different content maps to the same conflict name")
	}
}

func TestDestNameNormalisesUnicode(t *testing.T) {
	nfd := "cafe\u0301.txt" // e + combining acute accent
	nfc := "caf\u00e9.txt"
	if destName(nfd) != nfc || destName(nfc) != nfc {
		t.Errorf("destName does not normalise to NFC: %q, %q", destName(nfd), destName(nfc))
	}
	if destName("dir/sub/plain.txt") != "dir/sub/plain.txt" {
		t.Error("destName changed a plain name")
	}
}

func TestQuarantineName(t *testing.T) {
	a := quarantineName("inbox", "a/b")
	if len(a) != 32 || strings.ContainsAny(a, "/.") {
		t.Errorf("unexpected quarantine name %q", a)
	}
	if a != quarantineName("inbox", "a/b") {
		t.Error("quarantineName is not deterministic")
	}
	// The separator makes ("ab", "c") and ("a", "bc") distinct.
	if quarantineName("ab", "c") == quarantineName("a", "bc") {
		t.Error("quarantine names collide")
	}
}

func TestBackoff(t *testing.T) {
	lo, hi := time.Second, time.Minute
	prev := time.Duration(0)
	for attempt := 1; attempt <= 12; attempt++ {
		var sum time.Duration
		for range 200 {
			d := backoff(attempt, lo, hi)
			if d < time.Duration(float64(lo)*0.79) || d > time.Duration(float64(hi)*1.21) {
				t.Fatalf("backoff(%d) = %v, outside [%v, %v] with jitter", attempt, d, lo, hi)
			}
			sum += d
		}
		mean := sum / 200
		if attempt <= 6 && mean < prev {
			t.Errorf("backoff does not grow: attempt %d mean %v < %v", attempt, mean, prev)
		}
		prev = mean
	}
	if d := backoff(1000, lo, hi); d > time.Duration(float64(hi)*1.21) {
		t.Errorf("backoff is not capped: %v", d)
	}
}
