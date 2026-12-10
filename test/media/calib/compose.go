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
	"maps"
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

// anchorVariants have anchor gap thresholds: clean calls and injections.
var anchorVariants = []string{"clean", "port-block", "stop-relay"}

// Reference ranges of the quantities with no prior limit, in ms: a stop
// for a look when an extreme is over three times an end.
var (
	w0CausalRef = oracle.Interval{Lo: -1.3, Hi: 17.1}
	lengthRef   = oracle.Interval{Lo: -3.0, Hi: 1.0}
)

// Compose returns batch b with what its included calibration runs, of
// the suite with ID suite, measured: D_dir and the bracket width tolerance
// (of clean and M20 runs only), the w0 and recording length intervals,
// the anchor gap thresholds, the detection thresholds and P. Their
// provenance names the suite and the runs whose measures each came from. Runs of other environments are not b's.
// stops say why no candidate may be written: runs with another tone, an
// interval no run measured or with an extreme over three times its
// reference range, no clean run or P under 95%.
func Compose(b oracle.Batch, suite string, runs []Run) (oracle.Batch, []string) {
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
	from := counts{}
	var bracket float64
	for _, r := range in {
		if r.ToneAmplitude != in[0].ToneAmplitude || r.TonePhases != in[0].TonePhases {
			stops = append(stops, fmt.Sprintf("tone amplitude %d and %d phases, but %d and %d in the first run",
				r.ToneAmplitude, r.TonePhases, in[0].ToneAmplitude, in[0].TonePhases))
		}
		var used []string
		if r.Variant == "clean" {
			clean = append(clean, r)
			used = append(used, cleanKeys...)
		}
		for _, d := range r.Directions {
			if slices.Contains(dDirVariants, r.Variant) {
				transit[d.Key] = max(transit[d.Key], d.TransitMaxMs)
				bracket = max(bracket, d.BracketWidthMaxMs)
				// A direction without RTP, as of a wrong advertised IP,
				// measured neither; a bracket width of 0 is a measure.
				if d.TransitMaxMs > 0 {
					used = append(used, "dDirMs", "bracketWidthTolMs")
				}
			}
			if v := d.W0MinusBoundMs; v != nil {
				grow(&w0, *v)
				used = append(used, "w0CausalMs")
			}
			if v := d.LengthMinusDisconnectMs; v != nil {
				grow(&length, *v)
				used = append(used, "recordingLengthMs")
			}
			gaps[r.Variant] = max(gaps[r.Variant], d.AnchorGapMaxMs)
			used = appendIf(used, d.AnchorGapMaxMs > 0 && slices.Contains(anchorVariants, r.Variant), "anchorGapMs")
		}
		from.add(r.Variant, used)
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
	b.Provenance = sourced(b.Provenance, suite, from, phases(clean))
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
	return oracle.AnchorGaps{Clean: gap(anchorVariants[0]), PortBlock: gap(anchorVariants[1]), StopRelay: gap(anchorVariants[2])}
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

// counts are, for each provenance key, how many runs of each variant
// its value was computed from.
type counts map[string]map[string]int

// add counts a run of variant once for each of keys.
func (c counts) add(variant string, keys []string) {
	slices.Sort(keys)
	for _, k := range slices.Compact(keys) {
		if c[k] == nil {
			c[k] = map[string]int{}
		}
		c[k][variant]++
	}
}

func appendIf(keys []string, ok bool, key string) []string {
	if ok {
		return append(keys, key)
	}
	return keys
}

// cleanKeys are the keys clean runs set, whose data names their phases.
var cleanKeys = []string{"detection.cell", "detection.subwindow", "p"}

// sourced returns ps with the data of each key in from: the suite and
// how many runs of each variant its value came from, and for cleanKeys
// the tone phases of phased.
func sourced(ps []oracle.Provenance, suite string, from counts, phased string) []oracle.Provenance {
	ps = slices.Clone(ps)
	for i, p := range ps {
		n, ok := from[p.Key]
		if !ok {
			continue
		}
		var s []string
		for _, v := range slices.Sorted(maps.Keys(n)) {
			s = append(s, fmt.Sprintf("%d %s", n[v], v))
		}
		ps[i].Data = fmt.Sprintf("suite %s, runs: %s", suite, strings.Join(s, ", "))
		if slices.Contains(cleanKeys, p.Key) {
			ps[i].Data += phased
		}
	}
	return ps
}

// phases names the tone phases clean runs played.
func phases(clean []Run) string {
	var ph []int
	for _, r := range clean {
		ph = append(ph, r.TonePhase)
	}
	slices.Sort(ph)
	ph = slices.Compact(ph)
	if len(ph) == 1 {
		return fmt.Sprintf(", all at tone phase %d of %d", ph[0], clean[0].TonePhases)
	}
	return fmt.Sprintf(", at tone phases %s of %d", strings.Trim(fmt.Sprint(ph), "[]"), clean[0].TonePhases)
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
