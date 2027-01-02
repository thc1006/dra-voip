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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// fakeOps records each step of a run; fail makes the named step fail.
type fakeOps struct {
	t     *testing.T
	steps []string
	fail  map[string]error
	why   map[string][]string
	ctx   func() // called in the call, as a cancel
	// teardownErr is the error of the context teardown got, teardownLeft
	// the time left on it.
	teardownErr  error
	teardownLeft time.Duration
	slowStop     time.Duration // how long the monitors take to stop
	abort        chan struct{}
	t0           time.Time
	n            int
	callLen      time.Duration // the duration of the call it ran
	workload     bool          // what recordBuild was told
	g2           bool          // run on the G2 path
	redos        int           // tries of the call that it gives up
	sleptMu      sync.Mutex
	slept        []time.Duration // each sleep of the run's Deps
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
	g := GateResult{NotStarted: o.why["preRun"], Ran: slices.Clone(lab.GateNames[5:21]),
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

func (o *fakeOps) markNeedsRevert(string) error { return o.step("markNeedsRevert") }
func (o *fakeOps) bumpRunCount() error          { return o.step("bumpRunCount") }
func (o *fakeOps) push(context.Context, RunContext, g0a.Call) error {
	return o.step("push")
}

func (o *fakeOps) startNAT(context.Context, RunContext) error { return o.step("startNAT") }

func (o *fakeOps) saveNAT(_ context.Context, _ RunContext, when string) error {
	return o.step("saveNAT " + when)
}

func (o *fakeOps) startNetem(context.Context, RunContext, []netemTap) (netemSet, []string, error) {
	return fakeNetem{o}, o.why["startNetem"], o.step("startNetem")
}

type fakeNetem struct{ o *fakeOps }

func (n fakeNetem) Stop(context.Context) error { return n.o.step("stopNetem") }

func (o *fakeOps) startCaptures(context.Context, RunContext) (captureSet, error) {
	return fakeCaps{o}, o.step("startCaptures")
}
func (o *fakeOps) startWorkload(context.Context, RunContext, g0a.Call) error {
	return o.step("startWorkload")
}
func (o *fakeOps) checkImages(context.Context, RunContext, g0a.Call) []string {
	_ = o.step("checkImages")
	return o.why["checkImages"]
}

func (o *fakeOps) call(ctx context.Context, rc RunContext, c g0a.Call, _ <-chan struct{}, redo again) (time.Time, error) {
	o.callLen = c.Duration
	for n := range o.redos {
		if _, err := redo(ctx, n+1); err != nil {
			return time.Time{}, err
		}
	}
	if o.ctx != nil {
		o.ctx()
	}
	return o.t0.Add(30 * time.Second), o.step("call")
}

func (o *fakeOps) pull(_ context.Context, rc RunContext, c g0a.Call) error {
	for _, ua := range []string{c.Caller, c.Callee} {
		// Polls on the VM's clock at 10000 and 10180 ms; the probes go
		// to 10300 ms.
		if err := os.WriteFile(filepath.Join(rc.Dir, ua, "out", "wavpoll.txt"), []byte("10000000000 10010000000 0\n10170000000 10180000000 44\n"), 0o644); err != nil {
			o.t.Fatal(err)
		}
	}
	return o.step("pull")
}

func (o *fakeOps) postRun(context.Context, RunContext, GateResult) (After, error) {
	return After{Changed: o.why["postRun"]}, o.step("postRun")
}
func (o *fakeOps) teardown(ctx context.Context, _ RunContext) (error, error) {
	o.teardownErr = ctx.Err()
	if d, ok := ctx.Deadline(); ok {
		o.teardownLeft = time.Until(d)
	}
	return o.step("teardown"), o.fail["kamailio-log"]
}
func (o *fakeOps) clearNeedsRevert(string) error { return o.step("clearNeedsRevert") }
func (o *fakeOps) recordBuild(_ context.Context, _ RunContext, workload bool) error {
	o.workload = workload
	return o.step("recordBuild")
}
func (o *fakeOps) writeRunJSON(RunContext, Session, g0a.Call) error {
	return o.step("writeRunJSON")
}
func (o *fakeOps) analyze(RunContext, g0a.Call) []g0a.Check {
	_ = o.step("analyze")
	return []g0a.Check{{Name: "call confirmed", Err: o.fail["smoke"]}}
}
func (o *fakeOps) chooseRelay(RunContext, g0a.Call) error { return o.step("chooseRelay") }

type fakeMons struct{ o *fakeOps }

func (m fakeMons) Stop(context.Context) ([]MonitorRecord, error) {
	_ = m.o.step("stopMonitors")
	time.Sleep(m.o.slowStop) //nolint:forbidigo // the fake monitors stop slowly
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
	r := []PreRunResult{{VM: "ua-1", From: HostNS(9e9), To: HostNS(10e9)}, {VM: "ua-2", From: HostNS(9e9), To: HostNS(10e9)}}
	if why := p.o.why["probePreRun"]; len(why) > 0 {
		r[1].Reason = why[0]
	}
	return r, nil
}

func (p fakeProbes) Stop(_ context.Context, rs []Reading) (map[string]TailCoverage, error) {
	_ = p.o.step("stopProbes")
	if len(rs) == 0 {
		return nil, errors.New("no readings")
	}
	return map[string]TailCoverage{"ua-1": {Covered: true}, "ua-2": {Covered: true}}, nil
}

type fakeCaps struct{ o *fakeOps }

func (c fakeCaps) Stop(context.Context) (map[string]g0a.StopResult, error) {
	return nil, c.o.step("stopCaptures")
}
func (fakeCaps) BridgeDone() <-chan struct{} { return nil }

// runFake runs M01 on o and reads back its gates and verdict, which must
// pass their checks.
func runFake(t *testing.T, o *fakeOps) (Session, lab.GatesRecord) {
	return runFakeItem(t, o, nil)
}

// testOracle is a test item's oracle, as g0run lab loads for each item.
var testOracle = oracle.Params{Tone: oracle.Tone{Amplitude: g0a.DefaultTone.Amplitude, Phases: g0a.DefaultTone.Phases}}

// runFakeItem is runFake of item it, with testOracle if it has none.
func runFakeItem(t *testing.T, o *fakeOps, it *Item) (Session, lab.GatesRecord) {
	if it != nil && it.Oracle.Tone.Amplitude == 0 {
		it.Oracle = testOracle
	}
	o.t, o.t0 = t, time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	d := testDeps(t, newLabFake(t))
	d.G2, d.Topology.G2 = o.g2, o.g2
	sleep := d.Sleep
	d.Sleep = func(ctx context.Context, dt time.Duration) error {
		o.sleptMu.Lock()
		o.slept = append(o.slept, dt)
		o.sleptMu.Unlock()
		return sleep(ctx, dt)
	}
	rc := RunContext{RunID: "20261207T120000Z-a1b2", Dir: filepath.Join(t.TempDir(), "run"), Sets: Sets{Boot: d.Lab.Names(), Steal: d.Lab.StealHosts(), Clock: []string{"ua-1", "ua-2"}}, Item: it}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if o.abort != nil {
		ctx = WithAbort(ctx, o.abort)
	}
	if o.ctx != nil {
		o.ctx = cancel
	}
	s, err := runM01(ctx, o, d, rc, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second})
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
	if err := g.Validate(d.Build.BuildID, rc.RunID, lab.GateNames, rc.Sets.Clock); err != nil {
		t.Errorf("gates.json: %v", err)
	}
	if err := v.Check(d.Build.BuildID, rc.RunID); err != nil || v.OK != s.Verdict.OK {
		t.Errorf("verdict.json: %v", err)
	}
	return s, g
}

// The captures run on a second after the call's end, three on the G2 path.
func TestRunM01CaptureTail(t *testing.T) {
	for _, g2 := range []bool{false, true} {
		o := &fakeOps{g2: g2}
		runFake(t, o)
		if got := slices.Contains(o.slept, 3*time.Second); got != g2 || !g2 && !slices.Contains(o.slept, time.Second) {
			t.Errorf("G2 %v: slept %v", g2, o.slept)
		}
	}
}

func TestRunM01Order(t *testing.T) {
	o := &fakeOps{}
	s, g := runFake(t, o)
	want := []string{"preCheck", "startMonitors", "preRun", "startProbes", "probePreRun", "markNeedsRevert", "bumpRunCount",
		"startNetem", "push", "startCaptures", "startWorkload", "checkImages", "call", "pull", "stopProbes", "stopNetem", "stopCaptures", "postRun",
		"stopMonitors", "recordBuild", "teardown", "analyze", "writeRunJSON", "clearNeedsRevert"}
	if !slices.Equal(o.steps, want) {
		t.Errorf("steps\n%q\nwant\n%q", o.steps, want)
	}
	if !s.Verdict.OK || !g.Passed() || len(s.Readings) != 8 || !s.End.After(s.Start) || !o.workload {
		t.Errorf("verdict %+v, gates passed %v, %d readings, workload recorded %v", s.Verdict, g.Passed(), len(s.Readings), o.workload)
	}
}

// A G2 run's Kamailio is the chart's: the run lays out no G0 config.
func TestRunM01G2KamailioConfig(t *testing.T) {
	s, _ := runFake(t, &fakeOps{g2: true})
	if entries, err := os.ReadDir(filepath.Join(s.Dir, "kamailio")); err != nil || len(entries) > 0 {
		t.Errorf("kamailio/ has %v, %v; want it empty", entries, err)
	}
}

// rulesLoaded has checkModules find the modules of any rule.
func rulesLoaded(t *testing.T) {
	old := checkModules
	t.Cleanup(func() { checkModules = old })
	checkModules = func(...string) (runjson.Reason, error) { return "", nil }
}

func TestRunM01KernelModule(t *testing.T) {
	old := checkModules
	t.Cleanup(func() { checkModules = old })
	var got []string
	checkModules = func(rules ...string) (runjson.Reason, error) {
		got = rules
		return "precondition/kernel-module: nft_numgen not loaded", nil
	}
	o := &fakeOps{}
	s, _ := runFakeItem(t, o, &Item{Item: baseline.Item{CaseID: "T7"}})
	if len(got) != 1 || !strings.Contains(got[0], " numgen inc mod 2 == 0 ") {
		t.Errorf("checked the modules of %q, want T7's half block", got)
	}
	if !slices.Equal(s.Gates.NotStarted, []string{"precondition/kernel-module: nft_numgen not loaded"}) || slices.Contains(o.steps, "markNeedsRevert") {
		t.Errorf("not started %q, steps %q; want no start", s.Gates.NotStarted, o.steps)
	}
	got = nil
	if runFakeItem(t, &fakeOps{}, &Item{Item: baseline.Item{CaseID: "T6", Variant: "kill"}}); got != nil {
		t.Errorf("checked the modules of %q for an item with no rules", got)
	}
}

// A run with netem needs its modules loaded before it starts.
func TestRunM01NetemModules(t *testing.T) {
	rulesLoaded(t)
	old := checkLoaded
	t.Cleanup(func() { checkLoaded = old })
	var got []string
	checkLoaded = func(need ...string) (runjson.Reason, error) {
		got = need
		return "precondition/kernel-module: sch_netem not loaded", nil
	}
	o := &fakeOps{}
	s, _ := runFakeItem(t, o, &Item{Item: baseline.Item{CaseID: "M20", Variant: "port-block"}, Purpose: "robustness"})
	if !slices.Equal(got, []string{"sch_netem", "sch_htb", "cls_u32"}) {
		t.Errorf("checked modules %q", got)
	}
	if !slices.Equal(s.Gates.NotStarted, []string{"precondition/kernel-module: sch_netem not loaded"}) || slices.Contains(o.steps, "markNeedsRevert") {
		t.Errorf("not started %q, steps %q; want no start", s.Gates.NotStarted, o.steps)
	}
	got = nil
	if runFakeItem(t, &fakeOps{}, &Item{Item: baseline.Item{CaseID: "M20", Variant: "port-block"}, Purpose: "baseline"}); got != nil {
		t.Errorf("checked netem modules %q for a baseline run", got)
	}
}

// The netem gate holds a run back before its captures, and the netem it
// started is stopped either way.
func TestRunM01NetemGate(t *testing.T) {
	why := "precondition/netem: lm-ua-1 holds a htb qdisc of an earlier run"
	o := &fakeOps{why: map[string][]string{"startNetem": {why}}}
	s, g := runFake(t, o)
	i := slices.IndexFunc(g.Gates, func(x lab.GateOutcome) bool { return x.Name == "netem" })
	if i < 0 || !g.Gates[i].Ran || g.Gates[i].OK || !slices.Equal(s.Gates.NotStarted, []string{why}) {
		t.Errorf("gate %+v, not started %q", g.Gates, s.Gates.NotStarted)
	}
	// No Kamailio to check: kamailio -c would fail, and run.json with it.
	if slices.Contains(o.steps, "startCaptures") || !slices.Contains(o.steps, "stopNetem") || s.Verdict.OK || o.workload {
		t.Errorf("steps %q, verdict %v, workload recorded %v", o.steps, s.Verdict.OK, o.workload)
	}
	o = &fakeOps{fail: map[string]error{"startNetem": errors.New("RTNETLINK answers: Invalid argument")}}
	s, g = runFake(t, o)
	if !slices.ContainsFunc(s.Execution, func(e string) bool { return strings.HasPrefix(e, "execution/netem: ") }) ||
		slices.Contains(o.steps, "startCaptures") || !slices.Contains(o.steps, "stopNetem") || s.Verdict.OK || o.workload {
		t.Errorf("execution %q, steps %q, verdict %v, workload recorded %v", s.Execution, o.steps, s.Verdict.OK, o.workload)
	}
	// A netem that could not be put on did not hold either.
	const want = "precondition/netem: RTNETLINK answers: Invalid argument"
	i = slices.IndexFunc(g.Gates, func(x lab.GateOutcome) bool { return x.Name == "netem" })
	if i < 0 || !g.Gates[i].Ran || g.Gates[i].OK || g.Gates[i].Reason != want {
		t.Errorf("netem gate after an error = %+v, want ran, not ok, reason %q", g.Gates, want)
	}
}

// gatedOps is fakeOps on the lab of evidenceRun, whose gates and build
// records it writes as labOps would, and whose run.json is labOps'.
type gatedOps struct {
	*fakeOps
	d     Deps
	gates GateResult
}

// Its monitors keep no record, so run.json names no monitor file.
func (o gatedOps) startMonitors(context.Context, RunContext) (monitorSet, error) {
	return quietMons{fakeMons{o.fakeOps}}, o.step("startMonitors")
}

type quietMons struct{ fakeMons }

func (quietMons) Stop(context.Context) ([]MonitorRecord, error) { return nil, nil }

func (o gatedOps) preRun(ctx context.Context, rc RunContext) (GateResult, error) {
	before := filepath.Join(rc.Dir, "lab", "before")
	writeFile(o.t, filepath.Join(before, "nft-ruleset.txt"), "table bridge dravoip_lab {}\n")
	for name, v := range map[string]any{"host.json": o.gates.Host, "vms.json": o.gates.VMs, "kernel.json": kernelStates(o.gates.Host, o.gates.VMs)} {
		if err := lab.WriteRecord(filepath.Join(before, name), v); err != nil {
			o.t.Fatal(err)
		}
	}
	// The gates PreRun took, as it always names them.
	g, err := o.fakeOps.preRun(ctx, rc)
	g.Host, g.VMs = o.gates.Host, o.gates.VMs
	return g, err
}

func (o gatedOps) recordBuild(_ context.Context, rc RunContext, _ bool) error {
	for _, im := range []string{"pjsua", "rtpengine"} {
		writeFile(o.t, filepath.Join(rc.Dir, "images", im, labelsFile), `{"dra-voip.base":"docker.io/library/debian:trixie-slim@sha256:`+strings.Repeat("8", 64)+
			`","dra-voip.apt-snapshot.debian":"20261130T210532Z","dra-voip.apt-snapshot.debian-security":"20261130T220659Z",`+
			`"dra-voip.upstream.version":"1","dra-voip.upstream.commit":"`+strings.Repeat("e", 40)+`"}`)
		writeFile(o.t, filepath.Join(rc.Dir, "images", im, "sbom.txt"), im+"\n")
	}
	writeFile(o.t, filepath.Join(rc.Dir, "lab", "tcpdump-version.txt"), "tcpdump version 4.99.5\nlibpcap version 1.10.5\n")
	var sums string
	for _, node := range clusterNodes(o.d.Lab) {
		sums += node + " " + strings.Repeat("a", 64) + "  " + kubeConfigs[0] + "\n" + node + " " + strings.Repeat("b", 64) + "  " + kubeConfigs[1] + "\n"
	}
	writeFile(o.t, filepath.Join(rc.Dir, "lab", "kube-configs.sha256"), sums)
	writeFile(o.t, filepath.Join(rc.Dir, systemdCgroupFile), `{"cp": true, "worker-a": true, "worker-b": true}`)
	return o.step("recordBuild")
}

// Its probes answer every 2 ms from 200 ms before a 10 s pre-run window.
func (o gatedOps) startProbes(_ context.Context, rc RunContext) (probeSet, error) {
	for _, vm := range rc.Sets.Clock {
		writeFile(o.t, probeFile(rc, vm), probeLines(9800, 6000, 0, 0)+"final 0 0 vmboot 200 7\n")
	}
	return gatedProbes{fakeProbes{o.fakeOps}}, o.step("startProbes")
}

type gatedProbes struct{ fakeProbes }

func (p gatedProbes) PreRun(ctx context.Context) ([]PreRunResult, error) {
	r, err := p.fakeProbes.PreRun(ctx)
	for i := range r {
		r[i].From, r[i].To = HostNS(10e9), HostNS(20e9)
	}
	return r, err
}

// Its lab after the run is the lab before, read a minute later.
func (o gatedOps) postRun(_ context.Context, rc RunContext, _ GateResult) (After, error) {
	a := After{Host: o.gates.Host, VMs: o.gates.VMs}
	a.Host.BridgeAt = a.Host.BridgeAt.Add(time.Minute)
	if err := os.MkdirAll(filepath.Join(rc.Dir, "lab", "after"), 0o700); err != nil {
		o.t.Fatal(err)
	}
	for name, v := range map[string]any{"host.json": a.Host, "vms.json": a.VMs, "kernel.json": kernelStates(a.Host, a.VMs)} {
		if err := lab.WriteRecord(filepath.Join(rc.Dir, "lab", "after", name), v); err != nil {
			o.t.Fatal(err)
		}
	}
	return a, o.step("postRun")
}

func (o gatedOps) writeRunJSON(rc RunContext, s Session, c g0a.Call) error {
	_ = o.step("writeRunJSON")
	return labOps{o.d}.writeRunJSON(rc, s, c)
}

// TestRunM01KernelModuleRunJSON checks that a run held back for a kernel
// module writes a run.json that says so, as G0a's does.
func TestRunM01KernelModuleRunJSON(t *testing.T) {
	old := checkModules
	t.Cleanup(func() { checkModules = old })
	checkModules = func(...string) (runjson.Reason, error) {
		return "precondition/kernel-module: nft_numgen not loaded", nil
	}
	s, d, rc := evidenceRun(t)
	for i := range d.Build.Images[:2] {
		d.Build.Images[i].Kind = "archive"
	}
	g := s.Gates
	g.Host.Kernel.Release, g.Host.Clocksource = testRelease, "kvm-clock"
	g.Host.Bridge = bridgenf.State{Bridges: map[string]bridgenf.Flags{lab.MediaBridge: {}, lab.MgmtBridge: {}}}
	o := gatedOps{fakeOps: &fakeOps{t: t, t0: s.Start}, d: d, gates: g}
	items := baseline.Items("g0b")
	t7 := items[slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == "T7" })]
	rc.Dir, rc.Item = filepath.Join(t.TempDir(), "run"), &Item{Item: t7, Purpose: "baseline", Oracle: testOracle, OracleSHA256: strings.Repeat("f", 64)}
	got, err := runM01(t.Context(), o, d, rc, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	if ev := got.Verdict.Parts[6]; !ev.OK {
		t.Fatalf("evidence: %q", ev.Reasons)
	}
	b, err := os.ReadFile(filepath.Join(rc.Dir, "run.json"))
	var r runjson.Run
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err != nil || !slices.Equal(r.NotStarted, []runjson.Reason{"precondition/kernel-module: nft_numgen not loaded"}) || r.Outcome == nil ||
		!slices.Equal(r.Outcome.NotCounted, r.NotStarted) {
		t.Errorf("run.json: %v, not started %q, outcome %+v", err, r.NotStarted, r.Outcome)
	}
	// The suite then counts the run toward nothing, as G0a's.
	if res, err := Analyze(rc.Dir, oracle.Params{}); err != nil || !slices.Equal(res.NotCounted, []string{string(r.NotStarted[0])}) {
		t.Errorf("analyzed: %v, not counted %q", err, res.NotCounted)
	}
}

// TestRunM01StopsBeforeCall checks that a robustness run that fails at a
// step before its call writes a run.json that says it did not start, and
// that the suite then counts it toward nothing.
func TestRunM01StopsBeforeCall(t *testing.T) {
	oldRules, oldLoaded := checkModules, checkLoaded
	t.Cleanup(func() { checkModules, checkLoaded = oldRules, oldLoaded })
	loaded := func(...string) (runjson.Reason, error) { return "", nil }
	checkModules, checkLoaded = loaded, loaded
	items := baseline.Items("g0b")
	m20 := items[slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == "M20" && it.Variant == "port-block" })]
	for _, tc := range []struct{ step, why string }{
		{"preRun", "execution/not-started: gates: disk full"}, {"markNeedsRevert", "execution/not-started: needs-revert: disk full"},
		{"bumpRunCount", "execution/not-started: run-count: disk full"}, {"startNetem", "precondition/netem: disk full"},
		{"push", "execution/not-started: push-inputs: disk full"}, {"startCaptures", "execution/not-started: capture: disk full"},
		{"startWorkload", "execution/not-started: workload: disk full"},
	} {
		step := tc.step
		t.Run(step, func(t *testing.T) {
			s, d, rc := evidenceRun(t)
			for i := range d.Build.Images[:2] {
				d.Build.Images[i].Kind = "archive"
			}
			g := s.Gates
			g.Host.Kernel.Release, g.Host.Clocksource = testRelease, "kvm-clock"
			g.Host.Bridge = bridgenf.State{Bridges: map[string]bridgenf.Flags{lab.MediaBridge: {}, lab.MgmtBridge: {}}}
			o := gatedOps{fakeOps: &fakeOps{t: t, t0: s.Start, fail: map[string]error{step: errors.New("disk full")}}, d: d, gates: g}
			rc.Dir = filepath.Join(t.TempDir(), "run")
			rc.Item = &Item{Item: m20, Purpose: "robustness", Oracle: testOracle, OracleSHA256: strings.Repeat("f", 64)}
			if _, err := runM01(t.Context(), o, d, rc, evidenceCall); err != nil {
				t.Fatal(err)
			}
			want := []runjson.Reason{runjson.Reason(tc.why)}
			b, err := os.ReadFile(filepath.Join(rc.Dir, "run.json"))
			var r runjson.Run
			if err == nil {
				err = json.Unmarshal(b, &r)
			}
			if err != nil || !slices.Equal(r.NotStarted, want) || r.Lab == nil {
				t.Fatalf("run.json: %v, not started %q, lab %v; want %q and its lab", err, r.NotStarted, r.Lab != nil, want)
			}
			if res, err := Analyze(rc.Dir, oracle.Params{}); err != nil || !slices.Equal(res.NotCounted, []string{string(want[0])}) {
				t.Errorf("analyzed: %v, not counted %q", err, res.NotCounted)
			}
		})
	}
}

// TestRunM01HeldBeforeLab checks that a run its pre-check or its monitors
// hold back, before it reads the lab, writes a run.json with its reason,
// which the suite counts toward nothing.
func TestRunM01HeldBeforeLab(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    *fakeOps
		why  string
	}{
		{"pre-check", &fakeOps{why: map[string][]string{"preCheck": {"precondition/lab-snapshot-state: half done"}}}, "precondition/lab-snapshot-state: half done"},
		{"monitors", &fakeOps{fail: map[string]error{"startMonitors": errors.New("ssh: timeout")}}, "observation-requirement/monitor-ready: ssh: timeout"},
		{"a monitor", &fakeOps{fail: map[string]error{"startMonitors": errors.New("observation-requirement/monitor-ready: steal-time on ua-1: ssh: timeout")}},
			"observation-requirement/monitor-ready: steal-time on ua-1: ssh: timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, d, rc := evidenceRun(t)
			tc.o.t, tc.o.t0 = t, s.Start
			o := gatedOps{fakeOps: tc.o, d: d, gates: s.Gates}
			rc.Dir = filepath.Join(t.TempDir(), "run")
			rc.Item = &Item{Item: baseline.Items("g0b")[0], Purpose: "baseline", Oracle: testOracle, OracleSHA256: strings.Repeat("f", 64)}
			if _, err := runM01(t.Context(), o, d, rc, evidenceCall); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(rc.Dir, "run.json"))
			var r runjson.Run
			if err == nil {
				err = json.Unmarshal(b, &r)
			}
			if err != nil || !slices.Equal(r.NotStarted, []runjson.Reason{runjson.Reason(tc.why)}) || r.Lab != nil {
				t.Fatalf("run.json: %v, not started %q, lab %v; want %q and no lab", err, r.NotStarted, r.Lab != nil, tc.why)
			}
			if res, err := Analyze(rc.Dir, oracle.Params{}); err != nil || !slices.Equal(res.NotCounted, []string{tc.why}) {
				t.Errorf("analyzed: %v, not counted %q", err, res.NotCounted)
			}
		})
	}
}

// A run whose callee has a schedule fails when the callee's wrapper.log
// does not count from the connect the run gave it.
func TestRunM01CheckConnect(t *testing.T) {
	s, _ := runFakeItem(t, &fakeOps{}, &Item{Item: baseline.Item{CaseID: "T6", Variant: "kill"}})
	if s.Verdict.OK || !slices.ContainsFunc(s.Execution, func(e string) bool { return strings.Contains(e, "does not count from the connect") }) {
		t.Errorf("verdict ok %v, execution %q; want the schedule's connect checked", s.Verdict.OK, s.Execution)
	}
}

// A run that stops relay-1 leaves the lab to revert, even when it held.
func TestRunM01RelayStop(t *testing.T) {
	rulesLoaded(t)
	o := &fakeOps{}
	s, _ := runFakeItem(t, o, &Item{Item: baseline.Item{CaseID: "T4"}})
	if !s.Verdict.OK || slices.Contains(o.steps, "clearNeedsRevert") || o.callLen != 10*time.Second {
		t.Errorf("verdict ok %v, steps %q, call of %v; want the mark kept and T4's 10 s call", s.Verdict.OK, o.steps, o.callLen)
	}
	o = &fakeOps{}
	if runFakeItem(t, o, &Item{Item: baseline.Item{CaseID: "T3", Variant: "no-stop"}}); !slices.Contains(o.steps, "clearNeedsRevert") {
		t.Errorf("T3 no-stop stops nothing, yet kept the mark: %q", o.steps)
	}
}

func TestRunM01SelfTest(t *testing.T) {
	o := &fakeOps{}
	it := &Item{Item: baseline.Item{CaseID: "selftest", Variant: "1"}}
	s, _ := runFakeItem(t, o, it)
	if slices.Contains(o.steps, "analyze") || !s.Verdict.OK || s.Item != it || len(s.Summaries) != 2 {
		t.Errorf("steps %q, verdict %+v, item %v, clock summaries %v", o.steps, s.Verdict, s.Item, s.Summaries)
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, "kamailio", "g0-variant.cfg"))
	if err != nil || !strings.Contains(string(b), "#!define G0_NO_RELAY\n") {
		t.Errorf("g0-variant.cfg: %v\n%s", err, b)
	}
}

func TestRunM01SelfTest4a(t *testing.T) {
	m01, _ := runFake(t, &fakeOps{})
	s, _ := runFakeItem(t, &fakeOps{}, &Item{Item: baseline.Item{CaseID: "selftest", Variant: "4a"}})
	for ua, mixed := range map[string]bool{"ua-a": false, "ua-b": true} {
		want, err := os.ReadFile(filepath.Join(m01.Dir, ua, "in", "tone.wav"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(s.Dir, ua, "in", "tone.wav"))
		if err != nil || bytes.Equal(got, want) != !mixed {
			t.Errorf("%s: play file mixed %v, want %v (%v)", ua, !bytes.Equal(got, want), mixed, err)
		}
	}
}

// TestRunM01PlaysTheSeed checks that each play file, the fork's too, is
// the one the analysis rebuilds from the seed run.json records, 7, whose
// tone phase is not seed 0's, and from the oracle's tone, which is not
// DefaultTone.
func TestRunM01PlaysTheSeed(t *testing.T) {
	o := oracle.Params{Tone: oracle.Tone{Amplitude: 4096, Phases: 16}}
	for _, it := range []*Item{
		{Item: baseline.Item{CaseID: "crosstalk", Variant: "different-relay"}, Seed: 7, Oracle: o},
		{Item: baseline.Item{CaseID: "selftest", Variant: "4a"}, Seed: 7, Oracle: o},
		{Item: baseline.Item{CaseID: "X01", Variant: "second"}, Seed: 7, Oracle: o},
	} {
		calls := it.calls(m01)
		if f := it.fork(); f != nil {
			calls = append(calls, g0a.Call{Caller: m01.Caller, Callee: f.To, Duration: m01.Duration})
		}
		s, _ := runFakeItem(t, &fakeOps{g2: it.fork() != nil}, it)
		tp := topology.G0b()
		for _, c := range calls {
			for _, ua := range []string{c.Caller, c.Callee} {
				spec, err := g0a.PlaySpec(tp, ua, c, it.Seed, g0a.OracleTone(o))
				if it.Variant == "4a" && ua == c.Callee {
					spec, err = g0a.MixedSpec(tp, c, g0a.SelfTest4aMix(tp), it.Seed, g0a.OracleTone(o))
				}
				want := filepath.Join(t.TempDir(), "tone.wav")
				if err == nil {
					err = wav.Write(want, 8000, playfile.Build(spec))
				}
				if err != nil {
					t.Fatal(err)
				}
				w, _ := os.ReadFile(want)
				got, err := os.ReadFile(filepath.Join(s.Dir, ua, "in", "tone.wav"))
				if err != nil || !bytes.Equal(got, w) {
					t.Errorf("%s %s: %s's play file is not the analysis's of seed %d and tone %+v (%v)", it.CaseID, it.Variant, ua, it.Seed, g0a.OracleTone(o), err)
				}
			}
		}
	}
}

func TestRunM01ItemNotRun(t *testing.T) {
	d := testDeps(t, newLabFake(t))
	rc := RunContext{RunID: "20261207T120000Z-a1b2", Dir: filepath.Join(t.TempDir(), "run"),
		Item: &Item{Item: baseline.Item{CaseID: "T2"}}}
	o := &fakeOps{t: t}
	_, err := runM01(context.Background(), o, d, rc, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second})
	if _, serr := os.Stat(rc.Dir); err == nil || len(o.steps) > 0 || serr == nil {
		t.Errorf("error %v, steps %q, run directory made: %v", err, o.steps, serr == nil)
	}
}

func TestRunM01NotStarted(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    *fakeOps
		last string
		part string
	}{
		{"precheck", &fakeOps{why: map[string][]string{"preCheck": {"precondition/lab-snapshot-state: half done"}}}, "preCheck", "precondition"},
		{"monitor", &fakeOps{fail: map[string]error{"startMonitors": errors.New("observation-requirement/monitor-ready: x")}}, "stopMonitors", "precondition"},
		{"gate", &fakeOps{why: map[string][]string{"preRun": {"precondition/lab-table: missing"}}}, "recordBuild", "precondition"},
		{"mark", &fakeOps{fail: map[string]error{"markNeedsRevert": errors.New("disk")}}, "recordBuild", "smoke"},
		{"count", &fakeOps{fail: map[string]error{"bumpRunCount": errors.New("disk")}}, "recordBuild", "smoke"},
		{"push", &fakeOps{fail: map[string]error{"push": errors.New("scp")}}, "analyze", "smoke"},
		{"images", &fakeOps{why: map[string][]string{"checkImages": {"relay-1 runs another image"}}}, "analyze", "precondition"},
		{"epsilon", &fakeOps{why: map[string][]string{"probePreRun": {"declared-limit/epsilon-rel: ua-2: 69600.000 ms before the run, over 20 ms"}}}, "recordBuild", "clock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, g := runFake(t, tc.o)
			if n := len(tc.o.steps); s.Verdict.OK || g.Passed() || tc.o.steps[n-2] != tc.last || tc.o.steps[n-1] != "writeRunJSON" {
				t.Errorf("steps %q", tc.o.steps)
			}
			for _, p := range s.Verdict.Parts {
				if p.Name == tc.part && p.OK {
					t.Errorf("part %s holds: %+v", p.Name, s.Verdict)
				}
			}
			counted := slices.Contains(tc.o.steps, "bumpRunCount")
			if workload := slices.ContainsFunc(tc.o.steps, func(x string) bool { return x == "startWorkload" || x == "call" }); workload && tc.name != "images" {
				t.Errorf("the workload started: %q", tc.o.steps)
			}
			if slices.Contains(tc.o.steps, "call") || tc.name == "epsilon" && slices.Contains(tc.o.steps, "markNeedsRevert") {
				t.Errorf("the run went on past a gate: %q", tc.o.steps)
			}
			if counted != slices.Contains([]string{"count", "push", "images"}, tc.name) || slices.Contains(tc.o.steps, "postRun") != (tc.name == "push" || tc.name == "images") {
				t.Errorf("run counted %v", counted)
			}
			if slices.Contains(tc.o.steps, "clearNeedsRevert") {
				t.Error("cleared needs-revert of a failed run")
			}
		})
	}
}

func TestRunM01TeardownOnCancel(t *testing.T) {
	// The call cancels the run's context, as a signal would.
	o := &fakeOps{fail: map[string]error{"call": context.Canceled, "teardown": errors.New("relay-1 still there")}, ctx: func() {},
		slowStop: 1500 * time.Millisecond}
	s, _ := runFake(t, o)
	if o.teardownErr != nil || o.teardownLeft < teardownTimeout-time.Second {
		t.Errorf("teardown got a context done or short: %v, %v left", o.teardownErr, o.teardownLeft)
	}
	for _, st := range []string{"teardown", "stopMonitors", "stopProbes", "stopCaptures"} {
		if !slices.Contains(o.steps, st) {
			t.Errorf("no %s after a canceled call: %q", st, o.steps)
		}
	}
	if s.Verdict.OK || !strings.Contains(strings.Join(s.Verdict.Parts[5].Reasons, " "), "relay-1 still there") {
		t.Errorf("verdict %+v", s.Verdict)
	}
}

func TestRunM01RunJSONFails(t *testing.T) {
	o := &fakeOps{fail: map[string]error{"writeRunJSON": errors.New("run.json: lab.tcQdisc: is required")}}
	s, _ := runFake(t, o)
	ev := s.Verdict.Parts[6]
	if s.Verdict.OK || ev.Name != "evidence" || ev.OK || !strings.Contains(strings.Join(ev.Reasons, " "), "lab.tcQdisc: is required") ||
		slices.Contains(o.steps, "clearNeedsRevert") {
		t.Errorf("verdict %+v, steps %q", s.Verdict, o.steps)
	}
}

func TestRunM01ClearsNeedsRevertOnlyWhenValid(t *testing.T) {
	o := &fakeOps{fail: map[string]error{"smoke": errors.New("no CONFIRMED")}}
	if s, _ := runFake(t, o); s.Verdict.OK || slices.Contains(o.steps, "clearNeedsRevert") {
		t.Errorf("a failed smoke check: %q", o.steps)
	}
	o = &fakeOps{why: map[string][]string{"postRun": {"precondition/lab-table: gone"}}}
	if s, _ := runFake(t, o); s.Verdict.OK || slices.Contains(o.steps, "clearNeedsRevert") {
		t.Errorf("drift after the run: %q", o.steps)
	}
}

func TestRunM01KamailioLogIsEvidence(t *testing.T) {
	o := &fakeOps{fail: map[string]error{"kamailio-log": errors.New(`pods "kamailio-cp" not found`)}}
	s, _ := runFake(t, o)
	if p := s.Verdict.Parts; !p[5].OK || p[6].OK || !strings.Contains(strings.Join(p[6].Reasons, " "), "kamailio-cp") {
		t.Errorf("verdict %+v", s.Verdict)
	}
}

func TestRunM01AbortStopsTeardown(t *testing.T) {
	// A second signal during the teardown: its context ends.
	o := &fakeOps{abort: make(chan struct{})}
	close(o.abort)
	runFake(t, o)
	if !errors.Is(o.teardownErr, context.Canceled) {
		t.Errorf("teardown context: %v", o.teardownErr)
	}
}

// An item's run is judged on the relay Kamailio chose, and fails when the
// run cannot say which; the smoke run's analysis finds it itself.
func TestRunM01ItemChoosesRelay(t *testing.T) {
	it := &Item{Item: baseline.Item{CaseID: "selftest", Variant: "1"}}
	o := &fakeOps{}
	if s, _ := runFakeItem(t, o, it); !slices.Contains(o.steps, "chooseRelay") || !s.Verdict.OK {
		t.Errorf("steps %q, verdict %+v; want chooseRelay and a passing run", o.steps, s.Verdict)
	}
	o = &fakeOps{fail: map[string]error{"chooseRelay": errors.New("no offer")}}
	if s, _ := runFakeItem(t, o, it); s.Verdict.OK {
		t.Errorf("no relay chosen: verdict %+v, want it to fail", s.Verdict)
	}
}

// stopOps is fakeOps with real probes on each VM the run probes and a
// relay stop that pidwatch timed on worker-b.
type stopOps struct {
	*fakeOps
	d  Deps
	rc RunContext // as writeRunJSON got it
}

func (o *stopOps) startProbes(ctx context.Context, rc RunContext) (probeSet, error) {
	p, err := StartProbes(ctx, o.d, rc)
	if err != nil {
		return nil, err
	}
	for _, vm := range rc.Sets.Probe {
		writeFile(o.t, probeFile(rc, vm), probeLines(9800, 300, 0, 0)+"final 0 0 vmboot 200 7\n")
	}
	return realStop{fakeProbes{o.fakeOps}, p}, o.step("startProbes")
}

func (o *stopOps) call(ctx context.Context, rc RunContext, c g0a.Call, ended <-chan struct{}, redo again) (time.Time, error) {
	at := time.Unix(0, 10050*int64(time.Millisecond))
	b, err := json.Marshal([]runjson.Injection{{Kind: "stop-relay", Observer: "pidwatch", Host: "worker-b", EMin: &at, EMax: &at}})
	if err != nil {
		o.t.Fatal(err)
	}
	writeFile(o.t, filepath.Join(rc.Dir, injectionsFile), string(b))
	return o.fakeOps.call(ctx, rc, c, ended, redo)
}

func (o *stopOps) writeRunJSON(rc RunContext, s Session, c g0a.Call) error {
	o.rc = rc
	return o.fakeOps.writeRunJSON(rc, s, c)
}

// realStop is fakeProbes with the probes' own Stop.
type realStop struct {
	fakeProbes
	p *Probes
}

func (r realStop) Stop(ctx context.Context, rs []Reading) (map[string]TailCoverage, error) {
	return r.p.Stop(ctx, rs)
}

// On the G2 path Kamailio may pick the relay on worker-b: the stop's
// reading puts worker-b in the clock set, and worker-a has none.
func TestRunM01G2StopOnWorkerB(t *testing.T) {
	rulesLoaded(t)
	useProbe(t)
	o := &stopOps{fakeOps: &fakeOps{t: t, t0: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}, d: testDeps(t, newLabFake(t))}
	o.d.G2, o.d.Topology.G2 = true, true
	o.d.Start = (&fakeStarter{}).start
	it := &Item{Item: baseline.Item{CaseID: "T4"}, Oracle: testOracle}
	sets, err := MachineSets(o.d.Lab, o.d.Topology, m01, it)
	if err != nil {
		t.Fatal(err)
	}
	rc := RunContext{RunID: "20261207T120000Z-a1b2", Dir: filepath.Join(t.TempDir(), "run"), Sets: sets, Item: it}
	s, err := runM01(t.Context(), o, o.d, rc, m01)
	if err != nil {
		t.Fatal(err)
	}
	var set []string
	for _, vm := range clocks(s, o.rc, func(string) runjson.ID { return "" }).Set {
		set = append(set, string(vm))
	}
	want := []string{"ua-1", "ua-2", "worker-b"}
	if len(s.Execution) > 0 || !slices.Equal(set, want) || !s.Tail["worker-b"].Covered {
		t.Errorf("execution %q, clock set %q, tail %+v; want no failure, %q and worker-b covered", s.Execution, set, s.Tail, want)
	}
}
