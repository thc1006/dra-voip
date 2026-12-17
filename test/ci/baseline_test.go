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
