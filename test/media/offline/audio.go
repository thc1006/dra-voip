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
	"fmt"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/grid"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// heard is what a direction's receiver recorded and how to place it: the
// recording, the stream it played, the sender's and its own play files,
// the recording's anchors and the polls they come from, the jitter buffer
// events, restarts and discards pjsua logged, the recorder disconnect, w0, the recording's
// length, how its clock relates to the main time line, the probe file
// that says so, and why that is void.
type heard struct {
	wav       []int16
	recv      align.Stream
	play, own playfile.Spec
	r         anchors.Result
	reads     []anchors.Read
	jb        []time.Time
	restarts  []time.Time
	discards  int
	lost      pjlog.Line
	disc, w0  time.Time
	length    align.Length
	clk       judge.Clocks
	probes    string
	clockVoid []string
}

// evidence is what a judgment of d's recording rests on: the recording
// and the probes of its clock, if it runs on a VM's.
func (h heard) evidence(d judge.Direction) []string {
	if h.probes == "" {
		return []string{d.To + "-wav"}
	}
	return []string{d.To + "-wav", h.probes}
}

// toWAV bounds t, on the main time line, in h's recording, whose anchors
// are read on the recording's clock.
func (h heard) toWAV(t time.Time) judge.InWAV {
	return judge.ToWAV(h.r, judge.At(t.UnixNano()), h.clk.EpsilonRel, int64(len(h.wav)))
}

// cite adds the probes of h's clock to the evidence of j.
func (h heard) cite(j judge.Judgment) judge.Judgment {
	if h.probes != "" {
		j.Evidence = append(j.Evidence, h.probes)
	}
	return j
}

// audio places h's packets in its recording and judges PASS, the
// receiver's own tone (own) and the crosstalk over the PASS window of
// call, on the main time line; peer indexes the sender's tone. If open
// says which end of the call is not known, nothing holds: a tone that
// should not be there still fails, and so does PASS if the peer's tone
// falls short wherever that end was. A clean call must also match frame
// for frame, and the last marker before its BYE is looked for. Without a
// play file the stream maps to, without anchors or without a PASS window,
// nothing is placed and the three are void. A play file with a mix also
// gives where its third tone came in, if found.
func audio(d judge.Direction, h heard, p oracle.Params, b oracle.Batch, call judge.Interval, open []string, own, peer int, clean bool) (analysis.Direction, []judge.Judgment, *judge.Mix) {
	m := analysis.Direction{Direction: d}
	void := func(reasons ...string) []judge.Judgment {
		var out []judge.Judgment
		for _, k := range []judge.Kind{judge.Pass, judge.OwnFrequency, judge.Crosstalk} {
			out = append(out, judge.Judgment{Direction: d, Kind: k, Result: judge.Void, Reasons: reasons, Evidence: h.evidence(d)})
		}
		return out
	}
	if len(h.clockVoid) > 0 {
		return m, void(h.clockVoid...), nil
	}
	if why := playoutOrder(h); why != nil {
		return m, void(why...), nil
	}
	play, hits, placed, err := place(h, p)
	if err != nil {
		return m, void(judge.ObservationMarkers.Reason("the stream maps to no play file: " + err.Error())), nil
	}
	n := int64(len(h.wav))
	w, ok := judge.PassWindow(h.r, call.From.UnixNano(), call.To.UnixNano(), h.clk.EpsilonRel, n)
	switch {
	case ok:
	case h.r.Void != "":
		return m, void(anchorVoids[h.r.Void].Reason(h.r.Void)), nil
	default:
		return m, void(append(slices.Clone(open), judge.ObservationInput.Reason("the recording has no PASS window of the call"))...), nil
	}
	m.Frames = analysis.Frames(h.recv, placed)

	cells := grid.Plan(n, grid.Span{From: w.From, To: w.To}, excludes(play, hits, placed), p.Grid)
	levels := grid.Measure(h.wav, cells, p.Tone.Frequencies, p.Tone.Amplitude)
	th := grid.Thresholds{CellDb: b.Detection.Cell.MidpointDb, SubDb: b.Detection.Subwindow.MidpointDb}
	res := grid.Pass(grid.Span{From: w.From, To: w.To}, cells, levels, Roles(p, peer), th,
		grid.Coverage{MinCells: p.Counts.MinCells, CMin: p.Coverage.CMin, GMax: int64(p.Coverage.GMaxMs * 8)}, b.P)
	m.Coverage = analysis.CoverageOf(res)
	js := judge.Audio(d, d.To+"-wav", call, res, own, nil)
	reached := reaches(cells, levels, peer, th.CellDb, b.P, slices.Contains(open, noACK))
	if len(open) > 1 {
		// With neither end known, one cell may be all of the call.
		for i, c := range cells {
			reached = reached || c.Participates && levels.Cells[i][peer] >= th.CellDb
		}
	}
	for i := range js {
		if open != nil && (js[i].Result == judge.Holds || js[i].Kind == judge.Pass && reached) {
			js[i].Result, js[i].Reasons = judge.Void, slices.Clone(open)
		}
		js[i] = h.cite(js[i])
	}
	if clean {
		// A marker not located changes no judgment. If it came within the
		// playout tail bound of the disconnect, the jitter buffer may still
		// hold it when the recorder stops; the clean match judges the others.
		if !slices.Contains(open, noBYE) {
			end := analysis.EndMarker(judge.LastMarker(hits, call.To))
			m.EndMarker = &end
		}
		why := judge.ObservationDisconnectLog.Reason("no recorder disconnect to end the clean match at")
		if !h.disc.IsZero() {
			why = ""
			if bad := cleanMismatch(h, placed, p, b); len(bad) > 0 {
				why = judge.DerivationCleanMatch.Reason(fmt.Sprintf("%d packets not held sample for sample, first seq %d", len(bad), h.recv.Pkts[bad[0]].Seq))
			}
		}
		if why != "" {
			js[0].Reasons = append(js[0].Reasons, why)
			if js[0].Result == judge.Holds {
				js[0].Result = judge.Void
			}
		}
	}
	var mix *judge.Mix
	if x := play.Mix; x != nil {
		third := slices.Index(p.Tone.Frequencies[:], x.Freq)
		if got, ok := judge.CheckMix(placed, int64(x.FromSecond)*8000, cells, levels, th, peer, third); ok {
			mix = &got
			m.Mix = analysis.MixOf(got)
		}
	}
	return m, js, mix
}

// reaches reports whether the peer's tone is in at least the fraction p of
// the participating cells from the first to one of them, or, with back,
// from one of them to the last. As in grid.Pass, a smaller fraction falls
// short however few the cells are.
func reaches(cells []grid.Cell, l grid.Levels, peer int, cellDb, p float64, back bool) bool {
	var n, with float64
	for i := range cells {
		if back {
			i = len(cells) - 1 - i
		}
		if !cells[i].Participates {
			continue
		}
		n++
		if l.Cells[i][peer] >= cellDb {
			with++
		}
		if with >= p*n {
			return true
		}
	}
	return false
}

// cleanMismatch returns the packets of a clean call that h's recording
// does not hold sample for sample, as placed. A packet that comes within
// the playout tail bound of the recorder disconnect, on the recording's
// clock, may still sit in the jitter buffer when it stops, so it is not
// checked. One found before the first placed frame is held, and one that the
// full jitter buffer removed is not required.
func cleanMismatch(h heard, placed []align.Placed, p oracle.Params, b oracle.Batch) []int {
	cut := h.disc.Add(-ms(tailMs(b)) - time.Duration(h.clk.EpsilonRel))
	recv := h.recv
	k := slices.IndexFunc(recv.Pkts, func(k align.Pkt) bool { return !k.At.Before(cut) })
	kept := placed
	if k >= 0 {
		recv.Pkts = recv.Pkts[:k]
		kept = slices.DeleteFunc(slices.Clone(placed), func(p align.Placed) bool { return p.Pkt >= k })
	}
	maxDropped := p.BatchPjmedia(b).JBMaxMs.Value / 20
	bad := align.CleanMismatch(recv, kept, h.r, h.jb, 0, int64(len(h.wav)), maxDropped)
	if len(bad) == 0 {
		return nil
	}
	excused := slices.Concat(align.Early(h.wav, h.recv, placed, h.r, h.clk.EpsilonRel),
		align.Skipped(h.recv, placed, bad, h.r, h.clk.EpsilonRel, maxDropped, h.discards))
	return slices.DeleteFunc(bad, func(i int) bool { return slices.Contains(excused, i) })
}

// tailMs is b's playout tail bound: its derivation's total, or the sum
// of the pinned terms while b is not calibrated and the total is 0.
func tailMs(b oracle.Batch) float64 {
	if t := b.Derivation.TotalMs; t > 0 {
		return t
	}
	return b.Derivation.Sum()
}

// media are the pjmedia values of p's batch b, as the judge takes them.
func media(p oracle.Params, b oracle.Batch) judge.Media {
	m := p.BatchPjmedia(b)
	return judge.Media{JBMaxMs: m.JBMaxMs.Value, WSOLADelayMs: m.WSOLADelayMs.Value, FrameMs: m.FrameMs.Value,
		PLCMaxMs: m.PLCMaxMs.Value, BridgePtimeMs: m.BridgePtimeMs.Value}
}

// place places h's packets in its recording, by the sender's play file
// or, for a relay that echoes, the receiver's own, which it returns.
func place(h heard, p oracle.Params) (playfile.Spec, []align.MarkerHit, []align.Placed, error) {
	cm, err := align.MapContent(h.recv, []playfile.Spec{h.play, h.own})
	if err != nil {
		return playfile.Spec{}, nil, nil, err
	}
	m2 := align.Method2{Enabled: p.Method2.Enabled, MinCorr: p.Method2.Correlation, MinGap: p.Method2.SecondPeakGap, MaxResidual: p.Method2.ResidualTol}
	play := h.play
	if cm.SourceUA == h.own.UA {
		play = h.own
	}
	hits := align.LocateMarkers(h.wav, h.recv, cm, play, m2)
	most, upto := anchors.CatchUp(h.r)
	return play, hits, align.PlaceTimed(h.wav, h.recv, cm, hits, play, m2, most, upto), nil
}

// negativeAudio judges the negative window of direction d after the
// injection at inj, whose packets take up to b's d_dir through relay: from
// E_max plus the playout tail, measured from the last packet placed before
// E_max or else derived, to half a second before bye, ns on the main time
// line. It needs K participating cells, and at most Q of them may hold the
// peer's tone, peer. Without the recording, the BYE or the d_dir, or with a
// window past the recording's end, nothing is measured and it is void, and
// so it is when the recording's anchors show it may have stalled around the
// injection, of kind. A stall is the reason even without the d_dir.
func negativeAudio(d judge.Direction, h heard, p oracle.Params, b oracle.Batch, inj judge.Interval, kind runjson.InjectionKind, relay string, bye time.Time, peer int) []judge.Judgment {
	evidence := h.evidence(d)
	void := func(reasons ...string) []judge.Judgment {
		return []judge.Judgment{{Direction: d, Kind: judge.NegativeAudio, Result: judge.Void, Evidence: evidence, Reasons: reasons}}
	}
	if why := unread(d, h, "BYE", bye); why != nil {
		return void(why...)
	}
	gap := b.AnchorGapMs.Clean
	switch kind {
	case "port-block":
		gap = b.AnchorGapMs.PortBlock
	case "stop-relay":
		gap = b.AnchorGapMs.StopRelay
	}
	stall := anchors.Paused(h.r, h.reads, inj.From.UnixNano(), inj.To.Add(ms(tailMs(b))).UnixNano(), h.clk.EpsilonRel, int64(ms(gap.ThresholdMs)))
	if stall.Paused {
		return void(judge.ToleranceAnchorGap.Reason(stall.Why))
	}
	dDir, err := dDirOf(b, d, relay)
	if err != nil {
		return void(judge.ObservationInput.Reason(err.Error()))
	}
	n, eMax := int64(len(h.wav)), inj.To.UnixNano()
	play, hits, placed, err := place(h, p)
	last := judge.LastPacket{Arrival: eMax}
	k := slices.IndexFunc(h.recv.Pkts, func(k align.Pkt) bool { return k.At.After(inj.To) })
	if k < 0 {
		k = len(h.recv.Pkts)
	}
	if k--; k >= 0 {
		last.Arrival = h.recv.Pkts[k].At.UnixNano()
	}
	if i := slices.IndexFunc(placed, func(x align.Placed) bool { return x.Pkt == k && x.Frame == 0 && x.Pos >= 0 }); k >= 0 && i >= 0 {
		last.Placed, last.Lo, last.Hi = true, placed[i].Lo, placed[i].Hi
	}
	tail := judge.NegativeStart(h.r, last, eMax, int64(dDir), n, int64(ms(b.BracketWidthTolMs)), media(p, b), h.clk)
	// A delay of the direction's own over the derived one voids a derived
	// tail: the derivation does not hold here.
	var worst judge.Delay
	var seq uint16 // worst's packet
	for _, x := range placed {
		if x.Frame == 0 && x.Pos >= 0 {
			pkt := judge.LastPacket{Arrival: h.recv.Pkts[x.Pkt].At.UnixNano(), Placed: true, Lo: x.Lo, Hi: x.Hi}
			if d := judge.CheckDelay(h.r, pkt, n, media(p, b), h.clk); d.Least > worst.Least {
				worst, seq = d, h.recv.Pkts[x.Pkt].Seq
			}
		}
	}
	if why := tail.Void(worst, seq); why != nil {
		return void(why...)
	}
	end := h.toWAV(bye.Add(-500 * time.Millisecond)).Lo.Frames
	if end > n {
		return void(judge.ObservationInput.Reason(fmt.Sprintf("%s/out/rec.wav ends at frame %d, before the negative window at %d", d.To, n, end)))
	}
	var ex []grid.Exclude
	if err == nil {
		ex = excludes(play, hits, placed)
	}
	return negativeCells(d, h, p, b, grid.Span{From: tail.Frame, To: end}, ex, judge.Upto(inj.To, bye.Add(-500*time.Millisecond)), peer)
}

// negativeWhole judges the audio of direction d, which has no RTP, as
// negative over its whole recording, which is not aligned; call is
// the connect to the BYE on the main time line.
func negativeWhole(d judge.Direction, h heard, p oracle.Params, b oracle.Batch, call judge.Interval, peer int) []judge.Judgment {
	if len(h.wav) == 0 {
		return []judge.Judgment{{Direction: d, Kind: judge.NegativeAudio, Result: judge.Void, Evidence: h.evidence(d),
			Reasons: []string{judge.ObservationInput.Reason(d.To + "/out/rec.wav: no samples")}}}
	}
	return negativeCells(d, h, p, b, grid.Span{From: 0, To: int64(len(h.wav))}, nil, call, peer)
}

// negativeCells judges the cells of h's recording over frames, less ex,
// against q as d's negative audio over span on the main time line, with
// the injection precondition on their number.
func negativeCells(d judge.Direction, h heard, p oracle.Params, b oracle.Batch, frames grid.Span, ex []grid.Exclude, span judge.Interval, peer int) []judge.Judgment {
	cells := grid.Plan(int64(len(h.wav)), frames, ex, p.Grid)
	levels := grid.Measure(h.wav, cells, p.Tone.Frequencies, p.Tone.Amplitude)
	th := grid.Thresholds{CellDb: b.Detection.Cell.MidpointDb, SubDb: b.Detection.Subwindow.MidpointDb}
	res := grid.Negative(cells, levels, peer, th, b.Q)
	w := judge.NegativeWindow{From: span.From, To: span.To, Cells: res.Participating, WAV: d.To + "-wav"}
	j := judge.Judgment{Direction: d, Kind: judge.NegativeAudio, Result: judge.Holds, Evidence: h.evidence(d), EvidenceFrom: w.From, EvidenceTo: w.To}
	switch {
	case res.OverQ:
		j.Result = judge.Fail
		j.Reasons = []string{judge.Content(judge.NegativeAudio).Reason(fmt.Sprintf("%d of %d participating cells hold the peer's tone, over q %g", res.WithPeer, res.Participating, b.Q))}
	case res.Participating == 0:
		j.Result = judge.Void
		j.Reasons = []string{judge.ObservationNegativeWindowCells.Reason("no participating cell")}
	}
	return []judge.Judgment{h.cite(judge.WindowCells(d, w, p.Counts.K)), j}
}

// unaffected judges the PASS of direction d, which the injection at inj
// leaves alone, from E_max to half a second before bye, the BYE of the
// call it cuts; peer indexes the sender's tone.
func unaffected(d judge.Direction, h heard, p oracle.Params, b oracle.Batch, inj judge.Interval, bye time.Time, peer int) judge.Judgment {
	if why := unread(d, h, "BYE", bye); why != nil {
		return judge.Judgment{Direction: d, Kind: judge.InjectionPreconditions, Result: judge.Void, Evidence: h.evidence(d), Reasons: why}
	}
	n := int64(len(h.wav))
	w, _ := judge.Between(h.toWAV(inj.To), h.toWAV(bye.Add(-500*time.Millisecond)))
	var ex []grid.Exclude
	if play, hits, placed, err := place(h, p); err == nil {
		ex = excludes(play, hits, placed)
	}
	span := grid.Span{From: w.From, To: w.To}
	cells := grid.Plan(n, span, ex, p.Grid)
	levels := grid.Measure(h.wav, cells, p.Tone.Frequencies, p.Tone.Amplitude)
	th := grid.Thresholds{CellDb: b.Detection.Cell.MidpointDb, SubDb: b.Detection.Subwindow.MidpointDb}
	res := grid.Pass(span, cells, levels, Roles(p, peer), th,
		grid.Coverage{MinCells: p.Counts.MinCells, CMin: p.Coverage.CMin, GMax: int64(p.Coverage.GMaxMs * 8)}, b.P)
	return h.cite(judge.Unaffected(d, d.To+"-wav", res))
}

// preSpan is where the cells before the injection at inj of the run of
// in end: in T2, at the start of the relay's pause, which by design
// disturbs the media from then until the stop.
func preSpan(in Input, inj judge.Interval) judge.Interval {
	if in.Item.CaseID != "T2" {
		return inj
	}
	if t, ok := g0a.PauseStarted(in.Dir); ok {
		return judge.Interval{From: t, To: t}
	}
	return inj
}

// preCells judges the cells of direction d's recording before the
// injection at inj of the run of in, from a second after the connect, to
// where preSpan ends them, with PASS's tone conditions for the peer's tone. Without the recording or the connect,
// or with no span there in the recording, it is void.
func preCells(d judge.Direction, h heard, in Input, b oracle.Batch, inj judge.Interval, connect time.Time, peer int) judge.Judgment {
	p, inj := in.Oracle, preSpan(in, inj)
	void := judge.Judgment{Direction: d, Kind: judge.InjectionPreconditions, Result: judge.Void, Evidence: h.evidence(d)}
	if why := unread(d, h, "connect", connect); why != nil {
		void.Reasons = why
		return void
	}
	n := int64(len(h.wav))
	w, ok := judge.Between(h.toWAV(connect.Add(time.Second)), h.toWAV(inj.From))
	if !ok || w.To > n {
		void.Reasons = []string{judge.ObservationInput.Reason(fmt.Sprintf("frames %d to %d of %s/out/rec.wav, %d long, hold no cell before E_min", w.From, w.To, d.To, n))}
		return void
	}
	var ex []grid.Exclude
	if play, hits, placed, err := place(h, p); err == nil {
		ex = excludes(play, hits, placed)
	}
	cells := grid.Plan(n, grid.Span{From: w.From, To: w.To}, ex, p.Grid)
	levels := grid.Measure(h.wav, cells, p.Tone.Frequencies, p.Tone.Amplitude)
	rules := judge.PreRules{Roles: Roles(p, peer), P: b.P, N: p.Counts.N, Span: p.Coverage.PreInjectionSpanCells, GMax: int64(p.Coverage.GMaxMs * 8),
		Thresholds: grid.Thresholds{CellDb: b.Detection.Cell.MidpointDb, SubDb: b.Detection.Subwindow.MidpointDb}}
	return h.cite(judge.PreInjection(d, d.To+"-wav", cells, levels, w.To, rules))
}

// Roles returns the tones PASS looks for: the peer's, and the others absent.
func Roles(p oracle.Params, peer int) grid.Roles {
	r := grid.Roles{Peer: peer}
	for i := range p.Tone.Frequencies {
		if i != peer {
			r.Absent = append(r.Absent, i)
		}
	}
	return r
}

// unread says why h cannot be measured from or up to the call's event at
// t: a void clock, void anchors, no samples, no such event in the
// capture, or a playout that may have stepped back.
func unread(d judge.Direction, h heard, event string, t time.Time) []string {
	switch {
	case len(h.clockVoid) > 0:
		return h.clockVoid
	case h.r.Void != "":
		return []string{anchorVoids[h.r.Void].Reason(h.r.Void)}
	case len(h.wav) == 0:
		return []string{judge.ObservationInput.Reason(d.To + "/out/rec.wav: no samples")}
	case t.IsZero():
		return []string{judge.ObservationInput.Reason("the capture has no " + event)}
	}
	return playoutOrder(h)
}

// playoutOrder says why h's playout may have stepped back, which every
// placement assumes it does not: a packet that came 100 frames or more
// behind content already received, or a jitter buffer restart.
func playoutOrder(h heard) []string {
	if p, ok := align.SteppedBack(h.recv); ok {
		return []string{judge.ObservationPlayoutOrder.Reason(fmt.Sprintf("packet seq %d came 100 frames or more behind content already received", p.Seq))}
	}
	if len(h.restarts) > 0 {
		return []string{judge.ObservationPlayoutOrder.Reason("pjsua restarted the jitter buffer at " + h.restarts[0].UTC().Format(time.RFC3339Nano))}
	}
	return nil
}

// excludes returns the recording spans of play's markers: each located
// marker, spilling when the packet after it was not matched exactly, and
// for a marker not located the frames that carry it, placed or bracketed.
func excludes(play playfile.Spec, hits []align.MarkerHit, placed []align.Placed) []grid.Exclude {
	spill := func(marker int64) bool {
		end := marker + playfile.MarkerSamples
		return !slices.ContainsFunc(placed, func(p align.Placed) bool { return p.Content == end && p.Method == align.Exact })
	}
	var out []grid.Exclude
	for _, h := range hits {
		if h.Pos < 0 {
			continue
		}
		out = append(out, grid.Exclude{Span: grid.Span{From: h.Pos, To: h.Pos + playfile.MarkerSamples}, Spill: spill(h.Content)})
	}
	for sec := range play.Seconds {
		m := playfile.MarkerStart(play, sec)
		if slices.ContainsFunc(hits, func(h align.MarkerHit) bool { return h.Content == m && h.Pos >= 0 }) {
			continue
		}
		for _, p := range placed {
			if p.Content+80 <= m || p.Content >= m+playfile.MarkerSamples {
				continue
			}
			switch {
			case p.Method == align.Bracketed:
				out = append(out, grid.Exclude{Span: grid.Span{From: p.Lo, To: p.Hi + 80}, Bracket: true})
			case p.Pos >= 0:
				out = append(out, grid.Exclude{Span: grid.Span{From: p.Pos, To: p.Pos + 80}, Spill: spill(m)})
			}
		}
	}
	return out
}
