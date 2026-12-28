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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
)

// t0 is when the replacement starts in the runs of these tests.
var t0 = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

// stamp is s seconds after t0, as a sip.log has it.
func stamp(s float64) string {
	return t0.Add(time.Duration(s * float64(time.Second))).Format(time.RFC3339Nano)
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// good writes a run with nothing wrong.
func good(t *testing.T) string {
	dir := t.TempDir()
	var times strings.Builder
	for _, m := range []struct {
		name string
		s    int64
	}{{"replace", 0}, {"gone", 1}, {"replaced", 2}, {"closed", 2}, {"closed", 4}, {"open", 5}, {"drain", 60}, {"drained", 960}} {
		fmt.Fprintf(&times, "%s %d\n", m.name, t0.Unix()*1e9+m.s*1e9)
	}
	write(t, dir, "times.txt", times.String())
	write(t, dir, "dialogs-before.txt", answered+"\n")
	write(t, dir, "dialogs-after.txt", "a-new-call\n")
	newCall(t, dir, "new-1", 6)
	const invite = " (1 INVITE)\n"
	write(t, dir, "ringing/ua-c/out/sip.log", stamp(-2)+" recv SIP/2.0 180 Ringing"+invite+stamp(7)+" send CANCEL sip:ua-d SIP/2.0 (1 CANCEL)\n")
	write(t, dir, "ringing/ua-d/out/sip.log", stamp(-2)+" send SIP/2.0 180 Ringing"+invite+stamp(5.5)+" send SIP/2.0 200 OK"+invite)
	write(t, dir, "pods.txt", "upgrade: Kamailio Pod old, then new\n")
	write(t, dir, "notes.txt", "a note\n")
	write(t, dir, "relayepoch.json", `{"spec": {"claimUID": "u1"}, "status": {"node": {"phase": "Draining"}}}`)
	write(t, dir, "summary/relay-relay-1.log", fmt.Sprintf("[%d.5] INFO: [newpod-answered]: offer\n[%[1]d.5] INFO: [newpod-ringing]: offer\n"+
		"[%d.25] INFO: [newpod-answered]: closing call\ntime=2026-12-25T12:00:00Z msg=draining\n", t0.Unix()-3, t0.Unix()+65))
	j, err := journal.Create(filepath.Join(dir, "ng-u1.journal"), 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{answered, ringing} {
		if err := errors.Join(j.Reserve(1), j.Append(journal.Record{Kind: journal.Request, ID: "o-" + id, CallID: id})); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(j.Sync(), j.Close()); err != nil {
		t.Fatal(err)
	}
	return dir
}

// newCall writes a call of ua-e, sent and answered s seconds after t0.
func newCall(t *testing.T, dir, name string, s float64) {
	write(t, dir, name+"/ua-e/out/sip.log",
		stamp(s-0.1)+" send INVITE sip:ua-f SIP/2.0 (1 INVITE)\n"+stamp(s)+" recv SIP/2.0 200 OK (1 INVITE)\n")
}

// check judges dir and wants the result, with why in its fails or voids.
func check(t *testing.T, dir, result, why string) {
	t.Helper()
	r := judge(dir)
	got, _, _ := strings.Cut(r.result(), "\n")
	if all := strings.Join(append(r.fails, r.voids...), "\n"); got != result || !strings.Contains(all, why) {
		t.Errorf("got %s %q, want %s with %q", got, all, result, why)
	}
}

func TestGood(t *testing.T) {
	r := judge(good(t))
	want := []string{
		"upgrade: Kamailio Pod old, then new",
		"a note",
		"the ControlTerm said Open 4s after the old Pod was gone",
		"first new call answered 5s after the old Pod was gone, of 1 calls tried",
		"ringing call, ua-c after Open: 12:00:07 sent true CANCEL sip:ua-d SIP/2.0 (CANCEL)",
		"ringing call, ua-d after Open: 12:00:05 sent true SIP/2.0 200 OK (INVITE)",
		"15m0s after the drain the relay's epoch is Draining",
		`newpod-answered: the relay's requests ["o-newpod-answered"]`,
		fmt.Sprintf("newpod-answered: 60.2 s after Open: [%d.25] INFO: [newpod-answered]: closing call", t0.Unix()+65),
		`newpod-ringing: the relay's requests ["o-newpod-ringing"]`,
	}
	if r.result() != "PASS" || !slices.Equal(r.report, want) {
		t.Errorf("got %s %q %q, want PASS %q", r.result(), r.voids, r.report, want)
	}
}

// A file that is missing, empty or cut voids a good run, and hides no
// violation that the other files show.
func TestIncomplete(t *testing.T) {
	src := good(t)
	for _, f := range []string{
		"times.txt", "pods.txt", "dialogs-before.txt", "dialogs-after.txt", "new-1/ua-e/out/sip.log",
		"ringing/ua-c/out/sip.log", "ringing/ua-d/out/sip.log", "relayepoch.json", "ng-u1.journal", "summary/relay-relay-1.log",
	} {
		for _, how := range []string{"missing", "empty", "cut"} {
			// No dialog is what a new Pod has, and a journal ends in zeros.
			if how == "empty" && f == "dialogs-after.txt" || how == "cut" && (f == "dialogs-after.txt" || f == "ng-u1.journal") {
				continue
			}
			t.Run(f+" "+how, func(t *testing.T) {
				dir := t.TempDir()
				if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, f)
				b, err := os.ReadFile(path)
				switch how {
				case "missing":
					err = errors.Join(err, os.Remove(path))
				case "empty":
					err = errors.Join(err, os.Truncate(path, 0))
				case "cut":
					err = errors.Join(err, os.Truncate(path, int64(len(b)-3)))
				}
				if err != nil {
					t.Fatal(err)
				}
				check(t, dir, "void", "")
				if f == "times.txt" { // says when Kamailio was not open yet
					return
				}
				newCall(t, dir, "new-2", 2.5)
				check(t, dir, "FAIL", "a new call was answered before Open")
			})
		}
	}
}

// Each run is good but for one change of a file.
func TestJudge(t *testing.T) {
	src := good(t)
	mark := func(name string, s int64) string { return fmt.Sprintf("%s %d\n", name, t0.Unix()*1e9+s*1e9) }
	const relayLog = "summary/relay-relay-1.log"
	for name, tc := range map[string]struct {
		file, old, new string
		result, why    string
	}{
		"never opened":           {"times.txt", mark("closed", 4) + mark("open", 5), mark("closed", 303), "FAIL", "did not say Open within 5m0s"},
		"opened too late":        {"times.txt", mark("closed", 4) + mark("open", 5), mark("closed", 303) + mark("open", 305), "FAIL", "did not say Open within 5m0s"},
		"driver stopped early":   {"times.txt", mark("closed", 4) + mark("open", 5), mark("closed", 6), "void", "times.txt has no open"},
		"no look before Open":    {"times.txt", mark("closed", 2) + mark("closed", 4), "", "void", "times.txt has no closed"},
		"no drain":               {"times.txt", mark("drain", 60), "", "void", "times.txt has no drain"},
		"dialog kept":            {"dialogs-after.txt", "a-new-call", answered, "void", "dialogs-after.txt: dialogs"},
		"ringing answered":       {"dialogs-before.txt", "\n", "\n" + ringing + "\n", "void", "dialogs-before.txt: dialogs"},
		"ua-d said no more":      {"ringing/ua-d/out/sip.log", stamp(5.5) + " send SIP/2.0 200 OK (1 INVITE)\n", "", "void", "ua-d neither answered"},
		"ringing in another run": {"ringing/ua-c/out/sip.log", stamp(-2), stamp(-3002), "void", "did not ring"},
		"rang at the new Pod":    {"ringing/ua-c/out/sip.log", stamp(-2), stamp(6), "void", "did not ring"},
		"another relay's epoch":  {"relayepoch.json", "u1", "u2", "void", "ng-u2.journal"},
		"no request of a call":   {"relayepoch.json", "u1", "u2", "void", "newpod-answered: 0 requests in the relay's journal"},
		"no phase":               {"relayepoch.json", "phase", "other", "void", "relayepoch.json has no phase"},
		"another run's log":      {relayLog, fmt.Sprint(t0.Unix() - 3), fmt.Sprint(t0.Unix() - 3003), "void", "newpod-answered: 1 requests in the relay's journal; in its log before the replacement: false"},
		"no ringing in the log":  {relayLog, ringing, "another", "void", "newpod-ringing: 1 requests"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(dir, tc.file))
			if err != nil || !strings.Contains(string(b), tc.old) {
				t.Fatalf("%s has no %q: %v", tc.file, tc.old, err)
			}
			write(t, dir, tc.file, strings.ReplaceAll(string(b), tc.old, tc.new))
			check(t, dir, tc.result, tc.why)
		})
	}
}

func TestNewCalls(t *testing.T) {
	for name, tc := range map[string]struct {
		answered    []float64 // when each call got its 200, in seconds after t0
		tried       float64   // when a call got a 503
		cut         bool      // the log of another call is cut
		result, why string
	}{
		"after Open":               {[]float64{-5, 6, 40}, 3, false, "PASS", ""},
		"before the mark":          {[]float64{3.5}, 3, false, "PASS", ""},
		"before Open":              {[]float64{2.5, 6}, 3, false, "FAIL", "a new call was answered before Open"},
		"late":                     {[]float64{66}, 3, false, "FAIL", "no new call was answered within a minute of Open"},
		"only while the old lived": {[]float64{-5}, 66, false, "FAIL", "no new call was answered within a minute of Open"},
		"tried too short a time":   {nil, 60, false, "void", "not every try is known"},
		"late, a log is cut":       {[]float64{66}, 3, true, "void", "not every try is known"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "times.txt", fmt.Sprintf("gone %d\nclosed %d\nopen %d\n", t0.UnixNano()+1e9, t0.UnixNano()+4e9, t0.UnixNano()+5e9))
			for i, s := range tc.answered {
				newCall(t, dir, fmt.Sprintf("new-%d", i), s)
			}
			write(t, dir, "new-refused/ua-e/out/sip.log",
				stamp(tc.tried)+" send INVITE sip:ua-f SIP/2.0 (1 INVITE)\n"+stamp(tc.tried)+" recv SIP/2.0 503 Service Unavailable (1 INVITE)\n")
			if tc.cut {
				write(t, dir, "new-cut/ua-e/out/sip.log", stamp(7))
			}
			r := &run{dir: dir}
			r.times()
			r.newCalls()
			if got, _, _ := strings.Cut(r.result(), "\n"); got != tc.result || !strings.Contains(strings.Join(append(r.fails, r.voids...), "\n"), tc.why) {
				t.Errorf("got %q %q, want %s with %q", r.fails, r.voids, tc.result, tc.why)
			}
		})
	}
}
