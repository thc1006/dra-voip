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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

func TestRoute(t *testing.T) {
	own := func(call string) []journal.Record {
		return []journal.Record{{Kind: journal.Request, ID: call + "-1", CallID: call, FromTag: "f"}}
	}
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
			dir := t.TempDir()
			for _, c := range tc.calls {
				caller := filepath.Join(dir, "ua", c+"-caller")
				if err := os.MkdirAll(caller, 0o755); err != nil {
					t.Fatal(err)
				}
				steps := `{"id": "invite", "callID": "call-` + c + `"}` + "\n" + `{"id": "bye"}` + "\n"
				if err := os.WriteFile(filepath.Join(caller, "steps.jsonl"), []byte(steps), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for name, records := range tc.journals {
				writeJournal(t, filepath.Join(dir, "journal-worker-a-u"+name+".ng.journal"), records)
			}
			if err := os.WriteFile(filepath.Join(dir, "claims.json"), []byte(`{"a": "ua", "b": "ub", "c": "uc"}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if o, err := Route(dir); err != nil || string(o.Result) != tc.want {
				t.Errorf("Route() = %+v, %v; want %s", o, err, tc.want)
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
			dir := t.TempDir()
			files := map[string]string{filepath.Join(dir, "claims.json"): `{"a": "ua", "b": "ub", "c": "uc"}`}
			for _, c := range []string{"a", "b", "c"} {
				files[filepath.Join(dir, "ua", c+"-caller", "steps.jsonl")] = `{"id": "invite", "callID": "call-` + c + `"}` + "\n"
				writeJournal(t, filepath.Join(dir, "journal-worker-a-u"+c+".ng.journal"), []journal.Record{{Kind: journal.Request, ID: "1", CallID: "call-" + c, FromTag: "f"}})
			}
			files[filepath.Join(dir, tc.file)] = tc.content
			labfake.WriteFiles(t, files)
			o, err := Route(dir)
			if err != nil || o.Result != "void" || len(o.Reasons) != 1 || !strings.Contains(string(o.Reasons[0]), tc.reason) {
				t.Errorf("Route() = %+v, %v; want void, %q", o, err, tc.reason)
			}
		})
	}
}
