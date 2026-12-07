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
	"errors"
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

func (o *fakeOps) startMonitors(context.Context, RunContext) (monitorSet, error) {
	return fakeMons{o}, o.step("startMonitors")
}

func (o *fakeOps) preRun(context.Context, RunContext) (GateResult, error) {
	g := GateResult{NotStarted: o.why["preRun"], Ran: slices.Clone(GateNames[5:18]),
		ConvergenceSeconds: map[string]float64{"ua-1": 1, "ua-2": 2}}
	if len(g.NotStarted) == 0 {
		g.Ran = append(g.Ran, lab.ConvergenceGate)
	}
	return g, o.step("preRun")
}

func (o *fakeOps) startProbes(_ context.Context, rc RunContext) (probeSet, error) {
	for _, vm := range rc.Sets.Clock {
		if err := os.MkdirAll(filepath.Dir(probeFile(rc, vm)), 0o700); err != nil {
			o.t.Fatal(err)
		}
		if err := os.WriteFile(probeFile(rc, vm), []byte(probeLines(9800, 300, 0, 0)+"final 0 0 vmboot 200 7\n"), 0o600); err != nil {
			o.t.Fatal(err)
		}
	}
	return fakeProbes{o}, o.step("startProbes")
}

func (o *fakeOps) clearNeedsRevert(string) error { return o.step("clearNeedsRevert") }

type fakeMons struct{ o *fakeOps }

func (m fakeMons) Stop(context.Context) ([]MonitorRecord, error) {
	_ = m.o.step("stopMonitors")
	var recs []MonitorRecord
	for _, src := range judgedSources {
		recs = append(recs, MonitorRecord{Source: src, Host: "ua-1", Ready: true, End: EndStopped, From: m.o.t0, To: m.o.t0.Add(time.Hour)})
	}
	return recs, nil
}
func (fakeMons) ClockEvents() map[string]int { return map[string]int{} }
func (fakeMons) BootChanged() []string       { return nil }
func (fakeMons) Chronyd(string) []string     { return nil }

type fakeProbes struct{ o *fakeOps }

func (p fakeProbes) PreRun(context.Context) ([]PreRunResult, error) {
	_ = p.o.step("probePreRun")
	return []PreRunResult{{VM: "ua-1", From: HostNS(9e9), To: HostNS(10e9)}, {VM: "ua-2", From: HostNS(9e9), To: HostNS(10e9)}}, nil
}

func (p fakeProbes) Stop(_ context.Context, rs []Reading) (map[string]TailCoverage, error) {
	_ = p.o.step("stopProbes")
	if len(rs) == 0 {
		return nil, errors.New("no readings")
	}
	return map[string]TailCoverage{"ua-1": {Covered: true}, "ua-2": {Covered: true}}, nil
}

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
	for _, tc := range []struct {
		name  string
		o     *fakeOps
		steps []string
	}{
		{"precheck", &fakeOps{why: map[string][]string{"preCheck": {"precondition/lab-snapshot-state: half done"}}}, []string{"preCheck"}},
		{"monitor", &fakeOps{fail: map[string]error{"startMonitors": errors.New("observation-requirement/monitor-ready: x")}},
			[]string{"preCheck", "startMonitors", "stopMonitors"}},
		{"gate", &fakeOps{why: map[string][]string{"preRun": {"precondition/lab-table: missing"}}},
			[]string{"preCheck", "startMonitors", "preRun", "stopMonitors"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, g := runFake(t, tc.o)
			if s.Verdict.OK || g.Passed() || s.Verdict.Parts[0].OK || !slices.Equal(tc.o.steps, tc.steps) {
				t.Errorf("steps %q, verdict %+v", tc.o.steps, s.Verdict)
			}
		})
	}
	o := &fakeOps{}
	s, g := runFake(t, o)
	// The measurement is not part of this version: image-id never runs.
	want := []string{"preCheck", "startMonitors", "preRun", "startProbes", "probePreRun", "stopProbes", "stopMonitors", "clearNeedsRevert"}
	if !slices.Equal(o.steps, want) || g.Passed() || len(s.PreRun) != 2 || !s.End.After(s.Start) {
		t.Errorf("steps %q, gates passed %v", o.steps, g.Passed())
	}
}
