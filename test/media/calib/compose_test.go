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
	"github.com/thc1006/dra-voip/test/media/oracle"
)

const ab = "ua-a/relay-1/ua-b"

// calRun is an included run of env with one direction: a 1e-9 absent
// tone, the peer at present, and the given transit and anchor gap.
func calRun(env, variant string, present, transit, gap float64) calib.Run {
	lv := calib.Levels{PresentMin: present, PresentMax: 1, AbsentMin: 1e-12, AbsentMax: 1e-9}
	return calib.Run{
		Environment: env, Variant: variant, ToneAmplitude: 8192, TonePhases: 32, Included: true,
		Directions: []calib.Direction{{
			Key: ab, TransitMaxMs: transit, PeerCells: []float64{present, 1, 1, 1},
			Cell: lv, Subwindow: lv, W0MinusBoundMs: new(4.0), LengthMinusDisconnectMs: new(-1.0),
			BracketWidthMaxMs: 10, AnchorGapMaxMs: gap,
		}},
	}
}

func podmanBatch() oracle.Batch {
	return oracle.Batch{Name: "g0a-podman", Environments: []string{"g0a-podman"}, DDirPriorMs: 50}
}

func TestComposeUpper(t *testing.T) {
	runs := []calib.Run{
		calRun("g0a-podman", "clean", 1e-3, 2, 40),
		calRun("g0a-podman", "clean", 1e-2, 4, 60),
		calRun("g0a-podman", "port-block", 1, 3, 90),
		calRun("g0a-podman", "stop-relay", 1, 1, 50),
		// Another environment's run is not this batch's.
		calRun("g0a-docker", "clean", 1, 30, 200),
	}
	runs[1].Directions[0].W0MinusBoundMs, runs[1].Directions[0].LengthMinusDisconnectMs = new(10.0), new(1.0)
	excluded := calRun("g0a-podman", "clean", 1e-8, 45, 280)
	excluded.Included, excluded.Reasons = false, []string{"precondition/host-state: differs"}
	excluded.ToneAmplitude = 4096
	runs = append(runs, excluded)

	b, stops := calib.Compose(podmanBatch(), runs)
	if len(stops) > 0 {
		t.Fatalf("stops: %v", stops)
	}
	// 4 ms times 1.5 plus 1 us.
	if got := b.DDirMs[ab]; got != 6.001 {
		t.Errorf("dDirMs = %v, want 6.001", got)
	}
	// 4 to 10 ms widened by 3 ms and the 1 ms of a log time.
	if got, want := b.W0CausalMs, (oracle.Interval{Lo: 0, Hi: 14}); got != want {
		t.Errorf("w0CausalMs = %+v, want %+v", got, want)
	}
	if got, want := b.RecordingLengthMs, (oracle.Interval{Lo: -3, Hi: 3}); got != want {
		t.Errorf("recordingLengthMs = %+v, want %+v", got, want)
	}
	// 10 ms times 1.5 plus a sample.
	if got := b.BracketWidthTolMs; got != 15.125 {
		t.Errorf("bracketWidthTolMs = %v, want 15.125", got)
	}
	want := oracle.AnchorGaps{
		Clean:     oracle.AnchorGap{ThresholdMs: 65, MaxMs: 60},
		PortBlock: oracle.AnchorGap{ThresholdMs: 95, MaxMs: 90, CleanOnlyVoids: 1},
		StopRelay: oracle.AnchorGap{ThresholdMs: 65, MaxMs: 50},
	}
	if b.AnchorGapMs != want {
		t.Errorf("anchorGapMs = %+v, want %+v", b.AnchorGapMs, want)
	}
	// Clean runs only: present from 1e-3, absent up to 1e-9, 60 dB.
	if c := b.Detection.Cell; c.PresentMin != 1e-3 || c.AbsentMax != 1e-9 || math.Abs(c.MidpointDb+60) > 1e-9 || math.Abs(c.GapDb-60) > 1e-9 {
		t.Errorf("detection.cell = %+v, want 1e-3 over 1e-9, midpoint -60 dB, gap 60 dB", c)
	}
	if b.Name != "g0a-podman" || b.DDirPriorMs != 50 {
		t.Errorf("batch %s with prior %v, want the template's", b.Name, b.DDirPriorMs)
	}
}

func TestComposeP(t *testing.T) {
	runs := []calib.Run{calRun("g0a-podman", "clean", 1e-3, 2, 40), calRun("g0a-podman", "clean", 1e-2, 2, 40)}
	// The midpoint is -60 dB: 1e-7 is a cell without the peer's tone.
	runs[1].Directions[0].PeerCells = append(make([]float64, 0, 40), 1e-7)
	for range 39 {
		runs[1].Directions[0].PeerCells = append(runs[1].Directions[0].PeerCells, 1)
	}
	b, stops := calib.Compose(podmanBatch(), runs)
	if len(stops) > 0 || math.Abs(b.P-(39.0/40-0.02)) > 1e-12 {
		t.Errorf("p = %v with stops %v, want 39/40 less 2 points", b.P, stops)
	}
	runs[1].Directions[0].PeerCells[1] = 1e-7
	if _, stops := calib.Compose(podmanBatch(), runs); !hasStop(stops, "p ") {
		t.Errorf("38 of 40 cells: stops %v, want p under 95%%", stops)
	}
}

func TestComposeStops(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*calib.Run)
		want string
	}{
		{"another tone", func(r *calib.Run) { r.TonePhases = 8 }, "tone"},
		{"another amplitude", func(r *calib.Run) { r.ToneAmplitude = 4096 }, "tone"},
		{"w0 far out", func(r *calib.Run) { r.Directions[0].W0MinusBoundMs = new(51.4) }, "w0"},
		{"w0 far below", func(r *calib.Run) { r.Directions[0].W0MinusBoundMs = new(-4.0) }, "w0"},
		{"length far out", func(r *calib.Run) { r.Directions[0].LengthMinusDisconnectMs = new(-9.1) }, "recording length"},
		{"no clean run", func(r *calib.Run) { r.Variant = "port-block" }, "clean"},
	} {
		runs := []calib.Run{calRun("g0a-podman", "clean", 1, 2, 40), calRun("g0a-podman", "clean", 1, 2, 40)}
		tc.edit(&runs[1])
		if tc.name == "no clean run" {
			tc.edit(&runs[0])
		}
		if _, stops := calib.Compose(podmanBatch(), runs); !hasStop(stops, tc.want) {
			t.Errorf("%s: stops %v, want one on %q", tc.name, stops, tc.want)
		}
	}
	// At three times the reference range it still holds; in float64 that
	// is 51.300000000000004 ms, not 51.3.
	hi := 17.1
	runs := []calib.Run{calRun("g0a-podman", "clean", 1, 2, 40)}
	runs[0].Directions[0].W0MinusBoundMs, runs[0].Directions[0].LengthMinusDisconnectMs = new(3*hi), new(-9.0)
	if _, stops := calib.Compose(podmanBatch(), runs); len(stops) > 0 {
		t.Errorf("at three times the range: stops %v", stops)
	}
}

// TestComposeAtEquality counts a peer level exactly on the midpoint of
// clean levels 1 and 2^-40 as the tone heard, and a gap exactly at the
// clean threshold as within it.
func TestComposeAtEquality(t *testing.T) {
	runs := []calib.Run{calRun("g0a-podman", "clean", 1, 2, 60), calRun("g0a-podman", "port-block", 1, 2, 65)}
	runs[0].Directions[0].Cell = calib.Levels{PresentMin: 1, PresentMax: 1, AbsentMin: 0x1p-40, AbsentMax: 0x1p-40}
	runs[0].Directions[0].PeerCells = []float64{0x1p-20, 1, 1, 1}
	b, stops := calib.Compose(podmanBatch(), runs)
	if len(stops) > 0 || math.Abs(b.P-0.98) > 1e-12 || b.AnchorGapMs.PortBlock.CleanOnlyVoids != 0 {
		t.Errorf("p %v, port block voids %d, stops %q; want 4 of 4 less 2 points and none", b.P, b.AnchorGapMs.PortBlock.CleanOnlyVoids, stops)
	}
}

func hasStop(stops []string, s string) bool {
	for _, x := range stops {
		if strings.HasPrefix(x, s) {
			return true
		}
	}
	return false
}

// TestComposeNotMeasured leaves out w0 and the length of a direction with
// no RTP, which has neither, and stops when no run measured them.
func TestComposeNotMeasured(t *testing.T) {
	runs := []calib.Run{calRun("g0a-podman", "clean", 1e-3, 2, 40), calRun("g0a-podman", "clean", 1e-3, 2, 40)}
	runs[0].Directions[0].W0MinusBoundMs, runs[0].Directions[0].LengthMinusDisconnectMs = new(6.0), new(-2.0)
	runs[1].Directions[0].W0MinusBoundMs, runs[1].Directions[0].LengthMinusDisconnectMs = new(10.0), new(-1.0)
	wrongIP := calRun("g0a-podman", "wrong-advertised-ip", 1e-3, 2, 40)
	wrongIP.Directions[0] = calib.Direction{Key: ab, SendErrorGapMaxMs: 1030}
	b, stops := calib.Compose(podmanBatch(), append(runs, wrongIP))
	if len(stops) > 0 || b.W0CausalMs != (oracle.Interval{Lo: 3, Hi: 13}) || b.RecordingLengthMs != (oracle.Interval{Lo: -3.5, Hi: 0.5}) {
		t.Errorf("w0 %+v, length %+v, stops %q; want 3 to 13 and -3.5 to 0.5 ms", b.W0CausalMs, b.RecordingLengthMs, stops)
	}
	for i := range runs {
		runs[i].Directions[0].W0MinusBoundMs, runs[i].Directions[0].LengthMinusDisconnectMs = nil, nil
	}
	_, stops = calib.Compose(podmanBatch(), runs)
	if !hasStop(stops, "w0 less the causal bound: not measured") || !hasStop(stops, "recording length less the disconnect: not measured") {
		t.Errorf("nothing measured: stops %q, want both not measured", stops)
	}
}

// TestComposePauseNotInDDir leaves T2's paused runs out of D_dir and the
// bracket width tolerance: their transit spans the pause.
func TestComposePauseNotInDDir(t *testing.T) {
	pause := calRun("g0a-podman", "pause", 1e-3, 610, 40)
	pause.Directions[0].BracketWidthMaxMs = 50
	b, stops := calib.Compose(podmanBatch(), []calib.Run{calRun("g0a-podman", "clean", 1e-3, 4, 40), pause})
	if len(stops) > 0 || b.DDirMs[ab] != 6.001 || b.BracketWidthTolMs != 15.125 {
		t.Errorf("dDirMs %v, bracket %v, stops %q; want 6.001 and 15.125 ms from the clean run", b.DDirMs, b.BracketWidthTolMs, stops)
	}
}

// TestComposePhases names the tone phases of the clean runs where the
// detection thresholds and P come from, and nowhere else.
func TestComposePhases(t *testing.T) {
	b := podmanBatch()
	for _, k := range []string{"detection.cell", "detection.subwindow", "p", "dDirMs"} {
		b.Provenance = append(b.Provenance, oracle.Provenance{Key: k, Data: "seed"})
	}
	runs := []calib.Run{calRun("g0a-podman", "clean", 1e-3, 2, 40), calRun("g0a-podman", "clean", 1e-2, 4, 60), calRun("g0a-podman", "port-block", 1e-3, 3, 90)}
	runs[2].TonePhase = 7
	for _, c := range []struct {
		phase int
		want  string
	}{{0, "2 clean runs, all at tone phase 0 of 32"}, {12, "2 clean runs at tone phases 0 12 of 32"}} {
		runs[1].TonePhase = c.phase
		got, _ := calib.Compose(b, runs)
		var data []string
		for _, p := range got.Provenance {
			data = append(data, p.Data)
		}
		if want := []string{c.want, c.want, c.want, "seed"}; !slices.Equal(data, want) {
			t.Errorf("phase %d: provenance data %q, want %q", c.phase, data, want)
		}
	}
	if b.Provenance[0].Data != "seed" {
		t.Errorf("Compose changed its batch's provenance to %q", b.Provenance[0].Data)
	}
}
