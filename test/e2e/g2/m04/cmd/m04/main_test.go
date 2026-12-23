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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g2/m04"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// fullRun copies m04's testdata/run, a kind run judged PASS, to a new
// directory and adds the relays' journals with call A's and call N1's
// offers answered ok, and the calls' recordings. It has no load evidence,
// so JudgeLoad cannot judge it.
func fullRun(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/run")); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]string{
		"ng-relay-1.journal": "WV-m9PpMV.aRi6AJvRFLKYTg4nRztAoh",
		"ng-relay-3.journal": "IjZl5tN7sVnsecAnBo2Ko9kkLH9-RsuB",
	} {
		j, err := journal.Create(filepath.Join(dir, name), 1<<16)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range []journal.Record{{Kind: journal.Request, ID: call, CallID: call}, {Kind: journal.Reply, ID: call, CallID: call, Result: "ok"}} {
			if err := j.Reserve(1); err != nil || j.Append(r) != nil {
				t.Fatal("journal: cannot append", r)
			}
		}
		if err := j.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for sub, c := range map[string]g0a.Call{"call-a": m04.CallA, "call-n1": m04.CallN} {
		for ua, of := range map[string]string{c.Caller: c.Callee, c.Callee: c.Caller} {
			u, err := topology.G0a().UA(of)
			if err != nil {
				t.Fatal(err)
			}
			n := int(c.Duration.Seconds()) * 8000
			rec := filepath.Join(dir, sub, ua, "out", filepath.Base(g0a.RecFile))
			if err := wav.Write(rec, 8000, tone.Sine(tone.Frequencies[u.Tone], g0a.ToneAmplitude, 0, 8000, n)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

func TestRun(t *testing.T) {
	dir := fullRun(t)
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
		{args: []string{"judge", dir}, stdout: "PASS\n"},
		{args: []string{"judge", "-load", dir}, code: 1, stdout: "INVALID\nsetup: "},
		{args: []string{"judge", "-x", t.TempDir()}, code: 2, stderr: "usage: m04"},
	} {
		var out, errOut bytes.Buffer
		if code := run(tc.args, &out, &errOut); code != tc.code || !strings.HasPrefix(out.String(), tc.stdout) || !strings.Contains(errOut.String(), tc.stderr) {
			t.Errorf("m04 %q = %d, %q, %q; want %d, %q, %q", tc.args, code, out.String(), errOut.String(), tc.code, tc.stdout, tc.stderr)
		}
	}
}
