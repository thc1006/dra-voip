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
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// An observation the run already holds is judged with the judge's, a
// file the judge cannot read voids the run, and verdict.json, in out and
// not in the run's directory, lists both with the verdict and nothing else.
func TestJudgeFiles(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	r := VariantRun{Observations: []Observation{{Kind: "runner-check", Result: "fail", Reasons: []runjson.Reason{"x"}}}}
	unread := func(string) ([]Observation, error) { return nil, errors.New("no node.log") }
	if err := r.JudgeFiles("D12", dir, out, unread); err != nil {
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
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(keys)); !slices.Equal(got, []string{"case", "observations", "verdict"}) {
		t.Errorf("verdict.json has keys %q, want case, observations and verdict", got)
	}
	var v struct {
		Case         string
		Observations []Observation
		Verdict      runjson.Verdict
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if v.Case != "D12" || len(v.Observations) != 2 || v.Observations[0].Kind != "runner-check" ||
		v.Observations[1].Kind != "d12-evidence" || v.Observations[1].Reasons[0] != "observation-requirement/d12-evidence: no node.log" || v.Verdict.Value != "FAIL" {
		t.Errorf("verdict.json = %s, want case D12 with runner-check, d12-evidence and FAIL", b)
	}
}

// A judge that returns no observation voids the run, also when the runner's
// own checks hold.
func TestJudgeFilesNoObservation(t *testing.T) {
	dir := t.TempDir()
	r := VariantRun{Observations: []Observation{{Kind: "runner-check", Result: "holds"}}}
	if err := r.JudgeFiles("D12", dir, dir, func(string) ([]Observation, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	want := runjson.Reason("observation-requirement/d12-evidence: the judge made no observation")
	if r.Verdict.Value != "INVALID" || !slices.Equal(r.Verdict.Reasons, []runjson.Reason{want}) {
		t.Errorf("verdict = %s %q, want INVALID %q", r.Verdict.Value, r.Verdict.Reasons, want)
	}
}

// What the judge observed beside its error still counts.
func TestJudgeFilesFailBesideError(t *testing.T) {
	dir := t.TempDir()
	r := VariantRun{}
	err := r.JudgeFiles("M16", dir, dir, func(string) ([]Observation, error) {
		return []Observation{{Kind: "gatefault-calls", Result: "fail", Reasons: []runjson.Reason{"x"}}}, errors.New("no node.log")
	})
	if err != nil || r.Verdict.Value != "FAIL" || len(r.Observations) != 2 || r.Observations[1].Kind != "m16-evidence" {
		t.Errorf("JudgeFiles = %v, %+v, verdict %+v; want FAIL with gatefault-calls and m16-evidence", err, r.Observations, r.Verdict)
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
	if events, err := WatchEvents[struct{ Name string }](file); err != nil || len(events) != 2 || events[0].Type != "ADDED" || events[1].Type != "MODIFIED" {
		t.Errorf("WatchEvents = %+v, %v; want ADDED then MODIFIED", events, err)
	}
	if err := os.WriteFile(file, []byte(watch[:20]), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Watched[struct{ Name string }](file); err == nil {
		t.Errorf("Watched of a cut event = %+v, want an error", got)
	}
}
