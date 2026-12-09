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
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

// widthStop is what Check says of a width limit resting on one sample.
const widthStop = "batches[0] (g0a-podman): injectionWidthMs.n 1 is under 100"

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
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	b, stops := calib.Compose(b, runs)
	if len(stops) > 0 {
		t.Fatalf("compose: %v", stops)
	}
	if dDir > 0 {
		b.DDirMs[ab] = dDir
	}
	c, stops := calib.Candidate(p, b, runs)
	got, _ := c.Batch("g0a-podman")
	return got, stops
}

func TestCandidate(t *testing.T) {
	b, stops := candidate(t, candidateRuns(), 0)
	if !slices.Equal(stops, []string{widthStop}) {
		t.Errorf("stops %q, want only %q", stops, widthStop)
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
// its FinishedAt, which no other run measured.
func TestCandidateFinishedAtNotMeasured(t *testing.T) {
	runs := candidateRuns()
	runs[2].Injection.FinishedAtMinusEMaxMs = nil
	if _, stops := candidate(t, runs, 0); !hasStop(stops, "stop-relay runs: none included measured FinishedAt") {
		t.Errorf("stops %q, want one for FinishedAt", stops)
	}
}

// TestCandidateWidthLimit gives the port block 100 widths up to 1.49 ms:
// the batch's own limit becomes 1.49 ms plus half, rounded up to 2.5 ms.
func TestCandidateWidthLimit(t *testing.T) {
	runs := candidateRuns()
	block := runs[4]
	for i := range 99 {
		b := block
		b.Injection = &calib.Injection{PreCutMs: 18, WidthMs: 0.5 + float64(i+1)/100}
		runs = append(runs, b)
	}
	b, stops := candidate(t, runs, 0)
	got := 0.0
	if b.InjectionWidthLimitMs != nil {
		got = *b.InjectionWidthLimitMs
	}
	if got != 2.5 || len(stops) > 0 {
		t.Errorf("limit %g ms, stops %q; want 2.5 ms and no stop", got, stops)
	}
}
