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

package calib_test

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

// candidateRuns are two clean runs, a relay stop, a wrong advertised IP
// and a port block whose negative window holds the peer's tone in one
// cell, 790 ms after E_max, of 40.
func candidateRuns() []calib.Run {
	runs := []calib.Run{calRun("g0a-podman", "clean", 1e-3, 2, 40), calRun("g0a-podman", "clean", 1e-2, 4, 60)}
	stop := calRun("g0a-podman", "stop-relay", 1e-3, 1, 50)
	stop.Injection = &calib.Injection{PreCutMs: 10, WidthMs: 2, FinishedAtMinusEMaxMs: new(3.0)}
	wrongIP := calRun("g0a-podman", "wrong-advertised-ip", 1e-3, 2, 40)
	wrongIP.Directions[0] = calib.Direction{Key: ab, SendErrorGapMaxMs: calib.Ms(judge.SendErrorPeriod) + 10}
	block := calRun("g0a-podman", "port-block", 1e-3, 3, 90)
	block.Injection = &calib.Injection{PreCutMs: 18, WidthMs: 0.5}
	block.Load = calib.Load{CPUSomeAvg10: 1.5, LoadAvg1: 3, Containers: 6}
	cells := []calib.NegativeCell{{FromMs: 790, Level: 1}}
	for i := range 39 {
		cells = append(cells, calib.NegativeCell{FromMs: 1000 + 100*float64(i), Level: 1e-12})
	}
	block.Directions[0].NegativeCells = cells
	return append(runs, stop, wrongIP, block)
}

func candidate(t *testing.T, runs []calib.Run, dDir float64) (oracle.Batch, []string) {
	t.Helper()
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	env := runs[0].Environment
	if env == "g0a-docker" {
		d := p.Batches[0]
		d.Name, d.Environments = env, []string{env}
		p.Batches = append(p.Batches, d)
	}
	b, err := p.Batch(env)
	if err != nil {
		t.Fatal(err)
	}
	b, stops := calib.Compose(b, "s1", runs)
	if len(stops) > 0 {
		t.Fatalf("compose: %v", stops)
	}
	if dDir > 0 {
		b.DDirMs[ab] = dDir
	}
	c, stops := calib.Candidate(p, b, "s1", runs)
	got, _ := c.Batch(env)
	return got, stops
}

func TestCandidate(t *testing.T) {
	b, stops := candidate(t, candidateRuns(), 0)
	if len(stops) > 0 {
		t.Errorf("stops %q, want none", stops)
	}
	// 500 + 5 + 10 + 20 + 240 + 20 + 5 (w0's high end) + 0 + 4.5 (the
	// template's alignment error).
	if d := b.Derivation; d.TotalMs != 804.5 || d.W0CausalHiMs != 5 {
		t.Errorf("derivation %+v, want a total of 804.5 ms with w0 at 5 ms", d)
	}
	// D_dir 6.001 ms and 776 ms start the window at 782.001 ms: 1 of 40.
	if math.Abs(b.Q-(1.0/40+0.02)) > 1e-12 {
		t.Errorf("q = %v, want 1/40 plus 2 points", b.Q)
	}
	if b.PreCutTolMs.PortBlock != 27.001 || b.InjectionWidthMs != (oracle.Distribution{N: 1, MinMs: 0.5, MedianMs: 0.5, MaxMs: 0.5}) {
		t.Errorf("pre-cut %+v, width %+v, want 27.001 ms and one width of 0.5 ms", b.PreCutTolMs, b.InjectionWidthMs)
	}
	// 10 ms over the period, and half of it and the log's 1 ms on top.
	if b.SendErrorTolMs != 16 {
		t.Errorf("Error sending RTP tolerance %g ms, want 16 ms", b.SendErrorTolMs)
	}
	if l := b.Load; l.LoadAvg1 != (oracle.Interval{Lo: 0, Hi: 3}) || l.Containers != (oracle.Interval{Lo: 0, Hi: 6}) {
		t.Errorf("load %+v, want 0 to 3 and 0 to 6 containers", l)
	}
}

// TestCandidateBatchPjmedia derives the tail from the batch's own jitter
// buffer size of 400 ms, not the top-level 500 ms.
func TestCandidateBatchPjmedia(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	m := p.Pjmedia
	m.JBMaxMs.Value = 400
	p.Batches[0].Pjmedia = &m
	runs := candidateRuns()
	b, _ := calib.Compose(p.Batches[0], "s1", runs)
	c, _ := calib.Candidate(p, b, "s1", runs)
	got, _ := c.Batch("g0a-podman")
	if d := got.Derivation; d.JBMaxMs != 400 || d.TotalMs != 704.5 {
		t.Errorf("derivation %+v, want jbMaxMs 400 and a total of 704.5 ms", d)
	}
}

// TestCandidateQFollowsDDir starts the negative window after the cell with
// the peer's tone when D_dir is 20 ms.
func TestCandidateQFollowsDDir(t *testing.T) {
	b, _ := candidate(t, candidateRuns(), 20)
	if math.Abs(b.Q-0.02) > 1e-12 {
		t.Errorf("q = %v, want 0 of 39 plus 2 points", b.Q)
	}
}

// TestCandidateBounds starts the negative window at 780 ms, the 1 ms the
// tail adds included, after a D_dir of 4 ms: the peer at 779.5 ms is out,
// and at 780.5 ms it is in, at a level exactly on the midpoint of clean
// levels 1 and 2^-40. A second port block makes the width median 1 ms;
// the relay stop's width of 2 ms is not taken.
func TestCandidateBounds(t *testing.T) {
	runs := candidateRuns()
	for i := range 2 {
		runs[i].Directions[0].Cell = calib.Levels{PresentMin: 1, PresentMax: 1, AbsentMin: 0x1p-40, AbsentMax: 0x1p-40}
	}
	runs[4].Directions[0].NegativeCells[0] = calib.NegativeCell{FromMs: 779.5, Level: 1}
	runs[4].Directions[0].NegativeCells = slices.Insert(runs[4].Directions[0].NegativeCells, 1, calib.NegativeCell{FromMs: 780.5, Level: 0x1p-20})
	wider := calRun("g0a-podman", "port-block", 1e-3, 3, 90)
	wider.Injection = &calib.Injection{PreCutMs: 4, WidthMs: 1.5}
	b, _ := candidate(t, append(runs, wider), 4)
	if math.Abs(b.Q-(1.0/40+0.02)) > 1e-12 {
		t.Errorf("q = %v, want 1/40 plus 2 points", b.Q)
	}
	if want := (oracle.Distribution{N: 2, MinMs: 0.5, MedianMs: 1, MaxMs: 1.5}); b.InjectionWidthMs != want {
		t.Errorf("width %+v, want %+v", b.InjectionWidthMs, want)
	}
}

func TestCandidateStops(t *testing.T) {
	slow := candidateRuns()
	slow[1].Directions[0].DelayLeastMaxMs = 515.5
	if _, stops := candidate(t, slow, 0); !hasStop(stops, "clean run") {
		t.Errorf("a clean delay over 515 ms: stops %q", stops)
	}
	loud := candidateRuns()
	for i := range 3 {
		loud[4].Directions[0].NegativeCells[1+i].Level = 1
	}
	if _, stops := candidate(t, loud, 0); !hasStop(stops, "q ") || !slices.ContainsFunc(stops, func(s string) bool { return strings.Contains(s, "is over 0.05") }) {
		t.Errorf("4 of 40 cells with the peer: stops %q, want q over 5%% from Q and from Check", stops)
	}
}

// TestCandidateVariantNotIncluded excludes the one run of a variant that
// a tolerance comes from.
func TestCandidateVariantNotIncluded(t *testing.T) {
	for i, want := range map[int]string{2: "stop-relay runs", 3: "no direction without RTP", 4: "port-block runs"} {
		runs := candidateRuns()
		runs[i].Included, runs[i].Reasons = false, []string{"excluded"}
		if _, stops := candidate(t, runs, 0); !hasStop(stops, want) {
			t.Errorf("%s excluded: stops %q, want one starting %q", runs[i].Variant, stops, want)
		}
	}
}

// TestCandidateFinishedAtNotMeasured keeps the stop-relay run but drops
// its FinishedAt, which no other run measured. G0b's relay is no
// container, so a g0b batch needs none.
func TestCandidateFinishedAtNotMeasured(t *testing.T) {
	runs := candidateRuns()
	runs[2].Injection.FinishedAtMinusEMaxMs = nil
	if _, stops := candidate(t, runs, 0); !hasStop(stops, "stop-relay runs: none included measured FinishedAt") {
		t.Errorf("stops %q, want one for FinishedAt", stops)
	}
	for i := range runs {
		runs[i].Environment = "g0b"
	}
	if _, stops := candidate(t, runs, 0); hasStop(stops, "stop-relay runs: none included measured FinishedAt") {
		t.Errorf("g0b: stops %q, want none for FinishedAt", stops)
	}
}

// TestCandidateRunners records each runner of a docker batch's runs once
// and stops when none recorded one; a podman batch records none.
func TestCandidateRunners(t *testing.T) {
	a := oracle.Runner{Kernel: "7.0.0-1020-azure", CPU: "AMD EPYC 7763 64-Core Processor"}
	b := oracle.Runner{Kernel: "7.0.0-1020-azure", CPU: "Intel(R) Xeon(R) Platinum 8370C CPU @ 2.80GHz"}
	runs := candidateRuns()
	for i := range runs {
		runs[i].Runner = &a
	}
	runs[1].Runner = &b
	if got, stops := candidate(t, runs, 0); len(got.Runners) != 0 || len(stops) > 0 {
		t.Errorf("podman: runners %v, stops %q; want none", got.Runners, stops)
	}
	for i := range runs {
		runs[i].Environment = "g0a-docker"
	}
	if got, stops := candidate(t, runs, 0); !slices.Equal(got.Runners, []oracle.Runner{a, b}) || len(stops) > 0 {
		t.Errorf("docker: runners %v, stops %q; want %v", got.Runners, stops, []oracle.Runner{a, b})
	}
	for i := range runs {
		runs[i].Runner = nil
	}
	if _, stops := candidate(t, runs, 0); !hasStop(stops, "g0a-docker runs: none included recorded its runner") {
		t.Errorf("docker without runners: stops %q, want one for the runners", stops)
	}
}

// TestCandidateDockerWidths gives a docker batch's width limit the
// widths of each variant; a podman batch keeps its declared text.
func TestCandidateDockerWidths(t *testing.T) {
	runs := candidateRuns()
	podman, _ := candidate(t, runs, 0)
	for i := range runs {
		runs[i].Environment, runs[i].Runner = "g0a-docker", &oracle.Runner{Kernel: "7.0.0-1020-azure", CPU: "x"}
	}
	docker, _ := candidate(t, runs, 0)
	i := slices.IndexFunc(docker.Provenance, func(p oracle.Provenance) bool { return p.Key == "injectionWidthLimitMs" })
	want := podman.Provenance[i].Data + "; suite s1 measured port-block 0.5 to 0.5 ms (n 1), stop-relay 2 to 2 ms (n 1)"
	if got := docker.Provenance[i].Data; got != want {
		t.Errorf("docker width limit data %q, want %q", got, want)
	}
}

// TestCandidateWidthLimit keeps g0a-podman's declared width limit over
// the one port block's width, stops at a port block wider than it, and
// names the width of one left out for it.
func TestCandidateWidthLimit(t *testing.T) {
	b, _ := candidate(t, candidateRuns(), 0)
	got := 0.0
	if b.InjectionWidthLimitMs != nil {
		got = *b.InjectionWidthLimitMs
	}
	if got != 8.5 {
		t.Errorf("limit %g ms, want the declared 8.5 ms", got)
	}
	runs := candidateRuns()
	runs[4].Injection.WidthMs = 9
	want := "batches[0] (g0a-podman): injectionWidthMs.maxMs 9 ms is over the limit 8.5 ms"
	if _, stops := candidate(t, runs, 0); !hasStop(stops, want) {
		t.Errorf("a port block 9 ms wide: stops %q, want %q", stops, want)
	}
	// One left out for its width, as a G0b run is, names its width and
	// stops nothing.
	wide := candidateRuns()[4]
	wide.Injection.WidthMs, wide.Included, wide.Reasons = 9, false, []string{judge.LimitInjectionWidth.Reason("9 ms wide, at most 8.5 ms")}
	c, stops := candidate(t, append(candidateRuns(), wide), 0)
	i := slices.IndexFunc(c.Provenance, func(p oracle.Provenance) bool { return p.Key == "injectionWidthLimitMs" })
	if len(stops) > 0 || i < 0 || !strings.HasSuffix(c.Provenance[i].Data, "; suite s1 left out runs over the limit that were 9 ms wide") {
		t.Errorf("a port block left out for its width: stops %q, provenance %+v; want no stop and its width named", stops, c.Provenance)
	}
}

// TestCandidateSourced names, in the provenance of every key the runs
// set, the suite and how many runs of each variant measured it, with the
// tone phases of the clean runs where the detection thresholds and P
// come from. A run counts only for what it measured: the wrong advertised
// IP has no RTP, so no transit or bracket width, while a bracket width of
// 0 is a measure; the pause's pre-cut is not a variant's, and the relay
// stop has no negative window. The D_dir prior keeps its data.
func TestCandidateSourced(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	runs := candidateRuns()
	runs[0].Directions[0].BracketWidthMaxMs = 0
	pause := calRun("g0a-podman", "pause", 1e-3, 610, 40)
	pause.Injection = &calib.Injection{PreCutMs: 900}
	runs = append(runs, pause)
	clean := "suite s1, runs: 2 clean"
	for _, c := range []struct {
		phase int
		want  string
	}{{0, clean + ", all at tone phase 0 of 32"}, {12, clean + ", at tone phases 0 12 of 32"}} {
		runs[1].TonePhase = c.phase
		composed, _ := calib.Compose(b, "s1", runs)
		cand, _ := calib.Candidate(p, composed, "s1", runs)
		got, _ := cand.Batch("g0a-podman")
		want := map[string]string{
			"detection.cell": c.want, "detection.subwindow": c.want, "p": c.want,
			"q":                 "suite s1, runs: 1 port-block",
			"dDirMs":            "suite s1, runs: 2 clean, 1 port-block, 1 stop-relay",
			"w0CausalMs":        "suite s1, runs: 2 clean, 1 pause, 1 port-block, 1 stop-relay",
			"recordingLengthMs": "suite s1, runs: 2 clean, 1 pause, 1 port-block, 1 stop-relay",
			"bracketWidthTolMs": "suite s1, runs: 2 clean, 1 port-block, 1 stop-relay",
			"anchorGapMs":       "suite s1, runs: 2 clean, 1 port-block, 1 stop-relay",
			"preCutTolMs":       "suite s1, runs: 1 port-block, 1 stop-relay",
			"sendErrorTolMs":    "suite s1, runs: 1 wrong-advertised-ip",
			"dDirPriorMs":       "initial value",
		}
		data := map[string]string{}
		for _, v := range got.Provenance {
			data[v.Key] = v.Data
		}
		for k, w := range want {
			if data[k] != w {
				t.Errorf("phase %d: %s data %q, want %q", c.phase, k, data[k], w)
			}
		}
	}
	if b.Provenance[0].Data != "initial value" {
		t.Errorf("Compose changed its batch's provenance to %q", b.Provenance[0].Data)
	}
}

// TestCandidateMargins recomputes each limit and interval from the runs'
// extremes with the resolution its margin names, so that a margin cannot
// say other than the code adds.
func TestCandidateMargins(t *testing.T) {
	b, _ := candidate(t, candidateRuns(), 0)
	margin := map[string]string{}
	for _, p := range b.Provenance {
		margin[p.Key] = p.Margin
	}
	plus := regexp.MustCompile(`plus ([0-9.]+ ?[µm]?s)`)
	res := func(key string) time.Duration {
		m := plus.FindStringSubmatch(margin[key])
		if m == nil {
			t.Fatalf("%s margin %q names no resolution", key, margin[key])
		}
		d, err := time.ParseDuration(strings.ReplaceAll(m[1], " ", ""))
		if err != nil {
			t.Fatalf("%s margin %q: %v", key, margin[key], err)
		}
		return d
	}
	upper := func(key string, maxMs float64) float64 {
		return calib.Ms(calib.UpperLimit(time.Duration(maxMs*float64(time.Millisecond)), res(key)))
	}
	// The runs' extremes: transit 4 ms, bracket width 10 ms, w0 4 ms,
	// length -1 ms, pre-cut 18 and 10 ms, 10 ms over the send error period.
	w0Lo, w0Hi := calib.Widen(4*time.Millisecond, 4*time.Millisecond, res("w0CausalMs"))
	lenLo, lenHi := calib.Widen(-time.Millisecond, -time.Millisecond, res("recordingLengthMs"))
	for _, c := range []struct {
		key       string
		got, want float64
	}{
		{"dDirMs", b.DDirMs[ab], upper("dDirMs", 4)},
		{"bracketWidthTolMs", b.BracketWidthTolMs, upper("bracketWidthTolMs", 10)},
		{"w0CausalMs", b.W0CausalMs.Lo, calib.Ms(w0Lo)},
		{"w0CausalMs", b.W0CausalMs.Hi, calib.Ms(w0Hi)},
		{"recordingLengthMs", b.RecordingLengthMs.Lo, calib.Ms(lenLo)},
		{"recordingLengthMs", b.RecordingLengthMs.Hi, calib.Ms(lenHi)},
		{"preCutTolMs", b.PreCutTolMs.PortBlock, upper("preCutTolMs", 18)},
		{"preCutTolMs", b.PreCutTolMs.StopRelay, upper("preCutTolMs", 10)},
		{"sendErrorTolMs", b.SendErrorTolMs, upper("sendErrorTolMs", 10)},
	} {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v from the margin %q", c.key, c.got, c.want, margin[c.key])
		}
	}
	for key, want := range map[string]string{"anchorGapMs": "5 ms", "p": "2 percentage points", "q": "2 percentage points"} {
		if margin[key] != want {
			t.Errorf("%s margin %q, want %q", key, margin[key], want)
		}
	}
}
