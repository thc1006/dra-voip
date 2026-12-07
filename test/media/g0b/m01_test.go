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

package g0b

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
)

// fakeOps records each step of a run; fail makes the named step fail.
type fakeOps struct {
	t     *testing.T
	steps []string
	fail  map[string]error
	why   map[string][]string
	t0    time.Time
	n     int
}

func (o *fakeOps) step(name string) error { o.steps = append(o.steps, name); return o.fail[name] }

func (o *fakeOps) now() time.Time { o.n++; return o.t0.Add(time.Duration(o.n) * time.Second) }

func (o *fakeOps) preCheck(context.Context, RunContext) ([]string, error) {
	return o.why["preCheck"], o.step("preCheck")
}

func (o *fakeOps) clearNeedsRevert(string) error { return o.step("clearNeedsRevert") }

// runFake runs M01 on o and reads back its gates and verdict, which must
// pass their checks.
func runFake(t *testing.T, o *fakeOps) (Session, lab.GatesRecord) {
	o.t, o.t0 = t, time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	d := testDeps(t, newLabFake(t))
	rc := RunContext{RunID: "20261207T120000Z-a1b2", Dir: filepath.Join(t.TempDir(), "run"), Sets: Sets{Boot: d.Lab.Names(), Steal: d.Lab.StealHosts(), Clock: []string{"ua-1", "ua-2"}}}
	s, err := runM01(context.Background(), o, d, rc, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var g lab.GatesRecord
	var v lab.FinalVerdict
	for name, x := range map[string]any{"gates.json": &g, "verdict.json": &v} {
		b, err := os.ReadFile(filepath.Join(rc.Dir, "lab", name))
		if err == nil {
			err = json.Unmarshal(b, x)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := g.Validate(d.Build.BuildID, rc.RunID, GateNames, rc.Sets.Clock); err != nil {
		t.Errorf("gates.json: %v", err)
	}
	if err := v.Check(d.Build.BuildID, rc.RunID); err != nil || v.OK != s.Verdict.OK {
		t.Errorf("verdict.json: %v", err)
	}
	return s, g
}

func TestRunM01Gates(t *testing.T) {
	o := &fakeOps{why: map[string][]string{"preCheck": {"precondition/lab-snapshot-state: half done"}}}
	s, g := runFake(t, o)
	if s.Verdict.OK || g.Passed() || s.Verdict.Parts[0].OK || !slices.Equal(o.steps, []string{"preCheck"}) {
		t.Errorf("steps %q, verdict %+v", o.steps, s.Verdict)
	}
	// The other gates are not part of this version: they never run.
	o = &fakeOps{}
	s, g = runFake(t, o)
	if !slices.Equal(o.steps, []string{"preCheck", "clearNeedsRevert"}) || g.Passed() || !s.End.After(s.Start) {
		t.Errorf("steps %q, gates passed %v", o.steps, g.Passed())
	}
}
