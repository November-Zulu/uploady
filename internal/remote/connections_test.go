// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package remote

import "testing"

// What cannot be saved, or would be saved as something else, is refused.
func TestSMBParamsThatCannotBeSaved(t *testing.T) {
	good := []SMBParams{
		{Name: "nas", Host: "nas.local"},
		{Name: "nas", Host: "192.168.1.20", User: "me", Domain: "WORKGROUP", Port: "445", Password: "p%(x)s \"\"\"quoted\"\"\" ok"},
		{Name: "nas", Host: "fe80::1", Port: "1445"},
		{Name: "My NAS_2.home", Host: "nas.local"},
	}
	for _, p := range good {
		if err := p.validate(true); err != nil {
			t.Errorf("%+v was refused: %v", p, err)
		}
	}
	bad := map[string]SMBParams{
		"no host":                  {Name: "nas"},
		"a URL":                    {Name: "nas", Host: "smb://nas.local/share"},
		"host with a port":         {Name: "nas", Host: "nas.local:445"},
		"port that is no number":   {Name: "nas", Host: "nas.local", Port: "smb"},
		"port 0":                   {Name: "nas", Host: "nas.local", Port: "0"},
		"port out of range":        {Name: "nas", Host: "nas.local", Port: "70000"},
		"name .":                   {Name: ".", Host: "nas.local"},
		"name ..":                  {Name: "..", Host: "nas.local"},
		"no name":                  {Host: "nas.local"},
		"line break in the user":   {Name: "nas", Host: "nas.local", User: "me\npass = x"},
		"reference in the user":    {Name: "nas", Host: "nas.local", User: "%(pass)s"},
		"reference in the domain":  {Name: "nas", Host: "nas.local", Domain: "%(pass)s"},
		"quotes around the user":   {Name: "nas", Host: "nas.local", User: `"""me"""`},
		"line break in a password": {Name: "nas", Host: "nas.local", Password: "a\nb"},
	}
	for what, p := range bad {
		if err := p.validate(true); err == nil {
			t.Errorf("%s was accepted: %+v", what, p)
		}
	}
}
