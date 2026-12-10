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

package calib

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/oracle"
)

// The resolutions added to a limit: a capture time, a log time and a sample.
const (
	captureRes = time.Microsecond
	logRes     = time.Millisecond
	sampleRes  = time.Second / 8000
)

// dDirVariants are the runs D_dir and the bracket width tolerance come
// from: clean calls and M20's variants. T2's paused runs check the tail.
var dDirVariants = []string{"clean", "port-block", "stop-relay", "wrong-advertised-ip"}

// Reference ranges of the quantities with no prior limit, in ms: a stop
// for a look when an extreme is over three times an end.
var (
	w0CausalRef = oracle.Interval{Lo: -1.3, Hi: 17.1}
	lengthRef   = oracle.Interval{Lo: -3.0, Hi: 1.0}
)

// Compose returns batch b with what its included calibration runs
// measured: D_dir and the bracket width tolerance (of clean and M20 runs
// only), the w0 and recording length intervals, the anchor gap
// thresholds, the detection thresholds and P, whose provenance names the
// tone phases the clean runs played. Runs of other environments
// are not b's. stops say why no candidate may be written: runs with
// another tone, an interval no run measured or with an extreme over three
// times its reference range, no clean run or P under 95%.
func Compose(b oracle.Batch, runs []Run) (oracle.Batch, []string) {
	var clean []Run
	in := included(b, runs)
	if len(in) == 0 {
		return b, []string{"no included run"}
	}
	var stops []string
	b.HostState = in[0].HostState
	b.DDirMs = map[string]float64{}
	transit := map[string]float64{}
	w0, length, gaps := noRange(), noRange(), map[string]float64{}
	var bracket float64
	for _, r := range in {
		if r.ToneAmplitude != in[0].ToneAmplitude || r.TonePhases != in[0].TonePhases {
			stops = append(stops, fmt.Sprintf("tone amplitude %d and %d phases, but %d and %d in the first run",
				r.ToneAmplitude, r.TonePhases, in[0].ToneAmplitude, in[0].TonePhases))
		}
		if r.Variant == "clean" {
			clean = append(clean, r)
		}
		for _, d := range r.Directions {
			if slices.Contains(dDirVariants, r.Variant) {
				transit[d.Key] = max(transit[d.Key], d.TransitMaxMs)
				bracket = max(bracket, d.BracketWidthMaxMs)
			}
			if v := d.W0MinusBoundMs; v != nil {
				grow(&w0, *v)
			}
			if v := d.LengthMinusDisconnectMs; v != nil {
				grow(&length, *v)
			}
			gaps[r.Variant] = max(gaps[r.Variant], d.AnchorGapMaxMs)
		}
	}
	for k, v := range transit {
		b.DDirMs[k] = Ms(UpperLimit(dur(v), captureRes))
	}
	var why []string
	b.W0CausalMs, why = accepted("w0 less the causal bound", w0, w0CausalRef)
	stops = append(stops, why...)
	b.RecordingLengthMs, why = accepted("recording length less the disconnect", length, lengthRef)
	stops = append(stops, why...)
	b.BracketWidthTolMs = Ms(UpperLimit(dur(bracket), sampleRes))
	b.AnchorGapMs = anchorGaps(in, gaps)
	if len(clean) == 0 {
		return b, append(stops, "clean runs: none included, so no detection threshold or P")
	}
	b.Detection = detection(clean)
	b.Provenance = phased(b.Provenance, clean)
	p, ok := P(shares(clean, b.Detection.Cell.MidpointDb))
	if !ok {
		stops = append(stops, fmt.Sprintf("p %g: the worst clean share less 2 points is under 95%%", p))
	}
	b.P = p
	return b, stops
}

// included returns the runs of b's environments that b uses.
func included(b oracle.Batch, runs []Run) []Run {
	var out []Run
	for _, r := range runs {
		if r.Included && slices.Contains(b.Environments, r.Environment) {
			out = append(out, r)
		}
	}
	return out
}

func dur(ms float64) time.Duration { return time.Duration(math.Round(ms * float64(time.Millisecond))) }

func widen(v oracle.Interval, res time.Duration) oracle.Interval {
	lo, hi := Widen(dur(v.Lo), dur(v.Hi), res)
	return oracle.Interval{Lo: Ms(lo), Hi: Ms(hi)}
}

// accepted widens v, the extremes measured, by half its width and a log
// time's 1 ms. It says why not when nothing was measured or v reaches past
// three times an end of ref.
func accepted(name string, v, ref oracle.Interval) (oracle.Interval, []string) {
	if math.IsInf(v.Lo, 1) {
		return oracle.Interval{}, []string{name + ": not measured in any run"}
	}
	if v.Lo < 3*ref.Lo || v.Hi > 3*ref.Hi {
		return widen(v, logRes), []string{fmt.Sprintf("%s from %g to %g ms is beyond three times the reference range %g to %g ms", name, v.Lo, v.Hi, ref.Lo, ref.Hi)}
	}
	return widen(v, logRes), nil
}

// anchorGaps sets the clean threshold 5 ms over the clean runs' largest
// gap, and each injection's 5 ms over its own or the clean one, whichever
// is larger, with how many of its runs the clean threshold would void.
func anchorGaps(runs []Run, most map[string]float64) oracle.AnchorGaps {
	clean := most["clean"] + 5
	gap := func(variant string) oracle.AnchorGap {
		g := oracle.AnchorGap{ThresholdMs: max(clean, most[variant]+5), MaxMs: most[variant]}
		for _, r := range runs {
			if r.Variant == variant && slices.ContainsFunc(r.Directions, func(d Direction) bool { return d.AnchorGapMaxMs > clean }) {
				g.CleanOnlyVoids++
			}
		}
		return g
	}
	return oracle.AnchorGaps{Clean: gap("clean"), PortBlock: gap("port-block"), StopRelay: gap("stop-relay")}
}

// detection returns the cell and subwindow thresholds of the clean runs.
func detection(clean []Run) oracle.Detection {
	var cell, sub [2][]float64
	for _, r := range clean {
		for _, d := range r.Directions {
			cell[0], cell[1] = append(cell[0], d.Cell.PresentMin, d.Cell.PresentMax), append(cell[1], d.Cell.AbsentMin, d.Cell.AbsentMax)
			sub[0], sub[1] = append(sub[0], d.Subwindow.PresentMin, d.Subwindow.PresentMax), append(sub[1], d.Subwindow.AbsentMin, d.Subwindow.AbsentMax)
		}
	}
	threshold := func(v [2][]float64) oracle.Threshold {
		d := Detect(v[0], v[1])
		return oracle.Threshold{PresentMin: d.PresentMin, AbsentMax: d.AbsentMax, MidpointDb: d.MidDB,
			MarginLowDb: d.MarginDB, MarginHighDb: d.MarginDB, GapDb: d.GapDB}
	}
	return oracle.Detection{Cell: threshold(cell), Subwindow: threshold(sub)}
}

// phased returns ps with the data of the detection thresholds and P,
// which clean runs set, naming the tone phases those runs played.
func phased(ps []oracle.Provenance, clean []Run) []oracle.Provenance {
	var phases []int
	for _, r := range clean {
		phases = append(phases, r.TonePhase)
	}
	slices.Sort(phases)
	phases = slices.Compact(phases)
	data := fmt.Sprintf("%d clean runs, all at tone phase %d of %d", len(clean), phases[0], clean[0].TonePhases)
	if len(phases) > 1 {
		data = fmt.Sprintf("%d clean runs at tone phases %s of %d", len(clean), strings.Trim(fmt.Sprint(phases), "[]"), clean[0].TonePhases)
	}
	ps = slices.Clone(ps)
	for i, p := range ps {
		if p.Key == "detection.cell" || p.Key == "detection.subwindow" || p.Key == "p" {
			ps[i].Data = data
		}
	}
	return ps
}

// shares counts, per clean direction, the participating cells whose peer
// level reaches the cell threshold of midDb.
func shares(clean []Run, midDb float64) []Share {
	var out []Share
	for _, r := range clean {
		for _, d := range r.Directions {
			s := Share{Cells: len(d.PeerCells)}
			for _, p := range d.PeerCells {
				if 10*math.Log10(p) >= midDb {
					s.Hits++
				}
			}
			out = append(out, s)
		}
	}
	return out
}
