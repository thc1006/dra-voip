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
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g2/x04"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

var testStudy = study{ID: "s1", Commit: "c0ffee", LabBuild: "b1", Series: 7, Seed: 101}

// nodeLog is worker-a's record of a handover that takes serving ns from
// Available to Serving.
func nodeLog(serving int64) string {
	var log strings.Builder
	for i, e := range []struct {
		at         int64
		kind, data string
	}{
		{1, "prepare-result", `{"claim": "a", "cdiID": "A"}`},
		{100, "block-state", `{"block": "b-1", "to": "Cleaning"}`},
		{120, "quiet-window", `{"block": "b-1", "epoch": "e", "start": 110, "restart": "first"}`},
		{200, "block-state", `{"block": "b-1", "to": "Cooling"}`},
		{300, "block-state", `{"block": "b-1", "to": "Available"}`},
		{301, "block-state", `{"block": "b-1", "to": "Prepared"}`},
		{302, "prepare-result", `{"claim": "c", "cdiID": "C"}`},
		{303, "block-state", `{"block": "b-1", "to": "Starting"}`},
		{304, "authorize-result", `{"claim": "c", "result": "OK"}`},
		{300 + serving, "block-state", `{"block": "b-1", "to": "Serving"}`},
	} {
		b, _ := json.Marshal(events.Event{Seq: uint64(i + 1), Process: "p", BootID: "b", Boottime: e.at, Kind: e.kind, Data: []byte(e.data)})
		log.WriteString(events.Prefix + string(b) + "\n")
	}
	return log.String()
}

// runFiles are what g3run leaves of run n of testStudy in dir, whose block
// takes 10*n ns from Available to Serving.
func runFiles(dir string, n int) map[string]string {
	run := filepath.Join(runDir(dir, n), "X04", "main")
	return map[string]string{
		filepath.Join(run, "run.json"): fmt.Sprintf(`{"runID": "r%d", "series": %d, "seed": {"value": %d}, "commits": {"test": "c0ffee"},
			"verdict": {"value": "PASS"}, "observations": [{"kind": "x04-netem", "result": "holds"}]}`, n, 6+n, 100+n),
		filepath.Join(run, "handover.json"):          `{"block": "b-1", "old": "a", "oldEpoch": "e", "new": "c"}`,
		filepath.Join(run, "node-worker-a-node.log"): nodeLog(10 * int64(n)),
	}
}

func writeJSON(t *testing.T, name string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	labfake.WriteFiles(t, map[string]string{name: string(b)})
}

// seal writes the receipt of run n in dir, as its files are now.
func seal(t *testing.T, dir string, n int) {
	t.Helper()
	files, err := hashes(runDir(dir, n))
	if err != nil {
		t.Fatal(err)
	}
	writeJSON(t, runDir(dir, n)+".json", receipt{Study: testStudy.ID, Files: files})
}

func TestRead(t *testing.T) {
	dir := t.TempDir()
	labfake.WriteFiles(t, runFiles(dir, 3))
	seal(t, dir, 3)
	r := testStudy.read(dir, 3)
	if r.Run != 3 || r.Series != 9 || r.Seed != 103 || r.RunID != "r3" || r.Verdict != "PASS" || r.Excluded != "" {
		t.Errorf("read() = %+v, want run 3 of series 9 with seed 103, r3, a PASS", r)
	}
	if want := (x04.Times{Cleaning: 100, FirstWindow: 110, LastWindow: 110, Cooling: 200, Available: 300, Prepared: 301, PrepareResult: 302,
		Starting: 303, AuthorizeResult: 304, Serving: 330}); r.Times == nil || *r.Times != want {
		t.Errorf("read() has the times %+v, want %+v", r.Times, want)
	}
}

func TestReadExcluded(t *testing.T) {
	const runJSON, nodeLog = "run-03/X04/main/run.json", "run-03/X04/main/node-worker-a-node.log"
	edit := func(name, old, new string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			p := filepath.Join(dir, name)
			b, err := os.ReadFile(p)
			if err != nil || !strings.Contains(string(b), old) {
				t.Fatalf("%s has no %q: %v", name, old, err)
			}
			labfake.WriteFiles(t, map[string]string{p: strings.Replace(string(b), old, new, 1)})
		}
	}
	remove := func(name string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Each run is changed before its receipt, or after it.
	for _, tc := range []struct {
		name          string
		before, after func(*testing.T, string)
		want          string
	}{
		{"never started", nil, remove("run-03"), "not run"},
		{"cut off", nil, remove("run-03.json"), "no receipt of the run's end"},
		{"a run and its receipt from another study", nil, edit("run-03.json", `"s1"`, `"s2"`), "of another study"},
		{"g3run failed", nil, edit("run-03.json", "{", `{"error": "exit status 1", `), "exit status 1"},
		{"a log changed", nil, edit(nodeLog, "Serving", "serving"), "not as the run left it"},
		{"a link added", nil, func(t *testing.T, dir string) {
			if err := os.Symlink("X04", filepath.Join(dir, "run-03", "link")); err != nil {
				t.Fatal(err)
			}
		}, "not a regular file"},
		{"no run.json", remove(runJSON), nil, "no such file"},
		{"a copy of run 2", func(t *testing.T, dir string) {
			for p, b := range runFiles(dir, 2) {
				labfake.WriteFiles(t, map[string]string{strings.Replace(p, "run-02", "run-03", 1): b})
			}
		}, nil, "of another run"},
		{"another series", edit(runJSON, `"series": 9`, `"series": 8`), nil, "of another run"},
		{"another seed", edit(runJSON, `"value": 103`, `"value": 102`), nil, "of another run"},
		{"another commit", edit(runJSON, "c0ffee", "decade"), nil, "of another run"},
		{"a FAIL", edit(runJSON, "PASS", "FAIL"), nil, "the run is FAIL"},
		{"without netem", edit(runJSON, "x04-netem", "x04-order"), nil, "no netem"},
		{"no Serving", edit(nodeLog, "Serving", "Draining"), nil, "went to Draining"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			labfake.WriteFiles(t, runFiles(dir, 3))
			if tc.before != nil {
				tc.before(t, dir)
			}
			seal(t, dir, 3)
			if tc.after != nil {
				tc.after(t, dir)
			}
			if r := testStudy.read(dir, 3); !strings.Contains(r.Excluded, tc.want) || r.Times != nil {
				t.Errorf("read() = %+v, want it excluded for %q", r, tc.want)
			}
		})
	}
}

// writeStudy writes testStudy with all its runs.
func writeStudy(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeJSON(t, filepath.Join(dir, "study.json"), testStudy)
	for n := 1; n <= runs; n++ {
		labfake.WriteFiles(t, runFiles(dir, n))
		seal(t, dir, n)
	}
	return dir
}

func TestReport(t *testing.T) {
	var out bytes.Buffer
	if got := run([]string{"-report=" + writeStudy(t)}, &out, os.Stderr); got != 0 {
		t.Fatalf("run() = %d, want 0", got)
	}
	var rep report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if want := (stats{Min: 10, Median: 105, P95: 190, Max: 200}); rep.Intervals["availableToServing"] != want {
		t.Errorf("availableToServing is %+v, want %+v", rep.Intervals["availableToServing"], want)
	}
	want := map[string]int64{"cleaningToFirstWindow": 10, "lastWindowToCooling": 90, "cleaningToCooling": 100, "coolingToAvailable": 100, "availableToPrepared": 1,
		"availableToPrepareResult": 2, "availableToStarting": 3, "availableToAuthorizeResult": 4, "availableToServing": 30, "cleaningToServing": 230}
	if got := rep.Runs[2].Intervals; !maps.Equal(got, want) {
		t.Errorf("run 3 has the intervals %v, want %v", got, want)
	}
}

// Nineteen runs give no statistics, and the report still lists all twenty.
func TestReportIncomplete(t *testing.T) {
	dir := writeStudy(t)
	if err := os.Remove(runDir(dir, 3) + ".json"); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if got := run([]string{"-report=" + dir}, &out, &stderr); got != 1 || !strings.Contains(stderr.String(), "19 of 20 runs have their times") {
		t.Errorf("run() = %d, %q; want 1 and that 19 runs count", got, stderr.String())
	}
	var rep report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || len(rep.Runs) != 20 || rep.Runs[2].Excluded == "" || rep.Intervals != nil {
		t.Errorf("the report is %+v, %v; want 20 runs, run 3 excluded and no intervals", rep, err)
	}
}
