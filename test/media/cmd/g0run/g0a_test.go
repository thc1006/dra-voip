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

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/suite"
)

// analyzer is the commit that analyzes the runs of these tests.
const analyzer = "6f7554a1cb68d729bda8dd68aa29572c408807020f6e277991a22720a4ad0545"

// g0aRunDir returns a run directory holding the G0a baseline fixture,
// an M20 port-block run, as its run.json, and analyzes as analyzer.
func g0aRunDir(t *testing.T) string {
	t.Helper()
	old := analyzerCommits
	t.Cleanup(func() { analyzerCommits = old })
	analyzerCommits = func() (runjson.Commits, error) { return runjson.Commits{Test: analyzer, Analyzer: analyzer}, nil }
	b, err := os.ReadFile("../../runjson/testdata/g0a-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "run.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func readRun(t *testing.T, dir string) runjson.Run {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	r, err := runjson.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestAnalyzeG0a judges a run at the bridge on its item's topology and
// writes the analyzer's judgments, the analysis file and the outcome to
// run.json.
func TestAnalyzeG0a(t *testing.T) {
	dir := g0aRunDir(t)
	at := time.Date(2026, 12, 4, 15, 0, 5, 0, time.UTC)
	held := judge.Judgment{ID: "sdp-ua-a", Kind: judge.SDP, Result: judge.Holds, Evidence: []string{"bridge"}, EvidenceFrom: at, EvidenceTo: at.Add(time.Minute)}
	void := runjson.Reason("execution/premise: capture-complete not reached")
	var got offline.Input
	old := analyzeOffline
	t.Cleanup(func() { analyzeOffline = old })
	analyzeOffline = func(in offline.Input) (offline.Result, error) {
		got = in
		js := []judge.Judgment{held}
		o := runjson.Outcome{Declared: "negative", Reasons: []runjson.Reason{void}, NotCounted: []runjson.Reason{void}}
		return offline.Result{Seen: baseline.Seen{Judgments: js}, Outcome: o}, analysis.Write(in.Dir, analysis.Analysis{RunID: "20261204T150000Z-0c3d", Judgments: js})
	}
	res, err := analyzeG0a(dir, oracle.Params{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Dir != dir || got.Item.CaseID != "M20" || got.Item.Variant != "port-block" || !slices.Equal(got.Points, offline.G0aPoints) ||
		len(got.Topology.Relays) != 2 {
		t.Errorf("analyzed %+v, want the run's M20 port-block item at the bridge on the G0a topology", got)
	}
	if !slices.Equal(res.NotCounted, []string{string(void)}) || len(res.Judgments) != 1 {
		t.Errorf("result %+v, want the judgment and not counted for %q", res, void)
	}
	r := readRun(t, dir)
	if r.Outcome == nil || r.Outcome.Holds || !slices.Equal(r.Outcome.NotCounted, []runjson.Reason{void}) {
		t.Errorf("run.json outcome %+v, want not counted for %q", r.Outcome, void)
	}
	if len(r.Judgments) != 1 || r.Judgments[0].ID != "sdp-ua-a" {
		t.Errorf("run.json judgments %+v, want the analyzer's only", r.Judgments)
	}
	if r.Commits.Analyzer != analyzer || r.Commits.Test == analyzer {
		t.Errorf("run.json commits %+v, want the run's test commit and analyzer %s", r.Commits, analyzer)
	}
	sum, _, err := g0a.HashFile(filepath.Join(dir, analysis.File))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(r.Files, func(f runjson.File) bool { return f.ID == "analysis" })
	if i < 0 || string(r.Files[i].SHA256) != sum || slices.ContainsFunc(r.Files[i+1:], func(f runjson.File) bool { return f.ID == "analysis" }) {
		t.Errorf("run.json files %+v, want one analysis entry with sha256 %s", r.Files, sum)
	}
}

// A NAT item is judged on the bridge and the capture inside the NAT, with
// its caller at the inside address.
func TestAnalyzeG0aNAT(t *testing.T) {
	dir := g0aRunDir(t)
	r := readRun(t, dir)
	r.CaseID, r.Variant, r.Outcome.Declared = "N01", "preserve", "pass"
	// The capture inside the NAT, as g0a records it beside the bridge's.
	inside, health := r.Captures[0], r.CaptureHealth[0]
	inside.ID, health.Capture = g0a.NATInsideID, g0a.NATInsideID
	r.Captures, r.CaptureHealth = append(r.Captures, inside), append(r.CaptureHealth, health)
	if err := g0a.WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, g0a.CallFile), []byte(`{"caller":"ua-a","callee":"ua-b","duration":"20s"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var got offline.Input
	old := analyzeOffline
	t.Cleanup(func() { analyzeOffline = old })
	// A judgment cites the point inside the NAT, which run.json must know.
	at := time.Date(2026, 12, 4, 15, 0, 5, 0, time.UTC)
	j := judge.Judgment{ID: "packets-ua-a", Kind: judge.Packets, Result: judge.Holds, EvidenceFrom: at, EvidenceTo: at}
	analyzeOffline = func(in offline.Input) (offline.Result, error) {
		got = in
		j.Evidence = []string{in.Points[1].ID}
		return offline.Result{Seen: baseline.Seen{Judgments: []judge.Judgment{j}}, Outcome: runjson.Outcome{Declared: "pass", Holds: true}},
			analysis.Write(in.Dir, analysis.Analysis{})
	}
	if _, err := analyzeG0a(dir, oracle.Params{}, nil); err != nil {
		t.Fatal(err)
	}
	ua, _ := got.Topology.UA("ua-a")
	if !slices.Equal(got.Points, offline.NATPoints) || got.HostPoints["ua-a"] != "nat-inside" || got.NAT == nil ||
		got.NAT.Mode != "preserve" || got.NAT.Outside.String() != "10.77.10.21" || ua.IP.String() != "10.77.11.21" {
		t.Errorf("analyzed %+v, NAT %+v; want both points, ua-a at 10.77.11.21 behind a preserving NAT", got, got.NAT)
	}
}

func TestAnalyzeG0aNotABaselineRun(t *testing.T) {
	b, err := os.ReadFile("../../runjson/testdata/g0a-smoke.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "run.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	old := analyzeOffline
	t.Cleanup(func() { analyzeOffline = old })
	analyzeOffline = func(offline.Input) (offline.Result, error) {
		t.Error("a smoke run was analyzed")
		return offline.Result{}, nil
	}
	if _, err := analyzeG0a(dir, oracle.Params{}, nil); err == nil {
		t.Error("analyzeG0a of a smoke run = nil error, want one")
	}
}

func TestItemTopology(t *testing.T) {
	for _, tc := range []struct {
		item        baseline.Item
		relay1, uaC string
	}{
		{baseline.Item{CaseID: "M01"}, "10.77.10.11", "relay-2"},
		{baseline.Item{CaseID: "crosstalk", Variant: "same-relay"}, "10.77.10.11", "relay-1"},
		{baseline.Item{CaseID: "M20", Variant: "wrong-advertised-ip"}, "192.0.2.1", "relay-2"},
		{baseline.Item{CaseID: "T6", Variant: "wrong-ip-no-auto-rec"}, "192.0.2.1", "relay-2"},
	} {
		top := itemTopology(tc.item)
		r1, _ := top.Relay(top.Sets["ua-a"])
		rc, _ := top.Relay(top.Sets["ua-c"])
		if r1.IP.String() != tc.relay1 || rc.Name != tc.uaC {
			t.Errorf("%+v: relay-1 at %s, ua-c through %s; want %s, %s", tc.item, r1.IP, rc.Name, tc.relay1, tc.uaC)
		}
	}
}

// TestAnalyzeG0aHostStateChange does not count a run whose capture netns
// changed during the capture, and keeps its failure.
func TestAnalyzeG0aHostStateChange(t *testing.T) {
	dir := g0aRunDir(t)
	change := "execution/host-state-change: the capture netns gained or lost ct rules or a nat chain"
	r := readRun(t, dir)
	r.G0aBridgeNetfilter.Ruleset.After.CtRules = true
	r.Outcome = &runjson.Outcome{Declared: "negative", Reasons: []runjson.Reason{runjson.Reason(change)}, NotCounted: []runjson.Reason{runjson.Reason(change)}}
	if err := g0a.WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 4, 15, 0, 5, 0, time.UTC)
	failed := judge.Judgment{ID: "sdp-ua-a", Kind: judge.SDP, Result: judge.Fail, Reasons: []string{"content/sdp: not relay-1"},
		Evidence: []string{"bridge"}, EvidenceFrom: at, EvidenceTo: at}
	old := analyzeOffline
	t.Cleanup(func() { analyzeOffline = old })
	analyzeOffline = func(in offline.Input) (offline.Result, error) {
		o := runjson.Outcome{Declared: "negative", Reasons: []runjson.Reason{"content/sdp: not relay-1"}}
		js := []judge.Judgment{failed}
		return offline.Result{Seen: baseline.Seen{Judgments: js}, Outcome: o}, analysis.Write(in.Dir, analysis.Analysis{RunID: "20261204T150000Z-0c3d", Judgments: js})
	}
	res, err := analyzeG0a(dir, oracle.Params{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.NotCounted, []string{change}) || len(res.Judgments) != 1 || res.Judgments[0].Result != judge.Fail {
		t.Errorf("result %+v, want the failure, not counted for the change", res)
	}
	o := readRun(t, dir).Outcome
	want := []runjson.Reason{"content/sdp: not relay-1", runjson.Reason(change)}
	if o == nil || o.Holds || !slices.Equal(o.Reasons, want) || !slices.Equal(o.NotCounted, []runjson.Reason{runjson.Reason(change)}) {
		t.Errorf("run.json outcome %+v, want reasons %q, not counted for the change", o, want)
	}
}

// TestAnalyzeG0aPauseMissed runs T8 400ms again when its pause missed the
// span the anchors check.
func TestAnalyzeG0aPauseMissed(t *testing.T) {
	dir := g0aRunDir(t)
	r := readRun(t, dir)
	r.CaseID, r.Variant = "T8", "400ms"
	declared := []runjson.Reason{"sample-tolerance/anchor-gap: declared"}
	r.Outcome = &runjson.Outcome{Declared: "void", DeclaredReasons: declared, Reasons: []runjson.Reason{"execution/not-judged: g0run does not judge runs"}}
	if err := g0a.WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	missed := runjson.Reason("execution/premise: pause-in-check not reached")
	old := analyzeOffline
	t.Cleanup(func() { analyzeOffline = old })
	analyzeOffline = func(in offline.Input) (offline.Result, error) {
		s := baseline.Seen{Premises: []baseline.Premise{baseline.PremiseCapture, baseline.PremiseStopAndCont}}
		o := runjson.Outcome{Declared: "void", DeclaredReasons: declared, Reasons: []runjson.Reason{missed}, NotCounted: []runjson.Reason{missed}}
		return offline.Result{Seen: s, Outcome: o}, analysis.Write(in.Dir, analysis.Analysis{RunID: "20261204T150000Z-0c3d"})
	}
	res, err := analyzeG0a(dir, oracle.Params{}, nil)
	if err != nil || !res.PauseMissed {
		t.Errorf("result %+v, %v; want the pause missed", res, err)
	}
}

// TestAnalyzeG0aNoRunJSON does not count a run that wrote no run.json,
// as g0run variant leaves one whose record failed validation, and goes
// on with the suite.
func TestAnalyzeG0aNoRunJSON(t *testing.T) {
	old := analyzeOffline
	t.Cleanup(func() { analyzeOffline = old })
	analyzeOffline = func(offline.Input) (offline.Result, error) {
		t.Error("a run without run.json was analyzed")
		return offline.Result{}, nil
	}
	res, err := analyzeG0a(t.TempDir(), oracle.Params{}, nil)
	if err != nil || len(res.NotCounted) != 1 || judge.KeyOf(res.NotCounted[0]) != judge.ExecutionNotJudged {
		t.Errorf("result %+v, %v; want not counted as not judged", res, err)
	}
}

// TestAnalyzeG0aLoadGate does not count a run whose load1 before the
// capture was over the suite's gate, unless a failure stands.
func TestAnalyzeG0aLoadGate(t *testing.T) {
	at := time.Date(2026, 12, 4, 15, 0, 5, 0, time.UTC)
	failed := judge.Judgment{ID: "sdp-ua-a", Kind: judge.SDP, Result: judge.Fail, Reasons: []string{"content/sdp: not relay-1"},
		Evidence: []string{"bridge"}, EvidenceFrom: at, EvidenceTo: at}
	packets := failed
	packets.ID, packets.Kind, packets.Reasons = "packets-ua-a", judge.Packets, []string{"content/packets: a foreign source"}
	for _, tc := range []struct {
		name  string
		load1 float64
		gate  *suite.LoadGate
		item  string // self-test 1, which declares fail, or M20 port-block
		js    []judge.Judgment
		want  bool
	}{
		{"over the gate", 40, &loadGate, "", nil, true},
		{"at the gate", 32, &loadGate, "", nil, false},
		{"no gate", 40, nil, "", nil, false},
		{"over the gate with a failure", 40, &loadGate, "", []judge.Judgment{failed}, false},
		{"over the gate, failing as self-test 1 declares", 40, &loadGate, "1", []judge.Judgment{failed, packets}, true},
	} {
		dir := g0aRunDir(t)
		r := readRun(t, dir)
		r.G0aBridgeNetfilter.Load.Before.Load1 = tc.load1
		declared := runjson.Declared("negative")
		if tc.item != "" {
			r.CaseID, r.Variant, declared = "selftest", runjson.Variant(tc.item), "fail"
			r.Outcome = &runjson.Outcome{Declared: declared, Reasons: []runjson.Reason{"execution/not-judged: g0run does not judge runs"}}
		}
		if err := g0a.WriteRunJSON(dir, r); err != nil {
			t.Fatal(err)
		}
		old := analyzeOffline
		analyzeOffline = func(in offline.Input) (offline.Result, error) {
			o := runjson.Outcome{Declared: declared, Holds: tc.js == nil || tc.item != ""}
			for _, j := range tc.js {
				o.Reasons = append(o.Reasons, runjson.Reason(j.Reasons[0]))
			}
			return offline.Result{Seen: baseline.Seen{Judgments: tc.js}, Outcome: o}, analysis.Write(in.Dir, analysis.Analysis{RunID: "20261204T150000Z-0c3d", Judgments: tc.js})
		}
		res, err := analyzeG0a(dir, oracle.Params{}, tc.gate)
		analyzeOffline = old
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := slices.ContainsFunc(res.NotCounted, func(s string) bool { return judge.KeyOf(s) == judge.PreconditionHostLoad })
		if got != tc.want || got && readRun(t, dir).Outcome.Holds {
			t.Errorf("%s: not counted %q, want host load %t", tc.name, res.NotCounted, tc.want)
		}
	}
}

// TestCheckT1 compares the r of the T1 runs a suite keeps across their
// delays, stops the analysis when a pair breaks B or its premise, says
// when the comparison is void, and leaves a suite without T1 alone.
func TestCheckT1(t *testing.T) {
	b := oracle.Batch{W0CausalMs: oracle.Interval{Lo: -4.576, Hi: 28.128}}
	// suiteOf writes a suite of the T1 runs with these delays, all kept
	// and holding with r 18 ms and X 1 ms, but edit may change run 2's.
	suiteOf := func(t *testing.T, variants []string, edit func(*analysis.FirstSample)) string {
		dir := t.TempDir()
		s := suite.Suite{ID: "s1", Environment: "g0a-podman"}
		for i, v := range variants {
			id := fmt.Sprintf("r%d", i)
			run := filepath.Join(dir, id)
			r := readRun(t, g0aRunDir(t))
			r.CaseID, r.Variant, r.Outcome = "T1", runjson.Variant(v), &runjson.Outcome{Declared: "condition", Holds: true}
			if err := os.MkdirAll(run, 0o755); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(r)
			if err == nil {
				err = os.WriteFile(filepath.Join(run, "run.json"), raw, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			f := &analysis.FirstSample{RMs: 18, XMs: 1}
			if i == 2 && edit != nil {
				edit(f)
			}
			d := analysis.Direction{Direction: judge.Direction{CallID: "c1", From: "ua-b", To: "ua-a"}, FirstSample: f}
			if err := analysis.Write(run, analysis.Analysis{RunID: id, Directions: []analysis.Direction{d}}); err != nil {
				t.Fatal(err)
			}
			s.Runs = append(s.Runs, suite.Run{CaseID: "T1", Variant: runjson.Variant(v), Attempt: i/3 + 1, RunID: runjson.RunID(id),
				Result: &suite.Result{Decision: "keep", Why: "every judgment holds"}})
		}
		if err := s.Save(dir); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	nine := []string{"0ms", "200ms", "2000ms", "0ms", "200ms", "2000ms", "0ms", "200ms", "2000ms"}
	var w strings.Builder
	dir := suiteOf(t, nine, func(f *analysis.FirstSample) { f.RMs += 2 })
	if err := checkT1(dir, b, &w); err != nil || !strings.HasPrefix(w.String(), "T1 across delays holds in 27 pairs") {
		t.Fatalf("r within 2 ms: %q (%v), want 27 pairs holding", w.String(), err)
	}
	if out, _ := os.ReadFile(filepath.Join(dir, t1File)); strings.Count(string(out), "\n") != 27 || strings.Contains(string(out), "void") {
		t.Errorf("%s:\n%s\nwant the 27 pairs", t1File, out)
	}
	// B is the joined interval's 32.704 ms and 40 ms.
	if err := checkT1(suiteOf(t, nine, func(f *analysis.FirstSample) { f.RMs += 80 }), b, io.Discard); err == nil || !strings.Contains(err.Error(), "r2") {
		t.Errorf("r of r2 80 ms later: %v, want an error naming r2", err)
	}
	// X 41 ms apart breaks B's premise.
	if err := checkT1(suiteOf(t, nine, func(f *analysis.FirstSample) { f.XMs += 41 }), b, io.Discard); err == nil || !strings.Contains(err.Error(), "r2") {
		t.Errorf("X of r2 41 ms later: %v, want an error naming r2", err)
	}
	// A run that does not hold leaves 2000ms two runs.
	w.Reset()
	dir = suiteOf(t, nine, nil)
	r := readRun(t, filepath.Join(dir, "r2"))
	r.Outcome.Holds, r.Outcome.Reasons = false, []runjson.Reason{"sample-tolerance/w0-causal: outside the interval"}
	raw, err := json.Marshal(r)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "r2", "run.json"), raw, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	want := "T1 across delays is void: 2 runs with a delay of 2000 ms, want 3\n"
	if err := checkT1(dir, b, &w); err != nil || w.String() != want {
		t.Errorf("r2 not holding: %q (%v), want %q", w.String(), err, want)
	}
	if out, _ := os.ReadFile(filepath.Join(dir, t1File)); !strings.Contains(string(out), "void: 2 runs with a delay of 2000 ms") {
		t.Errorf("%s:\n%s\nwant the void reason", t1File, out)
	}
	if err := os.Remove(filepath.Join(dir, "r2", "run.json")); err != nil {
		t.Fatal(err)
	}
	if err := checkT1(dir, b, io.Discard); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("r2 without run.json: %v, want its read error", err)
	}
	// A suite of -only M01 has no T1 to compare.
	dir = t.TempDir()
	s := suite.Suite{ID: "s1", Environment: "g0a-podman", Runs: []suite.Run{{CaseID: "M01", Attempt: 1}}}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	w.Reset()
	if err := checkT1(dir, b, &w); err != nil || w.Len() > 0 {
		t.Errorf("no T1: %q (%v), want nothing", w.String(), err)
	}
	if _, err := os.Stat(filepath.Join(dir, t1File)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no T1: %s is there (%v), want none", t1File, err)
	}
}
