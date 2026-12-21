/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		code   int
		stdout string // what it starts with
		stderr string // in it
	}{
		{args: []string{"judge", t.TempDir()}, code: 1, stdout: "INVALID\nsetup: "},
		{args: []string{"plan", "no-such-file", "demo.10.89.0.3"}, code: 1, stderr: "m04: open no-such-file"},
		{args: []string{"plan", "../../testdata/pass/before/endpointownerships.json", "demo.10.89.0.3"},
			stdout: `{"apiVersion":"plan.dra.voip/v1alpha1","kind":"Plan","records":[{"name":"demo.10.89.0.3","nodeName":"w1"`},
		{args: []string{"plan", "../../testdata/pass/before/endpointownerships.json", "demo.10.89.0.4"}, code: 1,
			stderr: "no owned EndpointOwnership demo.10.89.0.4"},
		{args: []string{"judge"}, code: 2, stderr: "usage: m04"},
		{args: []string{"judge", "-load", t.TempDir()}, code: 1, stdout: "INVALID\nsetup: "},
		{args: []string{"judge", "-x", t.TempDir()}, code: 2, stderr: "usage: m04"},
	} {
		var out, errOut bytes.Buffer
		if code := run(tc.args, &out, &errOut); code != tc.code || !strings.HasPrefix(out.String(), tc.stdout) || !strings.Contains(errOut.String(), tc.stderr) {
			t.Errorf("m04 %q = %d, %q, %q; want %d, %q, %q", tc.args, code, out.String(), errOut.String(), tc.code, tc.stdout, tc.stderr)
		}
	}
}
