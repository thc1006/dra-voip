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

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// routeRun writes a run in which each of calls was placed through its
// relay, its guard held, and relay NAME's journal is journals[NAME].
func routeRun(t *testing.T, calls []string, journals map[string][]journal.Record) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{"claims.json": `{"a": "ua", "b": "ub", "c": "uc"}`}
	for _, c := range calls {
		files["ua/"+c+"-caller/steps.jsonl"] = `{"id": "invite", "callID": "call-` + c + `"}` + "\n" + `{"id": "bye"}` + "\n"
		files["guard-"+c+".txt"] = "set1 is not a candidate\nheld\n"
	}
	for f, b := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, records := range journals {
		writeJournal(t, filepath.Join(dir, "journal-worker-a-u"+name+".ng.journal"), records)
	}
	return dir
}

// own is a journal of call alone.
func own(call string) []journal.Record {
	return []journal.Record{{Kind: journal.Request, ID: call + "-1", CallID: call, FromTag: "f"}}
}

func TestRoute(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		calls      []string // the calls placed
		journals   map[string][]journal.Record
	}{
		{"each call at its relay", "holds", []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"), "c": own("call-c")}},
		{"call a at C", "fail", []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"),
			"c": append(own("call-c"), own("call-a")...)}},
		{"no call b, B idle", "holds", []string{"a", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": {}, "c": own("call-c")}},
		{"no call b, call c at B", "fail", []string{"a", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-c"), "c": own("call-c")}},
		{"call a not at A", "void", []string{"a", "b", "c"}, map[string][]journal.Record{"a": {}, "b": own("call-b"), "c": own("call-c")}},
		{"no journal of B", "void", []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "c": own("call-c")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if o, err := Route(routeRun(t, tc.calls, tc.journals)); err != nil || string(o.Result) != tc.want {
				t.Errorf("Route() = %+v, %v; want %s", o, err, tc.want)
			}
		})
	}
}

func TestRouteGuard(t *testing.T) {
	// Rows 2, 5, 6, 7 and 19 start at 01:00:10, 20, 30, 40 and 50, and
	// done is at 01:01:00. beats(s, last) has a beat a second up to second
	// last, but none for 8 s after second s.
	steps := "2026-12-22T01:00:10.000Z row 2\n2026-12-22T01:00:20.000Z row 5\n2026-12-22T01:00:30.000Z row 6\n" +
		"2026-12-22T01:00:40.000Z row 7\n2026-12-22T01:00:50.000Z row 19\n2026-12-22T01:01:00.000Z done\n"
	beats := func(stall, last int) string {
		var b strings.Builder
		for s := 0; s <= last; s++ {
			if s <= stall || s >= stall+8 {
				fmt.Fprintf(&b, "%d\n", time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC).Add(time.Duration(s)*time.Second).UnixNano())
			}
		}
		return b.String()
	}
	for _, tc := range []struct {
		name, call, guard, beats, steps, want string
	}{
		{"timeout", "b", "timeout\n", beats(99, 60), steps, "fail"},
		{"timeout in a stall", "b", "timeout\n", beats(31, 60), steps, "void"},
		{"timeout, a stall in the next row", "b", "timeout\n", beats(41, 60), steps, "fail"},
		{"timeout, a stall before its row", "b", "timeout\n", beats(21, 60), steps, "fail"},
		{"call a's timeout", "a", "timeout\n", beats(99, 60), steps, "fail"},
		{"call a's timeout in a stall in row 2", "a", "timeout\n", beats(11, 60), steps, "void"},
		{"call c's timeout", "c", "timeout\n", beats(99, 60), steps, "fail"},
		{"call c's timeout in a stall in row 19", "c", "timeout\n", beats(51, 60), steps, "void"},
		{"call c's timeout, the heartbeat stopped in row 19", "c", "timeout\n", beats(99, 52), steps, "void"},
		{"timeout, no heartbeat", "b", "timeout\n", "none", steps, "void"},
		{"timeout, an empty heartbeat", "b", "timeout\n", "", steps, "void"},
		{"timeout, a step with no time", "b", "timeout\n", beats(99, 60), "row 6\n" + steps, "void"},
		{"no result", "b", "set1 is not a candidate\n", beats(99, 60), steps, "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := routeRun(t, []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"), "c": own("call-c")})
			files := map[string]string{"guard-" + tc.call + ".txt": tc.guard, "steps.txt": tc.steps}
			if tc.beats != "none" {
				files["heartbeat.txt"] = tc.beats
			}
			for f, b := range files {
				if err := os.WriteFile(filepath.Join(dir, f), []byte(b), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			o, err := Route(dir)
			if err != nil || string(o.Result) != tc.want || strings.Contains(fmt.Sprint(o.Reasons), dir) {
				t.Errorf("Route() = %+v, %v; want %s, no reason naming %s", o, err, tc.want, dir)
			}
		})
	}
}

// TestRouteUnreadable wants a void, not an error, for a damaged journal
// and for a caller's steps.jsonl that does not parse.
func TestRouteUnreadable(t *testing.T) {
	for _, tc := range []struct{ file, content, reason string }{
		{"journal-worker-a-uc.ng.journal", "torn", "relay c: journal: "},
		{"ua/a-caller/steps.jsonl", "{", "call a: steps.jsonl: "},
	} {
		t.Run(tc.file, func(t *testing.T) {
			dir := routeRun(t, []string{"a", "b", "c"}, map[string][]journal.Record{"a": own("call-a"), "b": own("call-b"), "c": own("call-c")})
			labfake.WriteFiles(t, map[string]string{filepath.Join(dir, tc.file): tc.content})
			o, err := Route(dir)
			if err != nil || o.Result != "void" || len(o.Reasons) != 1 || !strings.Contains(string(o.Reasons[0]), tc.reason) {
				t.Errorf("Route() = %+v, %v; want void, %q", o, err, tc.reason)
			}
		})
	}
}
