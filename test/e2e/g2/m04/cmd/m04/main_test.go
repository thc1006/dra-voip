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
	"errors"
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

// offer makes the gate journal file, with call's offer answered ok.
func offer(t *testing.T, file, call string) {
	t.Helper()
	j, err := journal.Create(file, 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []journal.Record{{Kind: journal.Request, ID: call, CallID: call}, {Kind: journal.Reply, ID: call, CallID: call, Result: "ok"}} {
		if err := j.Reserve(1); err != nil || j.Append(r) != nil {
			t.Fatal("journal: cannot append", r)
		}
	}
	if err := errors.Join(j.Close(), os.Truncate(file, journal.Size)); err != nil {
		t.Fatal(err)
	}
}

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
	offer(t, filepath.Join(dir, "ng-relay-1.journal"), "WV-m9PpMV.aRi6AJvRFLKYTg4nRztAoh")
	offer(t, filepath.Join(dir, "ng-relay-3.journal"), "IjZl5tN7sVnsecAnBo2Ko9kkLH9-RsuB")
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
		has    string // in stdout
		stderr string // in it
	}{
		{args: []string{"judge", t.TempDir()}, code: 1, stdout: "INVALID\nsetup: "},
		{args: []string{"plan", "no-such-file", "demo.10.89.0.3"}, code: 1, stderr: "m04: open no-such-file"},
		{args: []string{"plan", "../../testdata/pass/before/endpointownerships.json", "demo.10.89.0.3"},
			stdout: `{"apiVersion":"plan.dra.voip/v1alpha1","kind":"Plan","records":[{"name":"demo.10.89.0.3","nodeName":"w1"`},
		{args: []string{"plan", "../../testdata/pass/before/endpointownerships.json", "demo.10.89.0.4"}, code: 1,
			stderr: "no owned EndpointOwnership demo.10.89.0.4"},
		{args: []string{"plan", "../../testdata/pass/before/endpointownerships.json", "demo.10.89.0.3", "10.89.0.9:30000"},
			has: `"advertisedIP":"10.89.0.9","mediaFirst":30000,`},
		{args: []string{"plan", "../../testdata/pass/before/endpointownerships.json", "demo.10.89.0.3", "10.89.0.9"}, code: 1, stderr: "10.89.0.9"},
		{args: []string{"judge"}, code: 2, stderr: "usage: m04"},
		{args: []string{"judge", dir}, stdout: "PASS\n"},
		{args: []string{"judge", "-load", dir}, code: 1, stdout: "INVALID\nm04-load-rate: "},
		{args: []string{"judge", "-x", t.TempDir()}, code: 2, stderr: "usage: m04"},
	} {
		var out, errOut bytes.Buffer
		if code := run(tc.args, &out, &errOut); code != tc.code || !strings.HasPrefix(out.String(), tc.stdout) || !strings.Contains(out.String(), tc.has) || !strings.Contains(errOut.String(), tc.stderr) {
			t.Errorf("m04 %q = %d, %q, %q; want %d, %q, %q", tc.args, code, out.String(), errOut.String(), tc.code, tc.stdout+tc.has, tc.stderr)
		}
	}
}

// A relay's journal that is missing or cut keeps a run from PASS, but
// hides no violation that another file shows.
func TestJudgeCutJournal(t *testing.T) {
	for _, name := range []string{"ng-relay-1.journal", "ng-relay-3.journal"} {
		for _, size := range []int64{1 << 16, 100, 0, -1} {
			dir := fullRun(t)
			err := os.Truncate(filepath.Join(dir, name), max(size, 0))
			if size < 0 {
				err = os.Remove(filepath.Join(dir, name))
			}
			if err != nil {
				t.Fatal(err)
			}
			void := "m04-journal: " + name
			var out, errOut bytes.Buffer
			if code := run([]string{"judge", dir}, &out, &errOut); code != 1 || !strings.HasPrefix(out.String(), "INVALID\n"+void) {
				t.Errorf("m04 judge, %s of %d bytes = %d, %q, %q; want 1, INVALID", name, size, code, out.String(), errOut.String())
			}
			// Block 2 is in no slice.
			if err := os.WriteFile(filepath.Join(dir, "after", "resourceslices.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			out.Reset()
			if code := run([]string{"judge", dir}, &out, &errOut); code != 1 || !strings.HasPrefix(out.String(), "FAIL\nm04-available: ") || !strings.Contains(out.String(), "\n"+void) {
				t.Errorf("m04 judge, %s of %d bytes and block 2 in no slice = %d, %q, %q; want 1, FAIL", name, size, code, out.String(), errOut.String())
			}
		}
	}
}

// Relay-3's whole journal lacks the call on block 2, whatever a cut left
// of relay-1's.
func TestJudgeCallNotJournaled(t *testing.T) {
	for _, size := range []int64{journal.Size, 1 << 16} {
		dir := fullRun(t)
		relay3 := filepath.Join(dir, "ng-relay-3.journal")
		if err := errors.Join(os.Remove(relay3), os.Truncate(filepath.Join(dir, "ng-relay-1.journal"), size)); err != nil {
			t.Fatal(err)
		}
		offer(t, relay3, "another call")
		var out, errOut bytes.Buffer
		if code := run([]string{"judge", dir}, &out, &errOut); code != 1 || !strings.HasPrefix(out.String(), "FAIL\nm04-new-call: call-n1: no relay's journal has the offer") ||
			strings.Contains(out.String(), "\nm04-journal: ") != (size < journal.Size) {
			t.Errorf("m04 judge, relay-1's journal of %d bytes = %d, %q, %q; want 1, FAIL", size, code, out.String(), errOut.String())
		}
	}
}
