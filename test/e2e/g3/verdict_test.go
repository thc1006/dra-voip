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

package g3

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// An observation the run already holds is judged with the case's, and
// verdict.json, in out and not in the run's directory, lists both.
func TestJudgeKeepsObservations(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	r := g1.VariantRun{Observations: []g1.Observation{{Kind: "runner-check", Result: "fail", Reasons: []runjson.Reason{"x"}}}}
	if err := Judge(&r, "D12", dir, out); err != nil {
		t.Fatal(err)
	}
	if r.Verdict.Value != "FAIL" {
		t.Errorf("verdict = %s %q, want FAIL from runner-check", r.Verdict.Value, r.Verdict.Reasons)
	}
	if _, err := os.Stat(filepath.Join(dir, "verdict.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("verdict.json in the run's directory: %v, want none", err)
	}
	b, err := os.ReadFile(filepath.Join(out, "verdict.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Case         string
		Observations []g1.Observation
		Verdict      runjson.Verdict
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if v.Case != "D12" || len(v.Observations) != 2 || v.Observations[0].Kind != "runner-check" ||
		v.Observations[1].Kind != "d12-evidence" || v.Verdict.Value != "FAIL" {
		t.Errorf("verdict.json = %s, want case D12 with runner-check, d12-evidence and FAIL", b)
	}
}
