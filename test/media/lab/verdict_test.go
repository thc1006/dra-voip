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

package lab

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	vBuild = "lab-20261207T100000Z-a1b2"
	vRun   = "20261207T110000Z-c3d4"
)

var (
	vNames = []string{"lab-build", "needs-revert", "chrony-convergence", "epsilon-rel"}
	vVMs   = []string{"ua-1", "ua-2"}
)

func passedGates() GatesRecord {
	g := GatesRecord{Schema: GatesSchema, BuildID: vBuild, RunID: vRun, Names: vNames, VMs: vVMs,
		ConvergenceSeconds: map[string]float64{"ua-1": 3.5, "ua-2": 4}, ConvergenceWallSeconds: 4.1}
	for _, n := range vNames {
		g.Gates = append(g.Gates, GateOutcome{Name: n, Ran: true, OK: true})
	}
	return g
}

func TestGatesRecordValidate(t *testing.T) {
	failed := passedGates()
	failed.Gates[1] = GateOutcome{Name: "needs-revert", Ran: true, Reason: "precondition/needs-revert: run x"}
	failed.Gates[2] = GateOutcome{Name: "chrony-convergence"}
	failed.Gates[3] = GateOutcome{Name: "epsilon-rel"}
	failed.ConvergenceSeconds = nil
	for _, tc := range []struct {
		name string
		edit func(g *GatesRecord)
		ok   bool
	}{
		{"passed", func(*GatesRecord) {}, true},
		{"a failure, the rest not run", func(g *GatesRecord) { *g = failed }, true},
		{"empty", func(g *GatesRecord) { *g = GatesRecord{} }, false},
		{"another run", func(g *GatesRecord) { g.RunID = "20261207T100000Z-0000" }, false},
		{"another build", func(g *GatesRecord) { g.BuildID = "lab-20261206T100000Z-a1b2" }, false},
		{"schema", func(g *GatesRecord) { g.Schema = 2 }, false},
		{"a gate missing", func(g *GatesRecord) { g.Gates = g.Gates[:3] }, false},
		{"a gate twice", func(g *GatesRecord) { g.Gates[3] = g.Gates[0] }, false},
		{"an unknown gate", func(g *GatesRecord) { g.Gates[3].Name = "x" }, false},
		{"names other than the set", func(g *GatesRecord) { g.Names = g.Names[1:] }, false},
		{"other VMs", func(g *GatesRecord) { g.VMs = []string{"ua-1"} }, false},
		{"convergence ran, a UA missing", func(g *GatesRecord) { delete(g.ConvergenceSeconds, "ua-2") }, false},
		{"not run but ok", func(g *GatesRecord) { g.Gates[2].Ran = false }, false},
		{"failed without reason", func(g *GatesRecord) { g.Gates[0].OK = false }, false},
		{"ok with a reason", func(g *GatesRecord) { g.Gates[0].Reason = "x" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := passedGates()
			tc.edit(&g)
			if err := g.Validate(vBuild, vRun, vNames, vVMs); (err == nil) != tc.ok {
				t.Errorf("Validate = %v, want ok %v", err, tc.ok)
			}
		})
	}
	g := passedGates()
	g.BuildID = ""
	if err := g.Validate("", vRun, vNames, vVMs); err != nil {
		t.Errorf("a run without a current build: %v", err)
	}
}

func TestGatesRecordPassed(t *testing.T) {
	g := passedGates()
	if !g.Passed() {
		t.Error("every gate ran and is ok: not passed")
	}
	g.Gates[1].OK, g.Gates[1].Reason = false, "precondition/needs-revert: x"
	if g.Passed() {
		t.Error("a failed gate passed")
	}
	g = passedGates()
	g.Gates[3] = GateOutcome{Name: "epsilon-rel"}
	if g.Passed() {
		t.Error("a gate that did not run passed")
	}
	if (GatesRecord{}).Passed() {
		t.Error("an empty record passed")
	}
}

func goodVerdict() FinalVerdict {
	v := FinalVerdict{Schema: VerdictSchema, BuildID: vBuild, RunID: vRun, OK: true}
	for _, n := range VerdictParts {
		v.Parts = append(v.Parts, VerdictPart{Name: n, OK: true})
	}
	return v
}

func TestFinalVerdictCheck(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(v *FinalVerdict)
		ok   bool
	}{
		{"ok", func(*FinalVerdict) {}, true},
		{"a failed part", func(v *FinalVerdict) {
			v.OK, v.Parts[2] = false, VerdictPart{Name: "clock", Reasons: []string{"observation-requirement/probe-coverage: ua-2"}}
		}, true},
		{"empty", func(v *FinalVerdict) { *v = FinalVerdict{} }, false},
		{"a part missing", func(v *FinalVerdict) { v.Parts = v.Parts[1:] }, false},
		{"a part twice", func(v *FinalVerdict) { v.Parts[1] = v.Parts[0] }, false},
		{"ok over a failed part", func(v *FinalVerdict) { v.Parts[2] = VerdictPart{Name: "clock", Reasons: []string{"x"}} }, false},
		{"not ok over good parts", func(v *FinalVerdict) { v.OK = false }, false},
		{"a failed part without reason", func(v *FinalVerdict) { v.OK, v.Parts[2].OK = false, false }, false},
		{"another run", func(v *FinalVerdict) { v.RunID = "20261207T100000Z-0000" }, false},
		{"another build", func(v *FinalVerdict) { v.BuildID = "" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := goodVerdict()
			tc.edit(&v)
			if err := v.Check(vBuild, vRun); (err == nil) != tc.ok {
				t.Errorf("Check = %v, want ok %v", err, tc.ok)
			}
		})
	}
}

func TestGateRecordsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []any{passedGates(), goodVerdict()} {
		path := filepath.Join(dir, "r.json")
		if err := WriteRecord(path, v); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got := reflect.New(reflect.TypeOf(v))
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(got.Interface()); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Elem().Interface(), v) {
			t.Errorf("read back %+v, want %+v", got.Elem().Interface(), v)
		}
	}
}
