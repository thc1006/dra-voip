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

package g1

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// An observation the run already holds is judged with the judge's, a
// file the judge cannot read voids the run, and verdict.json lists both
// and the cases the verdict also stands for.
func TestJudgeFiles(t *testing.T) {
	dir := t.TempDir()
	r := VariantRun{Observations: []Observation{{Kind: "runner-check", Result: "fail", Reasons: []runjson.Reason{"x"}}}}
	unread := func(string) ([]Observation, error) { return nil, errors.New("no node.log") }
	if err := r.JudgeFiles("M16", dir, unread, "NG10"); err != nil {
		t.Fatal(err)
	}
	if r.Verdict.Value != "FAIL" {
		t.Errorf("verdict = %s %q, want FAIL from runner-check", r.Verdict.Value, r.Verdict.Reasons)
	}
	b, err := os.ReadFile(filepath.Join(dir, "verdict.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Case         string
		Also         []string
		Observations []Observation
		Verdict      runjson.Verdict
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if v.Case != "M16" || !slices.Equal(v.Also, []string{"NG10"}) || len(v.Observations) != 2 || v.Observations[0].Kind != "runner-check" ||
		v.Observations[1].Kind != "m16-evidence" || v.Observations[1].Reasons[0] != "observation-requirement/m16-evidence: no node.log" || v.Verdict.Value != "FAIL" {
		t.Errorf("verdict.json = %s, want case M16, also NG10, runner-check, m16-evidence and FAIL", b)
	}
}

func TestWatched(t *testing.T) {
	file := filepath.Join(t.TempDir(), "pods-watch.json")
	watch := `{"type":"ADDED","object":{"name":"relay-1"}}` + "\n" + `{"type":"MODIFIED","object":{"name":"relay-2"}}` + "\n"
	if err := os.WriteFile(file, []byte(watch), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Watched[struct{ Name string }](file)
	if err != nil || len(got) != 2 || got[0].Name != "relay-1" || got[1].Name != "relay-2" {
		t.Errorf("Watched = %+v, %v; want relay-1 then relay-2", got, err)
	}
	if err := os.WriteFile(file, []byte(watch[:20]), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Watched[struct{ Name string }](file); err == nil {
		t.Errorf("Watched of a cut event = %+v, want an error", got)
	}
}
