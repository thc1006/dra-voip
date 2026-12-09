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
	"github.com/thc1006/dra-voip/test/media/grid"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// heard is what a direction's receiver recorded and how to place it: the
// recording, the stream it played, the sender's and its own play files,
// the recording's anchors, the jitter buffer events pjsua logged and the
// recorder disconnect.
type heard struct {
	wav       []int16
	recv      align.Stream
	play, own playfile.Spec
	r         anchors.Result
	jb        []time.Time
	disc      time.Time
}

// audio places h's packets in its recording and judges PASS, the
// receiver's own tone (own) and the crosstalk over the PASS window of a
// call that connected at connect and saw its first BYE at bye, ns on the
// main time line; peer indexes the sender's tone. A clean call must
// also match frame for frame. Without a play file the stream maps to, or
// without anchors, nothing is placed and the three are void. A play file
// with a mix also gives where its third tone came in, if found.
func audio(d judge.Direction, h heard, p oracle.Params, b oracle.Batch, connect, bye int64, own, peer int, clean bool) (analysis.Direction, []judge.Judgment, *judge.Mix) {
	m := analysis.Direction{Direction: d}
	void := func(reason string) []judge.Judgment {
		var out []judge.Judgment
		for _, k := range []judge.Kind{judge.Pass, judge.OwnFrequency, judge.Crosstalk} {
			out = append(out, judge.Judgment{Direction: d, Kind: k, Result: judge.Void, Reasons: []string{reason}, Evidence: []string{d.To + "-wav"}})
		}
		return out
	}
	// A relay that echoes plays the receiver its own file.
	cm, err := align.MapContent(h.recv, []playfile.Spec{h.play, h.own})
	if err != nil {
		return m, void(judge.ObservationMarkers.Reason("the stream maps to no play file: " + err.Error())), nil
	}
	n := int64(len(h.wav))
	w, ok := judge.PassWindow(h.r, connect, bye, 0, n)
	if !ok {
		return m, void(anchorVoids[h.r.Void].Reason(h.r.Void)), nil
	}
	m2 := align.Method2{Enabled: p.Method2.Enabled, MinCorr: p.Method2.Correlation, MinGap: p.Method2.SecondPeakGap, MaxResidual: p.Method2.ResidualTol}
	play := h.play
	if cm.SourceUA == h.own.UA {
		play = h.own
	}
	hits := align.LocateMarkers(h.wav, h.recv, cm, play, m2)
	placed := align.Place(h.wav, h.recv, cm, hits, play, m2)
	m.Frames = analysis.Frames(h.recv, placed)

	cells := grid.Plan(n, grid.Span{From: w.From, To: w.To}, excludes(play, hits, placed), p.Grid)
	var absent []int
	for i := range p.Tone.Frequencies {
		if i != peer {
			absent = append(absent, i)
		}
	}
	levels := grid.Measure(h.wav, cells, p.Tone.Frequencies, p.Tone.Amplitude)
	th := grid.Thresholds{CellDb: b.Detection.Cell.MidpointDb, SubDb: b.Detection.Subwindow.MidpointDb}
	res := grid.Pass(grid.Span{From: w.From, To: w.To}, cells, levels, grid.Roles{Peer: peer, Absent: absent}, th,
		grid.Coverage{MinCells: p.Counts.MinCells, CMin: p.Coverage.CMin, GMax: int64(p.Coverage.GMaxMs * 8)}, b.P)
	m.Coverage = analysis.CoverageOf(res)
	js := judge.Audio(d, d.To+"-wav", res, own, nil)
	if clean {
		why := judge.ObservationDisconnectLog.Reason("no recorder disconnect to end the clean match at")
		if !h.disc.IsZero() {
			why = ""
			// A packet that comes within the playout tail bound of the recorder
			// disconnect may still sit in the jitter buffer when it stops.
			cut := h.disc.Add(-ms(b.Derivation.TotalMs))
			recv := h.recv
			k := slices.IndexFunc(recv.Pkts, func(k align.Pkt) bool { return !k.At.Before(cut) })
			kept := placed
			if k >= 0 {
				recv.Pkts = recv.Pkts[:k]
				kept = slices.DeleteFunc(slices.Clone(placed), func(p align.Placed) bool { return p.Pkt >= k })
			}
			if bad := align.CleanMismatch(recv, kept, h.r, h.jb, 0, n, p.Pjmedia.JBMaxMs.Value/20); len(bad) > 0 {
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

// excludes returns the recording spans of play's markers: each located
// marker, spilling when the packet after it was not matched exactly, and
// the brackets of the frames that carry a marker not located.
func excludes(play playfile.Spec, hits []align.MarkerHit, placed []align.Placed) []grid.Exclude {
	var out []grid.Exclude
	for _, h := range hits {
		end := h.Content + playfile.MarkerSamples
		exact := slices.ContainsFunc(placed, func(p align.Placed) bool { return p.Content == end && p.Method == align.Exact })
		out = append(out, grid.Exclude{Span: grid.Span{From: h.Pos, To: h.Pos + playfile.MarkerSamples}, Spill: !exact})
	}
	for sec := range play.Seconds {
		m := playfile.MarkerStart(play, sec)
		if slices.ContainsFunc(hits, func(h align.MarkerHit) bool { return h.Content == m }) {
			continue
		}
		for _, p := range placed {
			if p.Method == align.Bracketed && p.Content+80 > m && p.Content < m+playfile.MarkerSamples {
				out = append(out, grid.Exclude{Span: grid.Span{From: p.Lo, To: p.Hi + 80}, Bracket: true})
			}
		}
	}
	return out
}
