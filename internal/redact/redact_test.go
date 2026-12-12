// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package redact

import (
	"strings"
	"testing"
)

func TestString(t *testing.T) {
	secrets := []string{
		`Get "https://example.com/upload?X-Amz-Signature=0123456789abcdef&partNumber=3": EOF`,
		`failed to auth: access_token=ya29.SECRETVALUE expired`,
		`couldn't connect: password = "hunter2hunter2"`,
		`sftp://backup:Sup3rS3cret@nas.local:22/inbox: dial failed`,
		`Authorization: Bearer abcdefghijklmnop.qrstuvwxyz`,
		`secret_access_key=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY`,
		`client_secret: 9f8e7d6c5b4a`,
		// A quote escaped inside a quoted value does not end it.
		`{"name": "nas", "password": "abc\"TAILOFSECRET", "host": "h"}`,
		// A password with an "@" in it.
		`smb://user:p@ssw0rd-tail@host/share: no route`,
		`{"clientSecret":"camelCaseSecret"}`,
		`security: add-generic-password -w c2VjcmV0c2VjcmV0 failed, key: c2VjcmV0c2VjcmV0`,
	}
	leaks := []string{"0123456789abcdef", "ya29.SECRETVALUE", "hunter2hunter2", "Sup3rS3cret", "abcdefghijklmnop", "wJalrXUtnFEMI", "9f8e7d6c5b4a",
		"TAILOFSECRET", "ssw0rd-tail", "camelCaseSecret", "failed, key: c2Vj"}
	for i, in := range secrets {
		out := String(in)
		if strings.Contains(out, leaks[i]) {
			t.Errorf("secret leaked: %q -> %q", in, out)
		}
		if !strings.Contains(out, "REDACTED") {
			t.Errorf("nothing was masked in %q", in)
		}
	}
	// Ordinary messages pass through untouched.
	for _, in := range []string{
		"upload: connection reset by peer",
		"file sub/dir/report.pdf changed during transfer",
		"directory not found",
		"",
		// Words that merely contain the name of a credential.
		"signal: terminated",
		"design: draft, assign: nobody, keyboard: us, bypass: no, passes: 3",
		"host: nas.local, port: 445, authority=none, tokens: 12",
		`{"name": "nas", "host": "nas.local"}`,
		"time=2026-12-12T18:09:33 level=INFO msg=started",
	} {
		if out := String(in); out != in {
			t.Errorf("%q was changed to %q", in, out)
		}
	}
}

func TestRemote(t *testing.T) {
	cases := map[string]string{
		"gdrive:photos/inbox": "gdrive:photos/inbox",
		"/mnt/nas/inbox":      "/mnt/nas/inbox",
		":s3,access_key_id=AKIA123,secret_access_key=abc/def:bucket/path": ":s3,…:bucket/path",
		"myremote,chunk_size=5M,key=sekrit:dir":                           "myremote,…:dir",
		":memory:":                                                        ":memory:",
		// Parameters without the colon that ends them.
		":smb,pass=SECRET":         ":smb,…",
		":smb,host=h,pass=SECRET":  ":smb,…",
		"remote,pass=SECRET":       "remote,pass=REDACTED",
		"/mnt/nas/in,box":          "/mnt/nas/in,box",
		":s3,secret_access_key=a:": ":s3,…:",
	}
	for in, want := range cases {
		if got := Remote(in); got != want {
			t.Errorf("Remote(%q) = %q, want %q", in, got, want)
		}
	}
}
