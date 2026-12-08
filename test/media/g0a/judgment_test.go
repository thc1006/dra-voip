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

package g0a

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// judgedRun is the evidence of an M01 run for purpose, with its host
// state readings, analysis file and edit applied to the evidence input.
func judgedRun(t *testing.T, purpose runjson.Purpose, edit func(in *EvidenceInput)) (runjson.Run, string) {
	t.Helper()
	r, dir := smokeRunIn(t, func(dir string, in *EvidenceInput) {
		s := HostState{Bridge: runjson.BridgeFlags{Name: "podman4"}, Ruleset: runjson.Ruleset{RulesetSHA256: runjson.SHA256(strings.Repeat("ab", 32))},
			Containers: &runjson.Containers{Running: 5, Internal: 5}}
		for _, name := range HostStateFiles {
			if err := WriteHostState(filepath.Join(dir, name), s); err != nil {
				t.Fatal(err)
			}
		}
		in.Purpose, in.Seed = purpose, &runjson.Seed{Value: 4242, Controls: []runjson.SeedControl{"tone-phase"}}
		edit(in)
		if err := analysis.Write(dir, analysis.Analysis{Judgments: in.Judgments}); err != nil {
			t.Fatal(err)
		}
	})
	r.Smoke = nil
	return r, dir
}

func TestRunJSONBaseline(t *testing.T) {
	t0 := time.Unix(1764806400, 0).UTC()
	ab := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	r, dir := judgedRun(t, "baseline", func(in *EvidenceInput) {
		in.OracleSHA256, in.Outcome = runjson.SHA256(strings.Repeat("cd", 32)), &runjson.Outcome{Declared: "pass", Holds: true}
		in.Judgments = []judge.Judgment{{ID: "pass-ua-a", Direction: ab, Kind: "pass", Result: judge.Holds,
			Evidence: []string{"bridge", "ua-b-wav"}, EvidenceFrom: t0.Add(time.Second), EvidenceTo: t0.Add(3 * time.Second),
			Notes: []string{"in the analysis file only"}}}
		in.FirstRTPOffsets = map[runjson.DirectionKey]time.Duration{{CallID: "c1", From: "ua-a", To: "ua-b"}: 21375 * time.Microsecond}
	})
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	from, to := t0.Add(time.Second), t0.Add(3*time.Second)
	want := []runjson.Judgment{{ID: "pass-ua-a", Direction: &runjson.DirectionKey{CallID: "c1", From: "ua-a", To: "ua-b"}, Kind: "pass",
		Result: "holds", Evidence: []runjson.ID{"bridge", "ua-b-wav"}, EvidenceFrom: &from, EvidenceTo: &to, MaintenanceSensitive: true}}
	if !reflect.DeepEqual(r.Judgments, want) {
		t.Errorf("judgments\n%+v\nwant\n%+v", r.Judgments, want)
	}
	for _, d := range r.Directions {
		if got := d.FirstRTPOffsetMs; (d.From == "ua-a") != (got != nil) || got != nil && *got != 21.375 {
			t.Errorf("direction from %s: firstRTPOffsetMs %v", d.From, got)
		}
	}
	if r.Purpose != "baseline" || r.Seed.Value != 4242 || r.OracleSHA256 == "" || r.G0aBridgeNetfilter == nil {
		t.Errorf("run %+v", r)
	}
}

func TestRunJSONCalibration(t *testing.T) {
	r, dir := judgedRun(t, "calibration", func(in *EvidenceInput) {
		in.Calibration = &runjson.Calibration{Included: true}
	})
	if err := WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	// No oracle yet: calibration makes it.
	if r.Purpose != "calibration" || r.Calibration == nil || r.OracleSHA256 != "" || len(r.CaptureHealth) != 1 {
		t.Errorf("run %+v", r)
	}
}
