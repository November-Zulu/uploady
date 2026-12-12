// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"math/rand/v2"
	"path"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
)

// destName maps the path of a file relative to the inbox onto its name at
// the destination. The directory structure is preserved. Names are
// normalised to Unicode NFC, as rclone's local backend does on macOS, so
// that the same file name maps to the same object whatever normalisation
// form the local filesystem handed out. Two local names that only differ in
// normalisation map to the same destination name and are then kept apart by
// the collision handling.
func destName(rel string) string {
	return norm.NFC.String(rel)
}

// conflictName derives the alternative destination name used when a
// different file already exists at name. It is derived from the content
// hash and nothing else, which makes it deterministic: however often a
// transfer is retried or recovered, the same content maps to the same
// alternative name and is recognised as already delivered.
func conflictName(name, sha256hex string) string {
	dir, base := path.Split(name)
	ext := path.Ext(base)
	// A leading dot does not start an extension, and something as long as
	// a sentence is not one either.
	if ext == base || len(ext) > 16 {
		ext = ""
	}
	stem := strings.TrimSuffix(base, ext)
	tag := sha256hex
	if len(tag) > 12 {
		tag = tag[:12]
	}
	return dir + stem + ".conflict-" + tag + ext
}

// quarantineName is the name a source file is given inside the commit
// quarantine. It is derived from the inbox and path so that recovery can
// match quarantined files to journal records.
func quarantineName(inbox, rel string) string {
	sum := sha256.Sum256([]byte(inbox + "\x00" + rel))
	return hex.EncodeToString(sum[:16])
}

// backoff returns the delay before retry number attempt (1 based):
// exponential between lo and hi, with ±20% jitter so that many failed files
// do not retry in lockstep.
func backoff(attempt int, lo, hi time.Duration) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := lo
	for i := 1; i < attempt && d < hi; i++ {
		d *= 2
	}
	if d > hi {
		d = hi
	}
	jitter := 0.8 + 0.4*rand.Float64() //nolint:gosec // jitter does not need to be unpredictable
	return time.Duration(float64(d) * jitter)
}
