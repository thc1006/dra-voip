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
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
)

// reuseLog is the log of a node that restarts while block b0 is Cleaning,
// its last process first. The clock goes 10 ns forward at each event.
func reuseLog(t *testing.T) string {
	t.Helper()
	var logs [2]bytes.Buffer
	var now int64
	for i, process := range [][][2]string{{
		{"lock", `{"socket":"s"}`},
		{"unprepare", `{"claims":["c1","c9"]}`},
		{"block-state", `{"block":"b0","from":"Draining","to":"Cleaning"}`},
		{"block-state", `{"block":"b1","from":"Cleaning","to":"Cooling"}`},
		{"stop", `{}`},
	}, {
		{"lock", `{"socket":"s"}`},
		{"publish-resources", `{"devices":{"b0":"","b1":"dra.voip/state=Cooling:NoSchedule"}}`},
		{"slice-seen", `{"slice":"s1","resourceVersion":"8","devices":{"b1":""}}`},
		{"prepare-result", `{"claim":"c9","cdiID":"x"}`},
		{"epoch-ready", `{"claim":"c2","epoch":"e","block":"b0"}`},
	}} {
		r := events.New(&logs[i], "boot", uint64(i), func() (int64, int64) { now += 10; return now, 1 })
		for _, e := range process {
			if err := r.Record(e[0], json.RawMessage(e[1])); err != nil {
				t.Fatal(err)
			}
		}
	}
	return logs[1].String() + logs[0].String()
}

func TestTrace(t *testing.T) {
	log := reuseLog(t)
	for _, c := range []struct {
		name, old, new string // replaced in the log, once
		block, next    string
		err            string
	}{
		{"whole", "", "", "b0", "c2", ""},
		{"event lost", `"seq":3`, `"seq":4`, "b0", "c2", "lost the events before its event 4"},
		{"line cut", `"kind":"epoch-ready"`, `"kind":"epoch-`, "b0", "c2", "line 5"},
		{"no block", "", "", "b2", "c9", "no event of b2"},
		{"no claim", "", "", "b0", "c3", "no event of c3"},
		{"claim on another block", `"epoch":"e","block":"b0"`, `"epoch":"e","block":"b1"`, "b0", "c2", "claim c2 is on block b1"},
	} {
		path := filepath.Join(t.TempDir(), "node.log")
		if err := os.WriteFile(path, []byte(strings.Replace(log, c.old, c.new, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		err := run(&out, path, c.block, "c1", c.next)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) || out.Len() > 0 {
				t.Errorf("%s: %v, want %q; printed %q", c.name, err, c.err, out.String())
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		want := []string{
			`"sinceNs":0,"kind":"lock"`,
			`"sinceNs":10,"kind":"unprepare"`,
			`"sinceNs":10,"kind":"block-state","data":{"block":"b0","from":"Draining","to":"Cleaning"}`,
			`"sinceNs":20,"kind":"stop"`,
			`"sinceNs":10,"kind":"lock"`,
			`"sinceNs":10,"kind":"publish-resources","data":{"taint":""}`,
			`"sinceNs":10,"kind":"slice-seen","data":{"slice":"s1","resourceVersion":"8","taint":null}`,
			`"sinceNs":20,"kind":"epoch-ready"`,
		}
		if len(lines) != len(want) {
			t.Fatalf("%s: %d lines, want %d:\n%s", c.name, len(lines), len(want), out.String())
		}
		for i, w := range want {
			if !strings.Contains(lines[i], w) {
				t.Errorf("%s: line %d is %s, want %s", c.name, i+1, lines[i], w)
			}
		}
	}
}
