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

package offline

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/grid"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Calibrate measures the calibration run in in.Dir for the batch of its
// environment and writes what it measured to the run's calib.RunFile.
// first is the host state of the batch's first run, nil for that run;
// Calibrate returns the run's own. Nothing it measures or leaves out
// rests on a threshold still to be calibrated; a run that started over
// gate, the batch's start gate, is left out too, and so is a run in which
// a UA logged a lost frame on a direction no injection cut, or in which a
// recording ran a bridge frame past its disconnect with no such frame.
func Calibrate(in Input, first *calib.HostState, gate calib.Gate) (calib.Run, calib.HostState, error) {
	in.Topology = in.Topology.WithAnyRelay(in.NoPick)
	r, call, pts, sight, err := load(in)
	if err = cmp.Or(err, noCapture(pts)); err != nil {
		return calib.Run{}, calib.HostState{}, err
	}
	b, err := in.Oracle.Batch(string(r.Environment))
	if err != nil {
		return calib.Run{}, calib.HostState{}, err
	}
	// G0b reads no load, and its host state is the lab host's bridge
	// netfilter before and after the run.
	var hs [2]g0a.HostState
	var before, after calib.HostState
	if r.Environment == "g0b" {
		if before, after, err = labHostState(r); err != nil {
			return calib.Run{}, calib.HostState{}, err
		}
	} else {
		for i, f := range g0a.HostStateFiles {
			if hs[i], err = g0a.ReadHostStateFile(filepath.Join(in.Dir, f)); err != nil {
				return calib.Run{}, calib.HostState{}, err
			}
		}
		before, after = hostState(hs[0]), hostState(hs[1])
	}
	if in.Oracle.Tone.Phases < 1 {
		return calib.Run{}, calib.HostState{}, fmt.Errorf("oracle tone.phases %d is under 1", in.Oracle.Tone.Phases)
	}
	var seed uint64
	if r.Seed != nil {
		seed = r.Seed.Value
	}
	if first == nil {
		first = &before
	}
	variant := calib.VariantOf(r.CaseID, string(r.Variant))
	run := calib.Run{Environment: string(r.Environment), Variant: variant, ToneAmplitude: in.Oracle.Tone.Amplitude,
		TonePhases: in.Oracle.Tone.Phases, TonePhase: int(seed % uint64(in.Oracle.Tone.Phases)), HostState: before.Netns,
		Load: calib.Load{CPUSomeAvg10: hs[0].Load.SomeAvg10, LoadAvg1: hs[0].Load.Load1}}
	if c := hs[0].Containers; c != nil {
		run.Load.Containers = c.Running
	}
	if m := hs[0].CPUModel; m != "" && len(r.Build.Kernels) > 0 {
		run.Runner = &oracle.Runner{Kernel: r.Build.Kernels[0].Release, CPU: m}
	}

	var reasons []string
	if len(in.NoPick) > 0 {
		reasons = append(reasons, noPick)
	}
	if _, ok := captures(uaHealth(r, sight)); !ok {
		reasons = append(reasons, judge.ObservationCaptureContinuity.Reason("a capture point was not ready, did not stop cleanly, dropped packets or has a gap"))
	}
	var inj *runjson.Injection
	for i, x := range r.Injections {
		if x.Kind == "port-block" || x.Kind == "stop-relay" {
			inj = &r.Injections[i]
		}
	}
	span, known := judge.Interval{}, false
	if inj != nil {
		span, known = at(*inj)
		known = known && inj.Observed
	}
	if slices.Contains([]string{"port-block", "stop-relay", "pause"}, variant) && !known {
		reasons = append(reasons, judge.ObservationInjectionEvent.Reason("no observed port-block or stop-relay with E_min and E_max"))
	}
	cs := calls(r.Directions)
	a, legs := network(in, cs, call.Duration, pts)
	js := a.Judgments
	var mismatched []int
	preCut, leaks := 0.0, 0
	for _, rd := range r.Directions {
		d := judge.Direction{CallID: rd.CallID, From: string(rd.From), To: string(rd.To)}
		c := cs[slices.IndexFunc(cs, func(c judge.Direction) bool { return c.CallID == d.CallID })]
		gc := g0a.Call{Caller: c.From, Callee: c.To, Duration: call.Duration}
		connect, bye := time.Time{}, time.Time{}
		if len(pts) > 0 {
			_, connect, bye, _ = g0a.CallTimes(pts[0].udps, in.Topology, gc)
		}
		_, rjs, h := recording(in.Dir, d, b, bye)
		js = append(js, rjs...)
		var cutAt *judge.Interval
		if known && slices.Contains(Cut(*inj, cs[0]), d) {
			cutAt = &span
		}
		if l := h.lost; cutAt == nil && !l.At.IsZero() {
			reasons = append(reasons, judge.ExecutionUAFrameLoss.Reason(fmt.Sprintf("%s/out/pjsua.log %s: %s", d.To, l.At.Format(time.TimeOnly+".000"), l.Text)))
		} else if cutAt == nil && len(h.jb) > 0 && in.Oracle.BatchPjmedia(b).JBDiscard.Value == "PJMEDIA_JB_DISCARD_NONE" {
			// Without discards an empty buffer logs no lost frame but
			// delays the rest of the call.
			reasons = append(reasons, judge.ExecutionUAFrameLoss.Reason(fmt.Sprintf("%s/out/pjsua.log %s: an empty or prefetching jitter buffer, with discard NONE", d.To, h.jb[0].Format(time.TimeOnly+".000"))))
		}
		relay, _ := in.Topology.Relay(in.Topology.Sets[c.From])
		key := judge.DirKey(d.From, relay.Name, d.To)
		l, ok := legs[d.CallID]
		if !ok {
			run.Directions = append(run.Directions, calib.Direction{Key: key})
			continue
		}
		src, dst := legTo(l.Legs, c, d.To)
		up, _ := legTo(l.Legs, c, d.From)
		pt, sender := sight.point(d.To), sight.point(d.From)
		h.recv, _ = align.PeerStream(sight.legs[pt], src, dst)
		h.clk, h.probes, h.clockVoid = recordingClock(r, d.To)
		reasons = append(reasons, h.clockVoid...)
		reasons = append(reasons, playoutOrder(h)...)
		h.play, _ = g0a.PlaySpec(in.Topology, d.From, gc, seed, g0a.OracleTone(in.Oracle))
		h.own, _ = g0a.PlaySpec(in.Topology, d.To, gc, seed, g0a.OracleTone(in.Oracle))
		from, _ := in.Topology.UA(d.From)
		m, bad := measure(h, in.Oracle, b, variant == "clean", cutAt, connect, bye, from.Tone)
		m.Key = key
		mismatched = append(mismatched, bad...)
		if why := overrun(d, m, h, in.Oracle, b); why != "" {
			reasons = append(reasons, why)
		}
		seen := sight.legs[pt]
		if sender != pt {
			// G0b sees each end of a direction at its VM's tap.
			seen = slices.Concat(sight.legs[sender], seen)
		}
		if tr := judge.DirTransit(key, seen, sender, up, pt, dst); len(tr.Times) > 0 {
			m.TransitMaxMs = calib.Ms(tr.Max)
		}
		if cutAt != nil {
			// The relay's own point, as events reads it.
			if last := lastBefore(sight.of(relay.Name), src, dst, span.To); !last.IsZero() {
				preCut = max(preCut, calib.Ms(span.To.Sub(last)))
			}
			if inj.Kind == "port-block" {
				var past judge.Sight
				if p, ok := sight.hosts[relay.Name]; ok {
					// G0b sees past the block at the relay's tap.
					past = judge.Sight{Point: p, Dst: up}
					seen = slices.Concat(seen, sight.legs[p])
				}
				for _, v := range judge.Delivery(seen, judge.Sight{Point: sender, Dst: up}, past, judge.Sight{Point: pt, Dst: dst}, span) {
					if v.Verdict == judge.Violation {
						leaks++
					}
				}
			}
		}
		if len(h.recv.Pkts) == 0 {
			gap, err := sendErrorGap(filepath.Join(in.Dir, d.From, "out"), connect, bye)
			if err != nil {
				reasons = append(reasons, judge.ObservationInput.Reason(d.From+"/out/"+err.Error()))
			}
			m.SendErrorGapMaxMs = gap
		}
		run.Directions = append(run.Directions, m)
	}
	if known {
		run.Injection = &calib.Injection{PreCutMs: preCut, WidthMs: calib.Ms(span.To.Sub(span.From))}
		if fa := inj.FinishedAt; fa != nil && fa.Accepted {
			run.Injection.FinishedAtMinusEMaxMs = new(calib.Ms(fa.Value.Sub(span.To)))
		}
	}
	// A G0b port block over the batch's width limit leaves the run out, to
	// be run again; in G0a the candidate's check stops on it.
	if known && r.Environment == "g0b" && inj.Kind == "port-block" {
		if limit, _ := in.Oracle.InjectionWidthLimit(string(r.Environment)); run.Injection.WidthMs > limit {
			reasons = append(reasons, judge.LimitInjectionWidth.Reason(fmt.Sprintf("%g ms wide, at most %g ms", run.Injection.WidthMs, limit)))
		}
	}
	if leaks > 0 {
		reasons = append(reasons, judge.Content(judge.NegativeDelivery).Reason(fmt.Sprintf("%d packets passed the block after E_max", leaks)))
	}
	if why := calib.OverLoadGate(gate, run.Load); why != "" {
		reasons = append(reasons, why)
	}
	reasons = append(reasons, calib.Exclusion(js, mismatched, before, after, *first, r.Environment == "g0a-podman")...)
	run.Reasons, run.Included = reasons, len(reasons) == 0
	return run, before, calib.WriteRun(in.Dir, run)
}

// overrun returns why a run is left out when the recording of d, less its
// extra frame, ran a bridge frame or more past its disconnect while d's UA
// logged no lost or empty frame, or "".
func overrun(d judge.Direction, m calib.Direction, h heard, p oracle.Params, b oracle.Batch) string {
	l, frame := m.LengthMinusDisconnectMs, p.BatchPjmedia(b).BridgePtimeMs.Value
	if l == nil || *l < float64(frame) || len(h.jb) > 0 {
		return ""
	}
	return judge.ExecutionRecorderOverrun.Reason(fmt.Sprintf("%s/out/rec.wav runs %g ms past its disconnect, a bridge frame of %d ms or more, and %s/out/pjsua.log has no lost or empty frame",
		d.To, *l+calib.Ms(h.length.Extra), frame, d.To))
}

// measure returns what h, a direction's recording, shows for calibration:
// its length less the disconnect and any extra frame; its anchor gaps, over the whole call if
// clean, or over the range the anchors check if the injection at inj cut
// it; then, with its packets placed, the bracket width, w0 less its
// causal bound, the least jitter buffer delays and, in a clean call, the
// tone levels of the PASS window from connect to bye, or after a cut
// those from E_max to half a second before bye. peer indexes the
// sender's tone. It also returns the packets of a clean call not held
// sample for sample.
func measure(h heard, p oracle.Params, b oracle.Batch, clean bool, inj *judge.Interval, connect, bye time.Time, peer int) (calib.Direction, []int) {
	var m calib.Direction
	if h.length.Void == "" {
		m.LengthMinusDisconnectMs = new(calib.Ms(h.length.MinusDisconnect - h.length.Extra))
	}
	n := int64(len(h.wav))
	if h.r.Void != "" || n == 0 {
		return m, nil
	}
	switch {
	case clean:
		m.AnchorGapMaxMs = calib.Ms(calib.AnchorGapMax(h.r, h.reads, nil))
	case inj != nil:
		span := anchors.Span{Lower: inj.From.UnixNano(), Upper: inj.To.Add(ms(tailMs(b))).UnixNano()}
		m.AnchorGapMaxMs = calib.Ms(calib.AnchorGapMax(h.r, h.reads, &span))
	}
	if len(h.recv.Pkts) == 0 || playoutOrder(h) != nil {
		return m, nil
	}
	play, hits, placed, err := place(h, p)
	if err != nil {
		return m, nil
	}
	m.BracketWidthMaxMs = calib.Ms(calib.BracketWidthMax(placed))
	if cb, ok := align.CausalBound(h.recv, placed, h.w0); ok && !h.w0.IsZero() {
		m.W0MinusBoundMs = new(calib.Ms(cb.W0MinusBound))
	}
	for _, pl := range placed {
		if pl.Frame == 0 && pl.Pos >= 0 {
			last := judge.LastPacket{Arrival: h.recv.Pkts[pl.Pkt].At.UnixNano(), Placed: true, Lo: pl.Lo, Hi: pl.Hi}
			m.DelayLeastMaxMs = max(m.DelayLeastMaxMs, float64(judge.CheckDelay(h.r, last, n, media(p, b), h.clk).Least)/8)
		}
	}
	levels := func(from, to int64) ([]grid.Cell, grid.Levels) {
		cells := grid.Plan(n, grid.Span{From: from, To: to}, excludes(play, hits, placed), p.Grid)
		return cells, grid.Measure(h.wav, cells, p.Tone.Frequencies, p.Tone.Amplitude)
	}
	var bad []int
	if clean {
		if w, ok := judge.PassWindow(h.r, connect.UnixNano(), bye.UnixNano(), h.clk.EpsilonRel, n); ok {
			cells, l := levels(w.From, w.To)
			m.PeerCells, m.Cell, m.Subwindow = calib.PassLevels(cells, l, Roles(p, peer))
		}
		if !h.disc.IsZero() {
			bad = cleanMismatch(h, placed, p, b)
		}
	}
	if inj != nil && !bye.IsZero() {
		eMax := judge.ToWAV(h.r, judge.At(inj.To.UnixNano()), h.clk.EpsilonRel, n).Hi.Frames
		end := judge.ToWAV(h.r, judge.At(bye.Add(-500*time.Millisecond).UnixNano()), h.clk.EpsilonRel, n).Lo.Frames
		if eMax < end && end <= n {
			cells, l := levels(eMax, end)
			m.NegativeCells = calib.NegativeLevels(cells, l, peer, eMax)
		}
	}
	return m, bad
}

// sendErrorGap returns, in ms, the longest time between two of connect,
// the Error sending RTP lines of stdout.log in a UA's out directory and
// bye, or 0 without both ends or such a line.
func sendErrorGap(out string, connect, bye time.Time) (float64, error) {
	if connect.IsZero() || bye.IsZero() {
		return 0, nil
	}
	lines, err := readLog(out, "stdout.log", bye)
	if err != nil {
		return 0, err
	}
	errs, err := pjlog.SendErrors(lines)
	if err != nil || len(errs) == 0 {
		return 0, err
	}
	ends := append(append([]time.Time{connect}, errs...), bye)
	var most time.Duration
	for i := 1; i < len(ends); i++ {
		most = max(most, ends[i].Sub(ends[i-1]))
	}
	return calib.Ms(most), nil
}

// labHostState is the host state of G0b run r before and after it: the
// lab host's bridge netfilter, which run.json records.
func labHostState(r runjson.Run) (before, after calib.HostState, err error) {
	if r.Lab == nil || r.Lab.BridgeNetfilter.After == nil {
		return before, after, fmt.Errorf("run %s has no bridge netfilter reading after the run", r.RunID)
	}
	state := func(b runjson.BridgeNetfilter) calib.HostState {
		s := bridgenf.State{BrNetfilterLoaded: b.BrNetfilterLoaded, NFConntrackBridgeLoaded: b.NfConntrackBridgeLoaded,
			BridgeCtRules: b.BridgeCtRules, Bridges: map[string]bridgenf.Flags{}}
		if g := b.Global; g != nil {
			s.Global = &bridgenf.Flags{IPTables: g.BridgeNfCallIptables, IP6Tables: g.BridgeNfCallIp6tables, ARPTables: g.BridgeNfCallArptables}
		}
		for _, f := range b.Bridges {
			s.Bridges[f.Name] = bridgenf.Flags{IPTables: f.NFCallIptables, IP6Tables: f.NFCallIp6tables, ARPTables: f.NFCallArptables}
		}
		return calib.HostState{Bridge: s}
	}
	return state(r.Lab.BridgeNetfilter.Before), state(*r.Lab.BridgeNetfilter.After), nil
}

// hostState is what a calibration compares of a G0a host state reading.
func hostState(h g0a.HostState) calib.HostState {
	f := h.Bridge
	s := bridgenf.State{BrNetfilterLoaded: h.BrNetfilterLoaded, NFConntrackBridgeLoaded: h.NfConntrackBridgeLoaded,
		Bridges: map[string]bridgenf.Flags{f.Name: {IPTables: f.NFCallIptables, IP6Tables: f.NFCallIp6tables, ARPTables: f.NFCallArptables}}}
	if g := h.Global; g != nil {
		s.Global = &bridgenf.Flags{IPTables: g.BridgeNfCallIptables, IP6Tables: g.BridgeNfCallIp6tables, ARPTables: g.BridgeNfCallArptables}
	}
	return calib.HostState{Bridge: s, Netns: oracle.HostState{CTRules: h.Ruleset.CtRules, NATChain: h.Ruleset.NatChain}}
}
