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

package x04

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

func TestMissed(t *testing.T) {
	const resume = "call a-caller resume: call a was not resumed within 120 s\n"
	step := func(result string) string {
		return `{"id": "hold", "result": "SIP/2.0 500 x"}` + "\n" + `{"id": "resume", "result": "` + result + `"}` + "\n"
	}
	// Row 15 began at 10 s, its limit ran out at 20 s, and the driver
	// named what it missed at 30 s.
	at := func(s int) time.Time { return time.Date(2026, 12, 22, 1, 0, s, 0, time.UTC) }
	beats := func(until, then int) string {
		var b strings.Builder
		for s := range until {
			fmt.Fprintln(&b, at(s).UnixNano())
		}
		return b.String() + fmt.Sprintln(at(then).UnixNano())
	}
	const limit = "2026-12-22T01:00:20Z not within 120 s: took voip-ns2 relay-c\n2026-12-22T01:00:30Z missed cluster: x\n"
	files := func(dir, missed string) map[string]string {
		return map[string]string{filepath.Join(dir, "missed.txt"): missed, filepath.Join(dir, "heartbeat.txt"): beats(20, 21),
			filepath.Join(dir, "steps.txt"): "2026-12-22T01:00:00Z row 14\n2026-12-22T01:00:10Z row 15\n" +
				limit}
	}
	for _, tc := range []struct{ name, missed, steps, want string }{
		{"no block for C", "cluster: relay-c has no block within 120 s\n", "", "fail relay-c has no block"},
		{"cut within the reason", "cluster: relay-c has no bl", "", "fail relay-c has no bl"},
		{"cut before the reason", "cluster", "", "void missed.txt is empty or ends within a line"},
		{"empty", "", "", "void missed.txt is empty"},
		{"an unknown line", "x: y\n", "", `void missed.txt: "x: y\n" names nothing known`},
		{"the resume refused", resume, step("SIP/2.0 481 Call/Transaction Does Not Exist"), "fail call a was not resumed within 120 s: SIP/2.0 481"},
		{"the resume not answered", resume, step("SIP/2.0 408 Request Timeout"), "fail call a was not resumed within 120 s: SIP/2.0 408"},
		{"the resume accepted late", resume, step("SIP/2.0 200 OK"), "void call a was not resumed within 120 s"},
		{"the resume not sent", resume, step("no call"), "void call a was not resumed within 120 s"},
		{"no record of the resume", resume, `{"id": "hold", "result": "SIP/2.0 500 x"}` + "\n", "void call a was not resumed within 120 s"},
		{"no record of the UA", resume, "", "void call a was not resumed within 120 s"},
		{"a broken record before it", resume, "{\n" + step("SIP/2.0 481 x"), "fail call a was not resumed within 120 s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := files(dir, tc.missed)
			if tc.steps != "" {
				files[filepath.Join(dir, "ua", "a-caller", "steps.jsonl")] = tc.steps
			}
			labfake.WriteFiles(t, files)
			if o, ok, err := Missed(dir); err != nil || !ok || !first(o, "x04-missed", tc.want) {
				t.Errorf("Missed() = %+v, %t, %v; want %q", o, ok, err, tc.want)
			}
		})
	}
	const late, wrong = "cluster: relay-c has no block within 120 s\n", "cluster: relay-b took block 1, b-1, which relay-a holds\n"
	for _, tc := range []struct{ name, file, content, missed, want string }{
		{"a stall in the row", "heartbeat.txt", beats(12, 19), late, "void relay-c has no block within 120 s, but the driver may have stalled"},
		{"a stall before the row", "heartbeat.txt", beats(2, 9) + strings.Join(strings.SplitAfter(beats(20, 21), "\n")[10:], ""), late, "fail relay-c has no block"},
		{"a stall after the limit", "heartbeat.txt", beats(21, 40), late, "fail relay-c has no block"},
		{"a stall, and a limit named with after", "heartbeat.txt", beats(12, 19), "cluster: relay-a is still there after 120 s\n", "void relay-a is still there after 120 s, but the driver may have stalled"},
		{"a stall, cut within the limit", "heartbeat.txt", beats(12, 19), "cluster: relay-c has no block within 12", "void missed.txt is empty or ends within a line"},
		{"the first beat 8 s into the row", "heartbeat.txt", strings.Join(strings.SplitAfter(beats(20, 21), "\n")[18:], ""), late, "void relay-c has no block within 120 s, but the driver may have stalled"},
		{"a stall, not a limit", "heartbeat.txt", beats(12, 19), wrong, "fail relay-b took block 1"},
		{"no beat", "heartbeat.txt", "", late, "void relay-c has no block within 120 s, but the driver's stalls are not known"},
		{"no row", "steps.txt", limit, late, "void relay-c has no block within 120 s, but steps.txt does not show"},
		{"steps.txt cut", "steps.txt", "2026-12-22T01:00:10Z row 15\n2026-12-22T01:00:20Z mis", late, "void relay-c has no block within 120 s, but steps.txt does not show"},
		{"the row's line broken", "steps.txt", "2026-12-22T01:00:00Z row 14\n2026 row 15\n" + limit, late, "fail relay-c has no block"},
		{"a wait that ended early", "steps.txt", "2026-12-22T01:00:10Z row 15\n2026-12-22T01:00:11Z missed cluster: x\n", late, "void relay-c has no block within 120 s, but steps.txt does not show that the driver waited"},
		{"a broken beat", "heartbeat.txt", strings.Replace(beats(20, 21), "\n", "\n\n", 1), late, "fail relay-c has no block"},
		{"no beat, not a limit", "heartbeat.txt", "", wrong, "fail relay-b took block 1"},
	} {
		dir := t.TempDir()
		all := files(dir, tc.missed)
		all[filepath.Join(dir, tc.file)] = tc.content
		labfake.WriteFiles(t, all)
		if o, ok, err := Missed(dir); err != nil || !ok || !first(o, "x04-missed", tc.want) {
			t.Errorf("Missed() with %s = %+v, %t, %v; want %q", tc.name, o, ok, err, tc.want)
		}
	}
	// A refusal needs no limit. An answer that did not come does, unless
	// the step ended before the stall from 11 s to 19 s or began after it.
	const timedOut = "void call a was not resumed within 120 s: SIP/2.0 408 x, but the driver may have stalled"
	ran := func(result string, from, to int) string {
		return fmt.Sprintf(`{"id": "resume", "result": %q, "start": %q, "end": %q}`+"\n", result, at(from).Format(time.RFC3339), at(to).Format(time.RFC3339))
	}
	for _, tc := range []struct{ name, step, want string }{
		{"481", step("SIP/2.0 481 x"), "fail call a was not resumed"},
		{"408, without times", step("SIP/2.0 408 x"), timedOut},
		{"408 in the stall", ran("SIP/2.0 408 x", 10, 15), timedOut},
		{"408 before the stall", ran("SIP/2.0 408 x", 9, 10), "fail call a was not resumed within 120 s: SIP/2.0 408 x"},
		{"408 up to 1 s before the stall", ran("SIP/2.0 408 x", 9, 11), timedOut},
		{"408 after the stall", ran("SIP/2.0 408 x", 20, 21), "fail call a was not resumed within 120 s: SIP/2.0 408 x"},
		{"408 within 1 s after the stall", ran("SIP/2.0 408 x", 19, 21), timedOut},
	} {
		dir := t.TempDir()
		all := files(dir, resume)
		all[filepath.Join(dir, "heartbeat.txt")] = beats(12, 19)
		all[filepath.Join(dir, "ua", "a-caller", "steps.jsonl")] = tc.step
		labfake.WriteFiles(t, all)
		if o, ok, err := Missed(dir); err != nil || !ok || !first(o, "x04-missed", tc.want) {
			t.Errorf("Missed() of a resume that got %s = %+v, %t, %v; want %q", tc.name, o, ok, err, tc.want)
		}
		// Clocks 3 s apart blur each edge of the stall.
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "clocks.txt"): "10.78.0.21 0 3000000000 0\n10.78.0.22 0 0 0\n"})
		if o, _, _ := Missed(dir); strings.Contains(tc.step, "408") && !first(o, "x04-missed", timedOut) {
			t.Errorf("Missed() of a resume that got %s, with clocks 3 s apart = %+v, want %q", tc.name, o, timedOut)
		}
		// A slow ssh at the exit says nothing of the clocks.
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "clocks.txt"): "10.78.0.21 0 0 0\n10.78.0.22 0 0 0\n10.78.0.21 0 50000000 12000000000\n"})
		if o, _, _ := Missed(dir); !first(o, "x04-missed", tc.want) {
			t.Errorf("Missed() of a resume that got %s, with an ssh of 12 s = %+v, want %q", tc.name, o, tc.want)
		}
		// A 408 whose stall is not known stays void.
		if err := os.Remove(filepath.Join(dir, "heartbeat.txt")); err != nil {
			t.Fatal(err)
		}
		if o, _, _ := Missed(dir); strings.Contains(tc.step, "408") && !first(o, "x04-missed", "void call a was not resumed") {
			t.Errorf("Missed() of a resume that got %s, without a heartbeat = %+v, want void", tc.name, o)
		}
	}
	if o, ok, err := Missed(t.TempDir()); ok || err != nil {
		t.Errorf("Missed() without missed.txt = %+v, %t, %v; want none", o, ok, err)
	}
}

func TestClockDiff(t *testing.T) {
	const ua1, near, ua2 = "10.78.0.21 1000 1500 3000\n", "10.78.0.22 1000 900 1100\n", "10.78.0.22 5000000000 7000000000 5000000100\n"
	for _, tc := range []struct {
		name, clocks string
		want         time.Duration
		known        bool
	}{
		{"both VMs", ua1 + ua1 + near + near, 1500, true},
		{"each VM in row 0 only", ua1 + near, maxClockDiff, false},
		{"a slow ssh at the exit", ua1 + near + "10.78.0.21 5000000000 5000001000 17000000000\n" + near, maxClockDiff, false},
		{"a third, slow line", ua1 + ua1 + near + near + "10.78.0.21 5000000000 5000001000 17000000000\n", 1500, true},
		{"a slow ssh to a VM 2 s ahead", ua1 + "10.78.0.22 5000000000 19000000000 17000000000\n", 2 * time.Second, false},
		{"one 2 s ahead", ua1 + ua2, 2 * time.Second, false},
		{"one 2 s behind", ua1 + "10.78.0.22 5000000000 3000000000 5000000000\n", 2 * time.Second, false},
		{"one VM only", ua1 + ua1, maxClockDiff, false},
		{"one VM only, 2 s ahead", ua2, 2 * time.Second, false},
		{"broken lines", "10.78.0.21\n" + ua1 + ua1 + "\n" + near + near + "10.78.0.22 1000 90", 1500, true},
		{"cut in the last number", ua1 + ua1 + near + "10.78.0.22 1000 900 11", maxClockDiff, false},
		{"nothing", "", maxClockDiff, false},
	} {
		dir := t.TempDir()
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "clocks.txt"): tc.clocks})
		if got, known := clockDiff(dir); got != tc.want || known != tc.known {
			t.Errorf("clockDiff() of %s = %v, %t, want %v, %t", tc.name, got, known, tc.want, tc.known)
		}
	}
	if got, known := clockDiff(t.TempDir()); got != maxClockDiff || known {
		t.Errorf("clockDiff() without clocks.txt = %v, %t, want %v, false", got, known, maxClockDiff)
	}
}
