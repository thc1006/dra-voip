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

package ci

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// A dispatch that leaves the oracle input as it is runs a baseline with
// the approved G0a docker oracle, and a calibration with the seed file.
func TestBaselineOracle(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/baseline.yml")
	if err != nil {
		t.Fatal(err)
	}
	// YAML 1.1 reads the key on as true.
	var wf struct {
		On struct {
			WorkflowDispatch struct {
				Inputs map[string]struct {
					Default string `json:"default"`
				} `json:"inputs"`
			} `json:"workflow_dispatch"`
		} `json:"true"`
	}
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	def := wf.On.WorkflowDispatch.Inputs["oracle"].Default
	run := step(t, load(t, "baseline.yml").Jobs["baseline"], "Run the suite")
	const docker = "test/media/oracle/approved/4104a4ef0bbbf2a31f76fc10c428c41d511388a3d88545bc6a55bde8fa7c563d.json"
	tests := []struct {
		purpose, oracle, want string
	}{
		{purpose: "baseline", oracle: def, want: docker},
		{purpose: "calibration", oracle: def, want: "test/media/oracle-v1.json"},
		{purpose: "baseline", oracle: "o.json", want: "o.json"},
		{purpose: "calibration", oracle: "o.json", want: "o.json"},
	}
	for _, tc := range tests {
		dir := t.TempDir()
		// g0run records its calls and makes a suite with every run captured.
		fake := `#!/bin/sh
echo "$*" >>calls
if [ "$1 $2" = "suite new" ]; then mkdir s && echo '{"runs":[{"runID":"r1"}]}' >s/suite.json && echo s; fi
`
		if err := os.MkdirAll(filepath.Join(dir, "_output/bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "_output/bin/g0run"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PURPOSE="+tc.purpose, "ONLY=", "ORACLE="+tc.oracle, "GITHUB_OUTPUT="+filepath.Join(dir, "output"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s, oracle %q: %v; output: %s", tc.purpose, tc.oracle, err, out)
		}
		calls, err := os.ReadFile(filepath.Join(dir, "calls"))
		if err != nil {
			t.Fatal(err)
		}
		for call := range strings.Lines(string(calls)) {
			if !strings.Contains(strings.TrimSpace(call)+" ", " -oracle "+tc.want+" ") {
				t.Errorf("%s, oracle %q: g0run %s, want -oracle %s", tc.purpose, tc.oracle, strings.TrimSpace(call), tc.want)
			}
		}
	}
	if _, err := os.Stat("../../" + docker); err != nil {
		t.Error(err)
	}
}

// The job of a baseline fails when an item has fewer than three runs that
// stand and hold, and its summary says which runs hold.
func TestBaselineRunsHold(t *testing.T) {
	script := step(t, load(t, "baseline.yml").Jobs["baseline"], "Check that each item has three runs that hold")
	const m01 = `{"caseID":"M01","runID":"a1","result":{"decision":"keep"}},{"caseID":"M01","runID":"a2","result":{"decision":"keep"}},`
	tests := []struct {
		name, runs string
		held       map[string]bool // by run ID; a run without an entry has no run.json
		ok         bool
		row        string
	}{
		{"three hold", m01 + `{"caseID":"M01","runID":"a3","result":{"decision":"keep"}}`,
			map[string]bool{"a1": true, "a2": true, "a3": true}, true, "| M01 | 3 | a1 holds, a2 holds, a3 holds |"},
		{"a rerun in place of one", m01 + `{"caseID":"M01","runID":"a3","result":{"decision":"rerun"}},{"caseID":"M01","runID":"a4","result":{"decision":"keep"}}`,
			map[string]bool{"a1": true, "a2": true, "a3": false, "a4": true}, true, "| M01 | 3 | a1 holds, a2 holds, a3 does not count, a4 holds |"},
		{"one kept that does not hold", m01 + `{"caseID":"M01","runID":"a3","result":{"decision":"keep"}}`,
			map[string]bool{"a1": true, "a2": true, "a3": false}, false, "| M01 | 2 | a1 holds, a2 holds, a3 does not hold |"},
		{"one that holds but does not count", m01 + `{"caseID":"M01","runID":"a3","result":{"decision":"uncounted"}}`,
			map[string]bool{"a1": true, "a2": true, "a3": true}, false, "| M01 | 2 | a1 holds, a2 holds, a3 does not count |"},
		{"one without run.json", m01 + `{"caseID":"M01","runID":"a3","result":{"decision":"keep"}}`,
			map[string]bool{"a1": true, "a2": true}, false, "| M01 | 2 | a1 holds, a2 holds, a3 does not hold |"},
		{"one not captured", m01 + `{"caseID":"M01"}`,
			map[string]bool{"a1": true, "a2": true}, false, "| M01 | 2 | a1 holds, a2 holds, not captured |"},
		{"another item", m01 + `{"caseID":"M01","runID":"a3","result":{"decision":"keep"}},{"caseID":"T8","variant":"400ms","runID":"b1","result":{"decision":"keep"}}`,
			map[string]bool{"a1": true, "a2": true, "a3": true, "b1": true}, false, "| T8 400ms | 1 | b1 holds |"},
		{"another variant", m01 + `{"caseID":"M01","runID":"a3","result":{"decision":"keep"}},{"caseID":"M01","variant":"g722","runID":"b1","result":{"decision":"keep"}}`,
			map[string]bool{"a1": true, "a2": true, "a3": true, "b1": true}, false, "| M01 g722 | 1 | b1 holds |"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{"suite.json": `{"runs":[` + tc.runs + `]}`}
			for id, held := range tc.held {
				files[id+"/run.json"] = fmt.Sprintf(`{"runID":%q,"outcome":{"holds":%t}}`, id, held)
			}
			for name, s := range files {
				p := filepath.Join(dir, name)
				if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(s), 0o644)); err != nil {
					t.Fatal(err)
				}
			}
			summary := filepath.Join(dir, "summary.md")
			cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", script)
			cmd.Env = append(os.Environ(), "DIR="+dir, "GITHUB_STEP_SUMMARY="+summary)
			if out, err := cmd.CombinedOutput(); (err == nil) != tc.ok {
				t.Errorf("the step ended with %v, want success %t; output: %s", err, tc.ok, out)
			}
			if b, err := os.ReadFile(summary); err != nil || !strings.Contains(string(b), tc.row+"\n") {
				t.Errorf("summary %q, %v; want the row %q", b, err, tc.row)
			}
		})
	}
}
