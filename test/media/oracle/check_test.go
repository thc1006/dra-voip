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
	"math"
	"slices"
	"strings"
	"testing"
)

// checkCase runs Check on the fixture after f and wants a problem that
// contains want, or none if want is empty.
func checkCase(t *testing.T, name, want string, f func(p *Params)) {
	t.Helper()
	p, _, err := Load(fixture)
	if err != nil {
		t.Fatal(err)
	}
	f(&p)
	got := p.Check()
	if want == "" && len(got) > 0 || want != "" && !strings.Contains(strings.Join(got, "\n"), want) {
		t.Errorf("%s: Check() = %q, want %q", name, got, want)
	}
}

func TestCheckFixture(t *testing.T) { checkCase(t, "fixture", "", func(*Params) {}) }

// threshold returns a threshold whose ends are gapDb apart; 20 dB is a
// power ratio of exactly 100.
func threshold(absent, ratio float64) Threshold {
	present := absent * ratio
	lo, hi := 10*math.Log10(absent), 10*math.Log10(present)
	mid := (lo + hi) / 2
	return Threshold{PresentMin: present, AbsentMax: absent, MidpointDb: mid, MarginLowDb: mid - lo, MarginHighDb: hi - mid, GapDb: hi - lo}
}

func TestCheckGap(t *testing.T) {
	for _, c := range []struct {
		gapDb float64
		ratio float64
		ok    bool
	}{{15, math.Pow(10, 1.5), false}, {19.9, math.Pow(10, 1.99), false}, {20.0, 100, true}} {
		for _, window := range []string{"cell", "subwindow"} {
			want := "detection." + window + ": gap"
			if c.ok {
				want = ""
			}
			checkCase(t, window, want, func(p *Params) {
				d := &p.Batches[0].Detection
				*map[string]*Threshold{"cell": &d.Cell, "subwindow": &d.Subwindow}[window] = threshold(1e-5, c.ratio)
			})
		}
	}
	checkCase(t, "midpoint", "detection.cell: midpoint", func(p *Params) { p.Batches[1].Detection.Cell.MidpointDb += 0.01 })
}

func TestCheckPQ(t *testing.T) {
	checkCase(t, "p 0.95", "", func(p *Params) { p.Batches[0].P = 0.95 })
	checkCase(t, "p 0.9499", "p 0.9499 is under 0.95", func(p *Params) { p.Batches[0].P = 0.9499 })
	checkCase(t, "q 0.05", "", func(p *Params) { p.Batches[0].Q = 0.05 })
	checkCase(t, "q 0.0501", "q 0.0501 is over 0.05", func(p *Params) { p.Batches[0].Q = 0.0501 })
}

func TestCheckAnchorPrior(t *testing.T) {
	checkCase(t, "300.0", "", func(p *Params) { p.Batches[0].AnchorGapMs.StopRelay.ThresholdMs = 300.0 })
	checkCase(t, "300.01", "anchorGapMs.stop-relay 300.01 ms is over the prior 300 ms", func(p *Params) { p.Batches[0].AnchorGapMs.StopRelay.ThresholdMs = 300.01 })
	checkCase(t, "clean", "anchorGapMs.clean 300.01", func(p *Params) { p.Batches[1].AnchorGapMs.Clean.ThresholdMs = 300.01 })
}

func TestCheckDDirPrior(t *testing.T) {
	checkCase(t, "at prior", "", func(p *Params) { p.Batches[0].DDirMs["ua-a/relay-1/ua-b"] = 20 })
	checkCase(t, "over prior", "dDirMs ua-a/relay-1/ua-b 20.01 ms is over the prior 20 ms", func(p *Params) { p.Batches[0].DDirMs["ua-a/relay-1/ua-b"] = 20.01 })
	checkCase(t, "derivation", "derivation.dDirPriorMs 20, want dDirPriorMs 100", func(p *Params) { p.Batches[1].Derivation.DDirPriorMs = 20 })
	checkCase(t, "derivation total", "derivation.totalMs 799.5, want the sum of its terms 803", func(p *Params) { p.Batches[0].Derivation.TotalMs = 799.5 })
}

func TestCheckProvenance(t *testing.T) {
	checkCase(t, "class", "(g0a-podman): provenance: q is sample-tolerance, want acceptance-limit", func(p *Params) { p.Batches[0].Provenance[5].Class = "sample-tolerance" })
	checkCase(t, "missing", "(g0b): provenance: kernel has 0 entries", func(p *Params) { p.Batches[1].Provenance = p.Batches[1].Provenance[:len(p.Batches[1].Provenance)-1] })
	checkCase(t, "g0b key in g0a", "(g0a-podman): provenance: kernel needs none", func(p *Params) {
		p.Batches[0].Provenance = append(p.Batches[0].Provenance, Provenance{Key: "kernel", Class: "precondition"})
	})
	checkCase(t, "twice", "provenance: counts.n has 2 entries", func(p *Params) { p.Provenance = append(p.Provenance, p.Provenance[0]) })
}

func TestCheckGridConstants(t *testing.T) {
	checkCase(t, "cell", "grid hann 50 ms cells", func(p *Params) { p.Grid.CellMs = 50 })
	checkCase(t, "subwindow", "and 20 ms subwindows", func(p *Params) { p.Grid.SubMs = 20 })
	checkCase(t, "window", "grid rect", func(p *Params) { p.Grid.Window = "rect" })
	checkCase(t, "span", "coverage.preInjectionSpanCells 20 is not counts.n 10 over cMin 0.6", func(p *Params) { p.Coverage.CMin = 0.6 })
	// A cMin over 1 cannot be met; 10 over 1.5 rounds up to 7.
	checkCase(t, "cMin", "over cMin 1.5", func(p *Params) { p.Coverage.CMin, p.Coverage.PreInjectionSpanCells = 1.5, 7 })
}

func TestCheckToneMarker(t *testing.T) {
	checkCase(t, "frequency", "tone.frequencies", func(p *Params) { p.Tone.Frequencies[2] = 1500 })
	checkCase(t, "phases", "tone.phases 0", func(p *Params) { p.Tone.Phases = 0 })
	checkCase(t, "amplitude", "tone.amplitude 32768", func(p *Params) { p.Tone.Amplitude, p.Marker.Amplitude = 32768, 32768 })
	for name, f := range map[string]func(m *Marker){
		"generator": func(m *Marker) { m.Generator = "other" },
		"samples":   func(m *Marker) { m.Samples = 80 },
		"period":    func(m *Marker) { m.PeriodSamples = 4000 },
		"offset":    func(m *Marker) { m.Offset = 1 },
	} {
		checkCase(t, name, "marker ", func(p *Params) { f(&p.Marker) })
	}
	checkCase(t, "marker amplitude", "marker.amplitude 4096, want tone.amplitude 8192", func(p *Params) { p.Marker.Amplitude = 4096 })
}

// widthLimit sets the first batch's, g0a-podman's, injection width limit
// over n injections.
func widthLimit(p *Params, limit float64, n int) {
	b := &p.Batches[0]
	b.InjectionWidthLimitMs, b.InjectionWidthMs.N = &limit, n
}

func TestCheckInjectionWidthLimit(t *testing.T) {
	checkCase(t, "declared over 5 widths", "", func(p *Params) { widthLimit(p, 8.5, 5) })
	checkCase(t, "not declared", "batch g0a-podman: injectionWidthLimitMs is not the declared 8.5 ms", func(p *Params) { widthLimit(p, 2.5, 100) })
	checkCase(t, "g0b over 2 ms", "batch g0b: injectionWidthLimitMs is not the declared 2 ms", func(p *Params) { p.Batches[1].InjectionWidthLimitMs = new(8.5) })
	checkCase(t, "g0b without", "batch g0b: injectionWidthLimitMs is not the declared 2 ms", func(p *Params) { p.Batches[1].InjectionWidthLimitMs = nil })
	checkCase(t, "sample tolerance", "(g0a-podman): provenance: injectionWidthLimitMs is sample-tolerance, want declared-limit", func(p *Params) {
		i := slices.IndexFunc(p.Batches[0].Provenance, func(pv Provenance) bool { return pv.Key == "injectionWidthLimitMs" })
		p.Batches[0].Provenance[i].Class = "sample-tolerance"
	})
	checkCase(t, "no provenance", "(g0a-podman): provenance: injectionWidthLimitMs has 0 entries", func(p *Params) {
		b := &p.Batches[0]
		b.Provenance = slices.DeleteFunc(b.Provenance, func(pv Provenance) bool { return pv.Key == "injectionWidthLimitMs" })
	})
	checkCase(t, "provenance alone", "(g0a-podman): provenance: injectionWidthLimitMs needs none", func(p *Params) { p.Batches[0].InjectionWidthLimitMs = nil })
	checkCase(t, "width over the declared limit", "(g0a-podman): injectionWidthMs.maxMs 9 ms is over the limit 8.5 ms", func(p *Params) { p.Batches[0].InjectionWidthMs.MaxMs = 9 })
	checkCase(t, "width over limits", "(g0b): injectionWidthMs.maxMs 2.5 ms is over the limit 2 ms", func(p *Params) { p.Batches[1].InjectionWidthMs.MaxMs = 2.5 })
	checkCase(t, "docker declared", "", func(p *Params) { dockerBatch(p) })
	checkCase(t, "docker not declared", "batch g0a-docker: injectionWidthLimitMs is not the declared 8.5 ms", func(p *Params) {
		dockerBatch(p).InjectionWidthLimitMs = new(2.0)
	})
}

func TestCheckBatchPjmedia(t *testing.T) {
	// own gives the g0b batch pjmedia settings of its own, with discard NONE.
	own := func(p *Params) *Pjmedia {
		m := p.Pjmedia
		m.JBDiscard.Value = "PJMEDIA_JB_DISCARD_NONE"
		b := &p.Batches[1]
		b.Pjmedia = &m
		b.Provenance = append(slices.Clone(b.Provenance), Provenance{Key: "pjmedia", Class: "derivation"})
		return &m
	}
	checkCase(t, "own pjmedia", "", func(p *Params) { own(p) })
	checkCase(t, "no provenance", "(g0b): provenance: pjmedia has 0 entries", func(p *Params) {
		own(p)
		p.Batches[1].Provenance = p.Batches[1].Provenance[:len(p.Batches[1].Provenance)-1]
	})
	checkCase(t, "another commit", "(g0b): pjmedia of commit 0123", func(p *Params) { own(p).Commit = "0123" })
}

// dockerBatch adds a g0a-docker batch, a copy of g0a-podman's, and
// returns it.
func dockerBatch(p *Params) *Batch {
	b := p.Batches[0]
	b.Name, b.Environments = "g0a-docker", []string{"g0a-docker"}
	p.Batches = append(p.Batches, b)
	return &p.Batches[len(p.Batches)-1]
}

func TestInjectionWidthLimit(t *testing.T) {
	p, _, err := Load(fixture)
	if err != nil {
		t.Fatal(err)
	}
	for env, want := range map[string]float64{"g0a-podman": 8.5, "g0b": p.Limits.InjectionWidthMs, "lab": p.Limits.InjectionWidthMs} {
		if got, err := p.InjectionWidthLimit(env); err != nil || got != want {
			t.Errorf("InjectionWidthLimit(%s) = %g, %v; want %g", env, got, err, want)
		}
	}
	if _, err := p.InjectionWidthLimit("laptop"); err == nil {
		t.Error("InjectionWidthLimit(laptop): no error")
	}
}
