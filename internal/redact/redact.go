// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

// Package redact removes credentials from text before it is logged or
// served by the status API.
package redact

import (
	"regexp"
	"strings"
)

var (
	// The key of a key=value or key: value pair, as found in URLs,
	// connection strings, JSON and error messages, up to where the value
	// starts. Whether the key names a credential is decided word by word,
	// see sensitive.
	keyRe = regexp.MustCompile(`([A-Za-z0-9_.-]+)["']?\s*[=:]\s*`)
	// The value that follows. A quoted value ends at its closing quote,
	// not at a quote escaped inside it.
	valueRe = regexp.MustCompile(`^(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^\s&,;'"]+)`)
	// user:password@host in URLs. The password ends at the last "@" before
	// the host, so that one containing an "@" is masked whole.
	userinfoRe = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+):([^\s/]+)@`)
	// Authorization header values.
	bearerRe = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[a-z0-9._~+/=-]{8,}`)
	// The words of a key such as "secretAccessKey" or "X-Amz-Signature".
	wordRe = regexp.MustCompile(`[A-Z]+[a-z0-9]*|[a-z0-9]+`)
)

// credentialWords are the words that make a key the name of a credential.
// They are compared with the whole words of a key, so that "sig" matches
// "sig" and "url_sig" but not "signal" or "design".
var credentialWords = map[string]bool{
	"pass": true, "password": true, "passwd": true, "passphrase": true, "pwd": true,
	"secret": true, "token": true, "key": true, "apikey": true,
	"signature": true, "sig": true, "sas": true,
	"auth": true, "authorization": true, "credential": true, "credentials": true,
	"bearer": true, "session": true, "cookie": true,
}

// sensitive reports whether key names a credential.
func sensitive(key string) bool {
	for _, word := range wordRe.FindAllString(key, -1) {
		if credentialWords[strings.ToLower(word)] {
			return true
		}
	}
	return false
}

const mask = "REDACTED"

// String masks anything in s that looks like a credential.
func String(s string) string {
	if s == "" {
		return s
	}
	s = userinfoRe.ReplaceAllString(s, "${1}:"+mask+"@")
	s = bearerRe.ReplaceAllString(s, "${1} "+mask)
	return maskValues(s)
}

// maskValues masks the value of every pair whose key names a credential.
// Keys are looked for one by one and not as whole pairs, because the value
// of one pair can contain the next: in "connect: password=x" the value of
// "connect" is the pair that matters.
func maskValues(s string) string {
	var out strings.Builder
	done := 0 // s[:done] has been written
	for _, m := range keyRe.FindAllStringSubmatchIndex(s, -1) {
		start, end := m[0], m[1]
		if start < done || !sensitive(s[m[2]:m[3]]) {
			continue
		}
		value := valueRe.FindString(s[end:])
		if value == "" {
			continue
		}
		out.WriteString(s[done:end])
		out.WriteString(mask)
		done = end + len(value)
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}

// Remote returns a destination specification that is safe to display. A
// connection string such as ":s3,access_key_id=X,secret_access_key=Y:bucket"
// carries its parameters inline; they are removed entirely.
func Remote(spec string) string {
	if !strings.HasPrefix(spec, ":") {
		// "name:path" or a local path. A named remote can also carry
		// inline parameters: "name,key=value:path".
		colon := strings.Index(spec, ":")
		comma := strings.Index(spec, ",")
		if colon >= 0 && comma >= 0 && comma < colon {
			return spec[:comma] + ",…" + spec[colon:]
		}
		if comma >= 0 {
			// Not a form that is known to be harmless.
			return String(spec)
		}
		return spec
	}
	rest := spec[1:]
	comma := strings.Index(rest, ",")
	colon := strings.LastIndex(rest, ":")
	switch {
	case comma < 0:
		return spec
	case colon < comma:
		// Parameters without the colon that ends them: not a valid
		// destination, but it may be shown in the message that says so.
		return ":" + rest[:comma] + ",…"
	}
	return ":" + rest[:comma] + ",…" + rest[colon:]
}
