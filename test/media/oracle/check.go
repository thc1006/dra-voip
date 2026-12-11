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

package oracle

import (
	"fmt"
	"math"
	"slices"

	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
)

// The cell and subwindow lengths and the window the grid code is written
// for. Another window length changes these.
const (
	CellMs = 100
	SubMs  = 40
	Window = "hann"
)

// Check returns why p's calibration does not hold, or nothing. It also
// checks that the keys the program fixes match its constants.
func (p Params) Check() []string {
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	if p.Tone.Frequencies != tone.Frequencies {
		add("tone.frequencies %v, want %v", p.Tone.Frequencies, tone.Frequencies)
	}
	if p.Tone.Amplitude < 1 || p.Tone.Amplitude > math.MaxInt16 {
		add("tone.amplitude %d is not from 1 to 32767", p.Tone.Amplitude)
	}
	if p.Tone.Phases < 1 {
		add("tone.phases %d is under 1", p.Tone.Phases)
	}
	m := p.Marker
	if m.Generator != playfile.Generator || m.Samples != playfile.MarkerSamples || m.PeriodSamples != playfile.PeriodSamples || m.Offset != 0 {
		add("marker %s, %d samples every %d from %d; want %s, %d every %d from 0",
			m.Generator, m.Samples, m.PeriodSamples, m.Offset, playfile.Generator, playfile.MarkerSamples, playfile.PeriodSamples)
	}
	if m.Amplitude != p.Tone.Amplitude {
		add("marker.amplitude %d, want tone.amplitude %d", m.Amplitude, p.Tone.Amplitude)
	}
	if g := p.Grid; g.CellMs != CellMs || g.SubMs != SubMs || g.Window != Window {
		add("grid %s %d ms cells and %d ms subwindows, want %s %d and %d", g.Window, g.CellMs, g.SubMs, Window, CellMs, SubMs)
	}
	if c := p.Coverage; c.CMin <= 0 || c.CMin > 1 || c.PreInjectionSpanCells != int(math.Ceil(float64(p.Counts.N)/c.CMin)) {
		add("coverage.preInjectionSpanCells %d is not counts.n %d over cMin %g, rounded up", c.PreInjectionSpanCells, p.Counts.N, c.CMin)
	}
	out = append(out, checkProvenance(p.Provenance, topProvenance)...)
	out = append(out, p.checkDeclared()...)
	for i, b := range p.Batches {
		for _, s := range b.check(p.Limits) {
			add("batches[%d] (%s): %s", i, b.Name, s)
		}
		// One image serves every batch.
		if m := b.Pjmedia; m != nil && (m.Commit != p.Pjmedia.Commit || m.ConfBackend != p.Pjmedia.ConfBackend) {
			add("batches[%d] (%s): pjmedia of commit %s and %s, want the top-level %s and %s",
				i, b.Name, m.Commit, m.ConfBackend, p.Pjmedia.Commit, p.Pjmedia.ConfBackend)
		}
	}
	return out
}

func (b Batch) check(l Limits) []string {
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	for name, t := range map[string]Threshold{"detection.cell": b.Detection.Cell, "detection.subwindow": b.Detection.Subwindow} {
		if s := t.check(); s != "" {
			add("%s: %s", name, s)
		}
	}
	if !(b.P >= 0.95) {
		add("p %g is under 0.95", b.P)
	}
	if !(b.Q <= 0.05) {
		add("q %g is over 0.05", b.Q)
	}
	for name, g := range map[string]AnchorGap{"clean": b.AnchorGapMs.Clean, "port-block": b.AnchorGapMs.PortBlock, "stop-relay": b.AnchorGapMs.StopRelay} {
		if !(g.ThresholdMs <= l.AnchorPriorMs) {
			add("anchorGapMs.%s %g ms is over the prior %g ms", name, g.ThresholdMs, l.AnchorPriorMs)
		}
	}
	for dir, d := range b.DDirMs {
		if !(d <= b.DDirPriorMs) {
			add("dDirMs %s %g ms is over the prior %g ms", dir, d, b.DDirPriorMs)
		}
	}
	if b.Derivation.DDirPriorMs != b.DDirPriorMs {
		add("derivation.dDirPriorMs %g, want dDirPriorMs %g", b.Derivation.DDirPriorMs, b.DDirPriorMs)
	}
	if s := b.Derivation.Sum(); b.Derivation.TotalMs != s {
		add("derivation.totalMs %g, want the sum of its terms %g", b.Derivation.TotalMs, s)
	}
	keys := batchProvenance
	if b.Name == "g0b" {
		keys = g0bProvenance
	}
	if b.InjectionWidthLimitMs != nil {
		keys = with(keys, map[string]string{"injectionWidthLimitMs": "declared-limit"})
	}
	if b.Pjmedia != nil {
		keys = with(keys, map[string]string{"pjmedia": "derivation"})
	}
	if w, limit := b.InjectionWidthMs, b.widthLimit(l); w.N > 0 && w.MaxMs > limit {
		add("injectionWidthMs.maxMs %g ms is over the limit %g ms", w.MaxMs, limit)
	}
	out = append(out, checkProvenance(b.Provenance, keys)...)
	slices.Sort(out)
	return out
}

// check returns why t does not hold: a gap under 20 dB, compared as a
// power ratio under 100 so that exactly 20 dB holds, or dB values that
// do not follow from the ends.
func (t Threshold) check() string {
	if !(t.AbsentMax > 0 && t.PresentMin >= 100*t.AbsentMax) {
		return fmt.Sprintf("gap from %g to %g is under a power ratio of 100", t.AbsentMax, t.PresentMin)
	}
	lo, hi := 10*math.Log10(t.AbsentMax), 10*math.Log10(t.PresentMin)
	mid := (lo + hi) / 2
	const tol = 1e-6
	if math.Abs(t.MidpointDb-mid) > tol || math.Abs(t.MarginLowDb-(mid-lo)) > tol || math.Abs(t.MarginHighDb-(hi-mid)) > tol || math.Abs(t.GapDb-(hi-lo)) > tol {
		return fmt.Sprintf("midpoint, margins and gap %g, %g, %g, %g dB, want %g, %g, %g, %g", t.MidpointDb, t.MarginLowDb, t.MarginHighDb, t.GapDb, mid, mid-lo, hi-mid, hi-lo)
	}
	return ""
}
