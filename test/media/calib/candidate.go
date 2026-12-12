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

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

// Candidate returns p with b, which Compose filled from runs of the suite
// with ID suite, in place of the batch of its name, completed from the
// same runs: the derived tail from b's pinned pjmedia values, Q over each
// negative window from D_dir and the tail on, the pre-cut and Error
// sending RTP tolerances, with the runs each came from, the injection
// distributions, the load and, for docker, the runners. stops say why
// it may not be written: a clean run's least jitter buffer delay over
// the derived one, Q over 5% or no negative window, an injection, a
// G0a stop-relay FinishedAt, a direction without RTP or a docker runner
// that no included run measured, and what Check finds.
func Candidate(p oracle.Params, b oracle.Batch, suite string, runs []Run) (oracle.Params, []string) {
	m, d := p.BatchPjmedia(b), b.Derivation
	d.JBMaxMs, d.WSOLADelayMs, d.FrameMs = float64(m.JBMaxMs.Value), float64(m.WSOLADelayMs.Value), float64(m.FrameMs.Value)
	d.PLCMs, d.BridgeMs = float64(m.PLCMaxMs.Value), float64(m.BridgePtimeMs.Value)
	d.DDirPriorMs, d.W0CausalHiMs = b.DDirPriorMs, b.W0CausalMs.Hi
	if b.EpsilonRelMs != nil {
		d.EpsilonRelMs = *b.EpsilonRelMs
	}
	d.TotalMs = d.Sum()
	b.Derivation = d
	jb := d.JBMaxMs + d.WSOLADelayMs + d.FrameMs
	// After D_dir the window starts the PLC, a bridge period and 1 ms on.
	tail := jb + d.PLCMs + d.BridgeMs + 1

	var stops []string
	var negative []Share
	var finished []float64
	widths := map[string][]float64{}
	var sendErr float64
	noRTP := false
	preCut := map[string]float64{}
	from := counts{}
	load := oracle.HostLoad{CPUSomeAvg10: noRange(), LoadAvg1: noRange(), Containers: noRange()}
	var runners []oracle.Runner
	for _, r := range included(b, runs) {
		var used []string
		for _, dir := range r.Directions {
			if r.Variant == "clean" && dir.DelayLeastMaxMs > jb {
				stops = append(stops, fmt.Sprintf("clean run of %s: least jitter buffer delay %g ms is over the derived %g ms", dir.Key, dir.DelayLeastMaxMs, jb))
			}
			s := Share{}
			for _, c := range dir.NegativeCells {
				if c.FromMs >= b.DDirMs[dir.Key]+tail {
					s.Cells++
					if 10*math.Log10(c.Level) >= b.Detection.Cell.MidpointDb {
						s.Hits++
					}
				}
			}
			if s.Cells > 0 {
				negative = append(negative, s)
				used = append(used, "q")
			}
			if dir.SendErrorGapMaxMs > 0 {
				noRTP = true
				sendErr = max(sendErr, dir.SendErrorGapMaxMs-Ms(judge.SendErrorPeriod))
				used = append(used, "sendErrorTolMs")
			}
		}
		if in := r.Injection; in != nil {
			preCut[r.Variant] = max(preCut[r.Variant], in.PreCutMs)
			used = appendIf(used, in.PreCutMs > 0 && (r.Variant == "port-block" || r.Variant == "stop-relay"), "preCutTolMs")
			widths[r.Variant] = append(widths[r.Variant], in.WidthMs)
			if in.FinishedAtMinusEMaxMs != nil {
				finished = append(finished, *in.FinishedAtMinusEMaxMs)
			}
		}
		grow(&load.CPUSomeAvg10, r.Load.CPUSomeAvg10)
		grow(&load.LoadAvg1, r.Load.LoadAvg1)
		grow(&load.Containers, float64(r.Load.Containers))
		if r.Runner != nil && !slices.Contains(runners, *r.Runner) {
			runners = append(runners, *r.Runner)
		}
		from.add(r.Variant, used)
	}
	// GitHub gives each docker job a runner of its own.
	if slices.Contains(b.Environments, "g0a-docker") {
		if len(runners) == 0 {
			stops = append(stops, "g0a-docker runs: none included recorded its runner")
		}
		b.Runners = runners
	}
	for _, v := range []string{"port-block", "stop-relay"} {
		if _, ok := preCut[v]; !ok {
			stops = append(stops, v+" runs: none included measured the injection")
		}
	}
	// G0b's relay is no container, so it has no FinishedAt (design 8.1).
	if _, ok := preCut["stop-relay"]; ok && len(finished) == 0 && !slices.Contains(b.Environments, "g0b") {
		stops = append(stops, "stop-relay runs: none included measured FinishedAt")
	}
	if !noRTP {
		stops = append(stops, "no direction without RTP in an included run, so no Error sending RTP tolerance")
	}
	q, ok := Q(negative)
	if !ok {
		stops = append(stops, fmt.Sprintf("q %g: the worst negative share plus 2 points is over 5%%, or no negative window has a cell", q))
	}
	b.Q = q
	margin := map[string]string{"q": fmt.Sprintf("%g percentage points", 100*shareMargin)}
	b.PreCutTolMs.PortBlock, _ = captureRes.upper(preCut["port-block"])
	b.PreCutTolMs.StopRelay, margin["preCutTolMs"] = captureRes.upper(preCut["stop-relay"])
	b.SendErrorTolMs, margin["sendErrorTolMs"] = logRes.upper(sendErr)
	b.Provenance = withMargins(sourced(b.Provenance, suite, from, ""), margin)
	b.InjectionWidthMs, b.FinishedAtMinusEMaxMs = distribution(widths["port-block"]), distribution(finished)
	// A docker batch's declared limit rests on podman's widths, so its
	// provenance also gives every width this batch measured.
	if i := slices.IndexFunc(b.Provenance, func(p oracle.Provenance) bool { return p.Key == "injectionWidthLimitMs" }); i >= 0 && slices.Contains(b.Environments, "g0a-docker") {
		var s []string
		for _, v := range slices.Sorted(maps.Keys(widths)) {
			d := distribution(widths[v])
			s = append(s, fmt.Sprintf("%s %g to %g ms (n %d)", v, d.MinMs, d.MaxMs, d.N))
		}
		b.Provenance[i].Data += fmt.Sprintf("; suite %s measured %s", suite, strings.Join(s, ", "))
	}
	// The runs left out for their width are named in the limit's provenance.
	var wide []string
	for _, r := range runs {
		if slices.Contains(b.Environments, r.Environment) && r.Injection != nil &&
			slices.ContainsFunc(r.Reasons, func(s string) bool { return judge.KeyOf(s) == judge.LimitInjectionWidth }) {
			wide = append(wide, fmt.Sprintf("%g", r.Injection.WidthMs))
		}
	}
	if i := slices.IndexFunc(b.Provenance, func(p oracle.Provenance) bool { return p.Key == "injectionWidthLimitMs" }); i >= 0 && len(wide) > 0 {
		b.Provenance[i].Data += fmt.Sprintf("; suite %s left out runs over the limit that were %s ms wide", suite, strings.Join(wide, ", "))
	}
	b.Load = load

	i := slices.IndexFunc(p.Batches, func(o oracle.Batch) bool { return o.Name == b.Name })
	if i < 0 {
		return p, append(stops, "no batch named "+b.Name)
	}
	p.Batches = slices.Clone(p.Batches)
	p.Batches[i] = b
	return p, append(stops, p.Check()...)
}

func noRange() oracle.Interval { return oracle.Interval{Lo: math.Inf(1), Hi: math.Inf(-1)} }

func grow(v *oracle.Interval, x float64) { v.Lo, v.Hi = min(v.Lo, x), max(v.Hi, x) }

func distribution(ms []float64) oracle.Distribution {
	if len(ms) == 0 {
		return oracle.Distribution{}
	}
	s := slices.Clone(ms)
	slices.Sort(s)
	n := len(s)
	return oracle.Distribution{N: n, MinMs: s[0], MedianMs: (s[(n-1)/2] + s[n/2]) / 2, MaxMs: s[n-1]}
}
