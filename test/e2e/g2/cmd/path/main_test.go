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
		name   string
		args   []string
		code   int
		stdout string // what it starts with; "" for none
		stderr string // in it
	}{
		{name: "ualist", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4"},
			stdout: "1 10.89.0.221 32 5060\n1 10.89.0.222 32 5060\n"},
		{name: "ualist of four", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-uas", "4"},
			stdout: "1 10.89.0.221 32 5060\n1 10.89.0.222 32 5060\n1 10.89.0.223 32 5060\n1 10.89.0.224 32 5060\n"},
		{name: "ualist of five", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-uas", "5"},
			code: 1, stderr: "path: 5 UAs, want 1 to 4"},
		{name: "new call among two UAs", args: []string{"call", "-network", "dravoip-g1-x", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.0.4", "-out", t.TempDir(), "-call", "new"},
			code: 1, stderr: "ua-c"},
		{name: "unknown call", args: []string{"call", "-network", "dravoip-g1-x", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.0.4", "-out", "o", "-call", "c"},
			code: 2, stderr: "usage: path ualist"},
		{name: "ualist outside the subnet", args: []string{"ualist", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.1.4"},
			code: 1, stderr: "path: subnet 10.89.0.0/24 is not IPv4 of /24 or wider with Kamailio's 10.89.1.4"},
		{name: "ualist without a subnet", args: []string{"ualist", "-kamailio", "10.89.0.4"}, code: 1, stderr: "path: netip.ParsePrefix"},
		{name: "call without out", args: []string{"call", "-network", "dravoip-g1-x", "-subnet", "10.89.0.0/24", "-kamailio", "10.89.0.4"},
			code: 2, stderr: "usage: path ualist"},
		{name: "a call length", args: []string{"ualist", "-subnet", "10.89.0.1/24", "-kamailio", "10.89.0.4", "-duration", "60s"},
			stdout: "1 10.89.0.221 32 5060\n1 10.89.0.222 32 5060\n"},
		{name: "call of no length", args: []string{"call", "-network", "dravoip-g1-x", "-out", "x", "-duration", "0s"},
			code: 2, stderr: "usage: path ualist"},
		{name: "unknown flag", args: []string{"ualist", "-seed", "1"}, code: 2, stderr: "usage: path ualist"},
		{name: "lab ualist", args: []string{"lab-ualist"},
			stdout: "1 10.77.0.21 32 5060\n1 10.77.0.22 32 5060\n1 10.77.0.23 32 5060\n1 10.77.0.24 32 5060\n"},
		{name: "lab call without ssh", args: []string{"lab-call", "-out", "x"}, code: 2, stderr: "usage: path ualist"},
		{name: "lab call without out", args: []string{"lab-call", "-ssh", "x"}, code: 2, stderr: "usage: path ualist"},
		{name: "lab call without a key", args: []string{"lab-call", "-ssh", t.TempDir(), "-out", t.TempDir()}, code: 1, stderr: "path: "},
		{name: "no command", code: 2, stderr: "usage: path ualist"},
		{name: "judge without a directory", args: []string{"judge"}, code: 2, stderr: "usage: path ualist"},
		{name: "judge -drain of an empty directory", args: []string{"judge", "-drain", t.TempDir()}, code: 1,
			stdout: "active-drain: FAIL\nsetup: open "},
		{name: "judge -x", args: []string{"judge", "-x", t.TempDir()}, code: 2, stderr: "usage: path ualist"},
		{name: "judge of an empty directory", args: []string{"judge", t.TempDir()}, code: 1,
			stdout: "path: FAIL\nsetup: open "},
		{name: "formal judge without a run", args: []string{"judge", "-formal", t.TempDir()}, code: 1, stderr: "call/run.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), tc.args, &stdout, &stderr)
			got := stdout.String()
			if code != tc.code || !strings.HasPrefix(got, tc.stdout) || (got == "") != (tc.stdout == "") || !strings.Contains(stderr.String(), tc.stderr) {
				t.Errorf("run(%q) = %d, stdout %q, stderr %q; want %d, %q and %q", tc.args, code, stdout.String(), stderr.String(), tc.code, tc.stdout, tc.stderr)
			}
		})
	}
}
