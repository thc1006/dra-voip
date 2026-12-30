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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// analysisInput is AnalysisInput, which must not fail.
func analysisInput(t *testing.T, dir string, it baseline.Item) offline.Input {
	t.Helper()
	in, err := AnalysisInput(dir, it, oracle.Params{})
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestAnalysisInput(t *testing.T) {
	in := analysisInput(t, "run", baseline.Item{CaseID: "selftest", Variant: "1"})
	var points []string
	for _, p := range in.Points {
		points = append(points, p.ID+" "+p.Path)
	}
	want := []string{"tap-lm-cp capture/tap-lm-cp.pcap", "tap-lm-worker-a capture/tap-lm-worker-a.pcap",
		"tap-lm-worker-b capture/tap-lm-worker-b.pcap", "tap-lm-ua-1 capture/tap-lm-ua-1.pcap", "tap-lm-ua-2 capture/tap-lm-ua-2.pcap"}
	if !slices.Equal(points, want) {
		t.Errorf("points %q, want %q", points, want)
	}
	hosts := map[string]string{"ua-a": "tap-lm-ua-1", "ua-b": "tap-lm-ua-2", "ua-c": "tap-lm-ua-1", "ua-d": "tap-lm-ua-2",
		"relay-1": "tap-lm-worker-a", "relay-2": "tap-lm-worker-b"}
	if !maps.Equal(in.HostPoints, hosts) {
		t.Errorf("host points %v, want %v", in.HostPoints, hosts)
	}
	if in.NoHost != nil {
		t.Errorf("points without a host %q, want none", in.NoHost)
	}
	if in.Dir != "run" || in.Item.CaseID != "selftest" || in.Keys != nil {
		t.Errorf("dir %q, item %+v, SRTP %t", in.Dir, in.Item, in.Keys != nil)
	}
	if in = analysisInput(t, "run", baseline.Item{CaseID: "F05", Variant: g0a.ReplayID}); in.Keys == nil {
		t.Error("F05: the captures would not be decrypted")
	}
}

// A run with worker-c's tap has worker-c in worker-a's place.
func TestAnalysisInputWorkerC(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "capture", "tap-lm-worker-c.pcap"), "")
	in := analysisInput(t, dir, baseline.Item{CaseID: "selftest", Variant: "1"})
	var points []string
	for _, p := range in.Points {
		points = append(points, p.ID)
	}
	if want := []string{"tap-lm-cp", "tap-lm-worker-c", "tap-lm-worker-b", "tap-lm-ua-1", "tap-lm-ua-2"}; !slices.Equal(points, want) {
		t.Errorf("points %q, want %q", points, want)
	}
	if got := in.HostPoints["relay-1"]; got != "tap-lm-worker-c" {
		t.Errorf("relay-1 at %q, want tap-lm-worker-c", got)
	}
}

// TestAnalysisInputFork names the UA that only rang in X01, by the run's
// call, and none in other items.
func TestAnalysisInputFork(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, g0a.CallFile), `{"caller": "ua-a", "callee": "ua-b", "duration": "20s"}`)
	for _, tc := range []struct{ caseID, variant, want string }{
		{"X01", "first", "ua-d"},
		{"X01", "second", "ua-b"},
		{"M01", "", ""},
	} {
		if in := analysisInput(t, dir, baseline.Item{CaseID: tc.caseID, Variant: tc.variant}); in.Fork != tc.want {
			t.Errorf("%s %s: fork %q, want %q", tc.caseID, tc.variant, in.Fork, tc.want)
		}
	}
}

// TestAnalysisInputWrongIP judges the items whose relay-1 advertises a
// wrong address against that address, and other items against relay-1's
// own.
func TestAnalysisInputWrongIP(t *testing.T) {
	for _, tc := range []struct {
		caseID, variant string
		want            netip.Addr
	}{
		{"M20", "wrong-advertised-ip", g0a.WrongAdvertisedIP},
		{"T6", "wrong-ip-no-auto-rec", g0a.WrongAdvertisedIP},
		{"M20", "port-block", netip.MustParseAddr("10.77.0.11")},
	} {
		in := analysisInput(t, "run", baseline.Item{CaseID: tc.caseID, Variant: tc.variant})
		if r, err := in.Topology.Relay(1); err != nil || r.IP != tc.want {
			t.Errorf("%s %s: relay-1 %+v, %v; want %v", tc.caseID, tc.variant, r, err, tc.want)
		}
	}
}

func TestAnalyzeOutcome(t *testing.T) {
	failed := []judge.Judgment{{Kind: judge.SDP, Result: judge.Fail}}
	held := []judge.Judgment{{Kind: judge.SDP, Result: judge.Holds}}
	clockPart := lab.FinalVerdict{Parts: []lab.VerdictPart{{Name: "clock", Reasons: []string{"ua-1: no probe"}}}}
	steal := lab.FinalVerdict{Parts: []lab.VerdictPart{{Name: "post-run", Reasons: []string{"maintenance/steal-time: over 0.10"}}}}
	premise := runjson.Reason("execution/premise: clock part of the lab's verdict: ua-1: no probe")
	for _, tc := range []struct {
		name       string
		r          runjson.Run
		js         []judge.Judgment
		v          lab.FinalVerdict
		holds      bool
		reasons    []runjson.Reason
		notCounted []runjson.Reason
	}{
		{"holds", runjson.Run{}, failed, lab.FinalVerdict{}, true, nil, nil},
		{"failed part, a failure stands", runjson.Run{}, failed, clockPart, true, []runjson.Reason{premise}, nil},
		{"failed part", runjson.Run{}, held, clockPart, false, []runjson.Reason{premise}, []runjson.Reason{premise}},
		{"maintenance", runjson.Run{}, held, steal, false, []runjson.Reason{"maintenance/steal-time: over 0.10"},
			[]runjson.Reason{"maintenance/steal-time: over 0.10"}},
		{"bridge netfilter changed", runjson.Run{Lab: &runjson.Lab{BridgeNetfilter: runjson.BridgeNetfilterState{Changed: true}}}, failed,
			lab.FinalVerdict{}, false, []runjson.Reason{"execution/bridge-netfilter-change: the lab host's bridge netfilter changed during the run"},
			[]runjson.Reason{"execution/bridge-netfilter-change: the lab host's bridge netfilter changed during the run"}},
		{"check", runjson.Run{Purpose: "check"}, failed, lab.FinalVerdict{}, true, []runjson.Reason{checkRun}, nil},
	} {
		res := offline.Result{Seen: baseline.Seen{Judgments: tc.js}, Outcome: runjson.Outcome{Declared: "fail", Holds: true}}
		o := outcome(tc.r, res, tc.v, nil)
		if o.Holds != tc.holds || !slices.Equal(o.Reasons, tc.reasons) || !slices.Equal(o.NotCounted, tc.notCounted) {
			t.Errorf("%s: %+v, want holds %v, reasons %q, notCounted %q", tc.name, o, tc.holds, tc.reasons, tc.notCounted)
		}
	}
}

func TestRobustnessOutcome(t *testing.T) {
	void := judge.Judgment{Kind: judge.NegativeAudio, Result: judge.Void, Reasons: []string{"sample-tolerance/anchor-gap: 400 ms"}}
	invalid := judge.Judgment{Kind: judge.NegativeArrival, Result: judge.InjectionInvalid, Reasons: []string{"observation-requirement/negative-window-cells: 3 of 5"}}
	fail := judge.Judgment{Kind: judge.NegativeAudio, Result: judge.Fail, Reasons: []string{"acceptance-limit/q-percent: 40%"}}
	held := runjson.Outcome{Declared: "negative", Holds: true}
	notHeld := runjson.Outcome{Declared: "negative", Reasons: []runjson.Reason{"derivation/declared-result: no negative"}}
	notCounted := runjson.Outcome{Declared: "negative", NotCounted: []runjson.Reason{"execution/netem: the calibration did not hold"}}
	for _, tc := range []struct {
		name string
		o    runjson.Outcome
		js   []judge.Judgment
		want runjson.Outcome
	}{
		{"negative", held, []judge.Judgment{void}, held},
		{"void", notHeld, []judge.Judgment{void, void}, runjson.Outcome{Declared: "void", Reasons: notHeld.Reasons,
			DeclaredReasons: []runjson.Reason{"sample-tolerance/anchor-gap: 400 ms"}, Holds: true}},
		{"injection-invalid first", notHeld, []judge.Judgment{void, invalid}, runjson.Outcome{Declared: "injection-invalid", Reasons: notHeld.Reasons,
			DeclaredReasons: []runjson.Reason{"observation-requirement/negative-window-cells: 3 of 5"}, Holds: true}},
		{"fail", notHeld, []judge.Judgment{void, fail}, notHeld},
		{"not counted", notCounted, []judge.Judgment{void}, notCounted},
		{"neither", notHeld, nil, notHeld},
	} {
		if got := robustnessOutcome(tc.o, tc.js); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// TestAnalyzePauseMissed runs T8 400ms again when its pause missed the
// span the anchors check, as G0a does.
func TestAnalyzePauseMissed(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Open("../runjson/testdata/g0b-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	r.CaseID, r.Variant, r.Injections, r.Judgments, r.Events.FaultInjections = "T8", "400ms", nil, nil, 0
	// T8 stops no relay: worker-a's clock is not read.
	c := r.Clocks
	c.Set = []runjson.Name{"ua-1", "ua-2"}
	c.Clocksource = slices.DeleteFunc(c.Clocksource, func(x runjson.Clocksource) bool { return x.Host == "worker-a" })
	c.Probes = slices.DeleteFunc(c.Probes, func(x runjson.Probes) bool { return x.VM == "worker-a" })
	c.Chronyd = slices.DeleteFunc(c.Chronyd, func(x runjson.Chronyd) bool { return x.Host == "worker-a" })
	c.Convergence.VMs = slices.DeleteFunc(c.Convergence.VMs, func(x runjson.VMConvergence) bool { return x.VM == "worker-a" })
	declared := []runjson.Reason{"sample-tolerance/anchor-gap: declared"}
	r.Outcome = &runjson.Outcome{Declared: "void", DeclaredReasons: declared, Reasons: []runjson.Reason{"execution/not-judged: g0run does not judge runs"}}
	if err := g0a.WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Mkdir(filepath.Join(dir, "lab"), 0o700), lab.WriteRecord(filepath.Join(dir, "lab", "verdict.json"), lab.FinalVerdict{})); err != nil {
		t.Fatal(err)
	}
	missed := runjson.Reason("execution/premise: pause-in-check not reached")
	old := analyzeRun
	t.Cleanup(func() { analyzeRun = old })
	analyzeRun = func(in offline.Input) (offline.Result, error) {
		s := baseline.Seen{Premises: []baseline.Premise{baseline.PremiseCapture, baseline.PremiseStopAndCont}}
		o := runjson.Outcome{Declared: "void", DeclaredReasons: declared, Reasons: []runjson.Reason{missed}, NotCounted: []runjson.Reason{missed}}
		return offline.Result{Seen: s, Outcome: o}, analysis.Write(in.Dir, analysis.Analysis{RunID: string(r.RunID)})
	}
	res, err := Analyze(dir, oracle.Params{})
	if err != nil || !res.PauseMissed {
		t.Errorf("Analyze: %+v, %v; want the pause missed", res, err)
	}
}

// A run counts only when its files are as run.json lists them and its call
// was not cut short.
func TestAnalyzeFiles(t *testing.T) {
	b, err := os.ReadFile("../runjson/testdata/g0b-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "run.json"), string(b))
	writeFile(t, filepath.Join(dir, "lab", "verdict.json"), "{}")
	writeFile(t, filepath.Join(dir, "call.json"), `{"caller":"ua-a","callee":"ua-b","duration":"20s"}`)
	old := analyzeRun
	t.Cleanup(func() { analyzeRun = old })
	analyzeRun = func(in offline.Input) (offline.Result, error) {
		return offline.Result{Outcome: runjson.Outcome{Declared: "negative", Holds: true}}, analysis.Write(in.Dir, analysis.Analysis{RunID: "r"})
	}
	for _, tc := range []struct {
		length    time.Duration
		rec, want string
	}{
		{20 * time.Second, "the run's", ""},
		{20 * time.Second, "another run's", "observation-requirement/file-sha256: ua-a/out/rec.wav has SHA-256 "},
		{6 * time.Second, "the run's", "execution/call-length: the call from ua-a to ua-b lasted 6s of 20s"},
	} {
		rec := filepath.Join(dir, "ua-a", "out", "rec.wav")
		writeFile(t, rec, "the run's")
		callTap(t, dir, tc.length, 20*time.Second)
		writeFile(t, rec, tc.rec)
		if _, err := Analyze(dir, oracle.Params{}); err != nil {
			t.Fatal(err)
		}
		if o := readRun(t, dir).Outcome; o.Holds != (tc.want == "") || len(o.NotCounted) > 0 == o.Holds || !strings.Contains(fmt.Sprint(o.NotCounted), tc.want) {
			t.Errorf("a call of %v with %s rec.wav: outcome %+v, want one not counted for %q", tc.length, tc.rec, *o, tc.want)
		}
	}
}

// A run whose tap at Kamailio is empty is run again once: the length of
// its call is not known, which is no reason of its own.
func TestAnalyzeEmptyKamailioTap(t *testing.T) {
	b, err := os.ReadFile("../runjson/testdata/g0b-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "run.json"), string(b))
	writeFile(t, filepath.Join(dir, "lab", "verdict.json"), "{}")
	writeCall(t, dir)
	writeFile(t, filepath.Join(dir, "capture", "tap-lm-cp.pcap"), "")
	r := readRun(t, dir)
	for _, id := range []runjson.ID{"tap-lm-cp", "tap-lm-ua-2", "tap-lm-worker-a", "tap-lm-worker-b"} {
		c, h := r.Captures[0], r.CaptureHealth[0]
		c.ID, h.Capture = id, id
		r.Captures, r.CaptureHealth = append(r.Captures, c), append(r.CaptureHealth, h)
	}
	writeRun(t, dir, r)
	relist(t, dir)
	o, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Analyze(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	if a := baseline.Next(baseline.Item{CaseID: "M20", Declared: "negative"}, res, nil); a.Decision != baseline.Rerun || a.Category != "environment" {
		t.Errorf("not counted for %q, then %+v; want an environment rerun", res.NotCounted, a)
	}
}

// A run that held does not in run.json once a later judgment ends in an
// error, and does again after one that ends well.
func TestAnalyzeAgain(t *testing.T) {
	for _, name := range []string{"g0b-baseline.json", "g0b-t3-no-stop.json"} {
		dir := t.TempDir()
		b, err := os.ReadFile(filepath.Join("../runjson/testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "run.json"), string(b))
		first := readRun(t, dir)
		errRead := errors.New("no capture")
		if _, err := offline.JudgeRun(dir, func(baseline.Item) (offline.Result, error) { return offline.Result{}, errRead }, nil); !errors.Is(err, errRead) {
			t.Errorf("%s: JudgeRun() = %v, want %v", name, err, errRead)
		}
		if o := readRun(t, dir).Outcome; o.Holds || len(o.NotCounted) == 0 {
			t.Errorf("%s: outcome %+v in run.json, want one that does not hold or count", name, o)
		}
		res := offline.Result{Outcome: *first.Outcome}
		for _, j := range first.Judgments {
			k := judge.Judgment{ID: string(j.ID), Kind: judge.Kind(j.Kind), Result: judge.Result(j.Result)}
			for _, why := range j.Reasons {
				k.Reasons = append(k.Reasons, string(why))
			}
			res.Seen.Judgments = append(res.Seen.Judgments, k)
		}
		if _, err := offline.JudgeRun(dir, func(baseline.Item) (offline.Result, error) {
			return res, analysis.Write(dir, analysis.Analysis{RunID: string(first.RunID)})
		}, nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if o := readRun(t, dir).Outcome; !reflect.DeepEqual(o, first.Outcome) {
			t.Errorf("%s: outcome %+v after the last judgment, want %+v", name, o, first.Outcome)
		}
	}
}

// TestAnalyzeStealWindow judges a run with a window of the lab host's
// steal: the judgment whose evidence spans it names it, a failure in it
// that maintenance could cause keeps the run from counting, another does
// not, and run.json is written.
func TestAnalyzeStealWindow(t *testing.T) {
	f, err := os.Open("../runjson/testdata/g0b-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	at := func(s int) time.Time { return r.Start.Add(time.Duration(s) * time.Second) }
	r.Judgments = nil
	r.Lab.Maintenance = []runjson.Maintenance{{ID: "steal-1", From: at(30), To: at(31), Source: "steal-time", Record: "steal-lab-host",
		Detail: "steal over 0.10 of the lab host's CPU time between samples about 1 s apart"}}
	steal := lab.FinalVerdict{Parts: []lab.VerdictPart{{Name: "post-run", Reasons: []string{"maintenance/steal-time: over 0.10"}}}}
	failed := judge.Judgment{ID: "j1", Kind: "pass", Result: judge.Fail, Reasons: []string{"acceptance-limit/q-percent: 40%"}, EvidenceFrom: at(5), EvidenceTo: at(70)}
	old := analyzeRun
	t.Cleanup(func() { analyzeRun = old })
	sdp := failed
	sdp.Kind, sdp.Reasons = judge.SDP, []string{"content/sdp-direction: sendonly"}
	held := judge.Judgment{ID: "j1", Kind: judge.SDP, Result: judge.Holds, EvidenceFrom: at(5), EvidenceTo: at(70)}
	// j2 lies in no window.
	held2 := judge.Judgment{ID: "j2", Kind: judge.SDP, Result: judge.Holds, EvidenceFrom: at(40), EvidenceTo: at(70)}
	failed2, sdp2 := failed, sdp
	failed2.ID, failed2.EvidenceFrom, sdp2.ID, sdp2.EvidenceFrom = "j2", at(40), "j2", at(40)
	// A second failure needs its own reason: Validate refuses a repeated one.
	failed3 := failed2
	failed3.Reasons = []string{"acceptance-limit/q-percent: 41%"}
	sdpIn := sdp
	sdpIn.ID = "j2"
	for name, tc := range map[string]struct {
		j1, j2    judge.Judgment
		notCounts bool // maintenance/steal-time
	}{
		"holds":                                         {held, held2, true},
		"failed in the window":                          {failed, held2, true},
		"SDP failed in the window":                      {sdp, held2, false},
		"failed outside every window":                   {held, failed2, false},
		"failed in the window, SDP failed too":          {failed, sdp2, false},
		"failed in the window and outside every window": {failed, failed3, false},
		"failed in the window, SDP failed in it too":    {failed, sdpIn, false},
	} {
		dir := t.TempDir()
		if err := g0a.WriteRunJSON(dir, r); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(os.Mkdir(filepath.Join(dir, "lab"), 0o700), lab.WriteRecord(filepath.Join(dir, "lab", "verdict.json"), steal)); err != nil {
			t.Fatal(err)
		}
		analyzeRun = func(in offline.Input) (offline.Result, error) {
			js := []judge.Judgment{tc.j1, tc.j2}
			o := *r.Outcome
			for _, n := range slices.Concat(tc.j1.Reasons, tc.j2.Reasons) {
				o.Reasons = append(o.Reasons, runjson.Reason(n))
			}
			return offline.Result{Seen: baseline.Seen{Judgments: js}, Outcome: o}, analysis.Write(in.Dir, analysis.Analysis{RunID: string(r.RunID)})
		}
		if _, err := Analyze(dir, oracle.Params{}); err != nil {
			t.Fatalf("%s: Analyze: %v", name, err)
		}
		f, err := os.Open(filepath.Join(dir, "run.json"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := runjson.Decode(f)
		if err = errors.Join(err, f.Close()); err != nil {
			t.Fatal(err)
		}
		want := [][]runjson.ID{{"steal-1"}, nil}
		if !tc.j2.EvidenceFrom.After(at(31)) {
			want[1] = []runjson.ID{"steal-1"}
		}
		if w := [][]runjson.ID{got.Judgments[0].MaintenanceWindows, got.Judgments[1].MaintenanceWindows}; !reflect.DeepEqual(w, want) {
			t.Errorf("%s: maintenance windows %v, want %v", name, w, want)
		}
		o := got.Outcome
		if slices.ContainsFunc(o.NotCounted, func(n runjson.Reason) bool { return strings.HasPrefix(string(n), "maintenance/steal-time:") }) != tc.notCounts ||
			tc.notCounts && o.Holds {
			t.Errorf("%s: outcome %+v, want maintenance/steal-time not counted %v", name, o, tc.notCounts)
		}
	}
}

func TestRunTopology(t *testing.T) {
	dir := t.TempDir()
	if _, ok, err := runTopology(dir); ok || err != nil {
		t.Errorf("runTopology() of a G0b run = %v, %v; want none", ok, err)
	}
	g2 := topology.G0b()
	g2.Relays = []topology.Relay{{Host: topology.Host{Name: "relay-2", IP: netip.MustParseAddr("10.77.0.12")}, SetID: 1101, NGPort: 16401, MediaMin: 1088, MediaMax: 1151}}
	g2.Sets = map[string]int{"ua-a": 1101}
	b, err := json.Marshal(g2)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, topologyFile), string(b))
	got, ok, err := runTopology(dir)
	if !ok || err != nil || !slices.Equal(got.Relays, g2.Relays) || got.Sets["ua-a"] != 1101 {
		t.Errorf("runTopology() = %+v, %v, %v; want %+v", got, ok, err, g2)
	}
	if _, err := AnalysisInput(dir, baseline.Item{CaseID: "M01"}, oracle.Params{}); err == nil {
		t.Error("AnalysisInput() of a G2 run without call.json: no error")
	}
	writeCall(t, dir)
	if in := analysisInput(t, dir, baseline.Item{CaseID: "M01"}); in.NoPick != nil || !slices.Equal(in.Topology.Relays, g2.Relays) ||
		!slices.Equal(in.NoHost, []string{"tap-lm-worker-a"}) {
		t.Errorf("AnalysisInput() relays %+v, points without a host %q; want the run's %+v, and worker-a's", in.Topology.Relays, in.NoHost, g2.Relays)
	}
	writeFile(t, filepath.Join(dir, topologyFile), "{")
	if _, ok, err := runTopology(dir); !ok || err == nil {
		t.Errorf("runTopology() of a cut file = %v, %v; want an error", ok, err)
	}
}

func writeCall(t *testing.T, dir string) {
	t.Helper()
	writeFile(t, filepath.Join(dir, g0a.CallFile), `{"caller":"ua-a","callee":"ua-b","duration":"20s"}`)
}

// A G2 run whose topology is missing or empty is not judged on G0b's.
func TestAnalyzeG2NoTopology(t *testing.T) {
	old := analyzeRun
	t.Cleanup(func() { analyzeRun = old })
	analyzeRun = func(in offline.Input) (offline.Result, error) {
		t.Errorf("analyzed on relays %+v", in.Topology.Relays)
		return offline.Result{}, nil
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, g0a.G2Cfg), "")
	if _, err := analyzeItem(dir, baseline.Item{CaseID: "M01"}, oracle.Params{}); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "topology.json") {
		t.Errorf("analyzeItem() without topology.json = %v, want that it does not exist", err)
	}
	writeFile(t, filepath.Join(dir, topologyFile), "")
	if _, err := analyzeItem(dir, baseline.Item{CaseID: "M01"}, oracle.Params{}); err == nil {
		t.Error("analyzeItem() of an empty topology.json: no error")
	}
	// Whether this run is of g2.cfg cannot be read.
	dir = t.TempDir()
	writeFile(t, filepath.Join(dir, filepath.Dir(g0a.G2Cfg)), "")
	if _, err := analyzeItem(dir, baseline.Item{CaseID: "M01"}, oracle.Params{}); !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("analyzeItem() of a run without its kamailio directory = %v, want %v", err, syscall.ENOTDIR)
	}
}

// A G2 run without Kamailio's pick is judged on its own relays.
func TestAnalyzeG2NoPick(t *testing.T) {
	old := analyzeRun
	t.Cleanup(func() { analyzeRun = old })
	var got offline.Input
	analyzeRun = func(in offline.Input) (offline.Result, error) {
		got = in
		return offline.Result{}, nil
	}
	d := Deps{Topology: topology.G0b(), G2: true}
	d.Topology.Relays = slices.Clone(d.Topology.Relays)
	d.Topology.Relays[0].NGPort = 16401
	it := baseline.Item{CaseID: "M20", Variant: "stop-relay"}
	rc := RunContext{Dir: t.TempDir(), Item: &Item{Item: it}}
	writeCall(t, rc.Dir)
	writeFile(t, filepath.Join(rc.Dir, g0a.G2Cfg), "")
	if err := lab.WriteRecord(filepath.Join(rc.Dir, ownTopologyFile), d.Topology); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(rc.Dir, "capture/bridge.pcap"), string(emptyPCAP))
	if err := (labOps{d}).chooseRelay(rc, m01); err == nil {
		t.Error("chooseRelay() of a capture without the call: no error")
	}
	if _, err := analyzeItem(rc.Dir, it, oracle.Params{}); err != nil || !slices.Equal(got.NoPick, []string{"ua-a", "ua-c"}) || !slices.Equal(got.Topology.Relays, d.Topology.Relays) {
		t.Errorf("analyzeItem() = %v on relays %+v, no pick %v; want the run's without a pick", err, got.Topology.Relays, got.NoPick)
	}
}

func TestLabOpsG2AnalyzeNoOffer(t *testing.T) {
	d := testDeps(t, newLabFake(t))
	d.G2 = true
	rc := RunContext{RunID: testRunID, Dir: t.TempDir()}
	writeFile(t, filepath.Join(rc.Dir, "capture/bridge.pcap"), string(emptyPCAP))
	checks := labOps{d}.analyze(rc, m01)
	if len(checks) != 1 || checks[0].Name != "chosen relay" || checks[0].Err == nil {
		t.Errorf("analyze() of a capture without the call = %+v, want one failed chosen relay check", checks)
	}
	if _, err := os.Stat(filepath.Join(rc.Dir, topologyFile)); err == nil {
		t.Error("analyze() kept a topology without a chosen relay")
	}
}
