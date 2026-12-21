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

package sip

import (
	"errors"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/grid"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// Heard is what a scripted UA recorded of its peer: its recv.wav and
// rtp-in.tsv, and the peer's rtp-out.tsv and play file.
type Heard struct {
	WAV     []int16
	In, Out []Packet
	Play    playfile.Spec
}

// Pass judges the recording in the oracle's cells, with the thresholds,
// coverage and P of batch b, over what the peer sent from from to to.
// The recording starts at the first packet of In and the play file at
// the first of Out, so each marker's place follows from the timestamps.
func (h Heard) Pass(from, to time.Time, p oracle.Params, b oracle.Batch) (grid.PassResult, error) {
	peer := slices.Index(p.Tone.Frequencies[:], h.Play.Freq)
	if len(h.In) == 0 || len(h.Out) == 0 || peer < 0 {
		return grid.PassResult{}, errors.New("no packets received or sent, or the play file's tone is not the oracle's")
	}
	first := h.In[0]
	if _, ok := sent(h.Out)[packetID{first.SSRC, first.Seq, first.TS}]; !ok {
		return grid.PassResult{}, errors.New("the first packet received is not one the peer sent")
	}
	// Play file sample i is recording sample i-off.
	off := int64(h.In[0].TS - h.Out[0].TS)
	at := func(t time.Time) int64 {
		i := slices.IndexFunc(h.Out, func(o Packet) bool { return !o.At.Before(t) })
		if i < 0 {
			// The end of the last packet sent, 160 samples long.
			return int64(h.Out[len(h.Out)-1].TS-h.Out[0].TS) + 160 - off
		}
		return int64(h.Out[i].TS-h.Out[0].TS) - off
	}
	w := grid.Span{From: at(from), To: at(to)}
	// Packets lost at either end of the recording are silence, as they
	// are in between.
	head := max(-w.From, 0)
	off, w = off-head, grid.Span{From: w.From + head, To: w.To + head}
	wav := slices.Concat(make([]int16, head), h.WAV)
	wav = append(wav, make([]int16, max(w.To-int64(len(wav)), 0))...)
	var ex []grid.Exclude
	for sec := range h.Play.Seconds {
		m := playfile.MarkerStart(h.Play, sec) - off
		ex = append(ex, grid.Exclude{Span: grid.Span{From: m, To: m + playfile.MarkerSamples}})
	}
	cells := grid.Plan(int64(len(wav)), w, ex, p.Grid)
	l := grid.Measure(wav, cells, p.Tone.Frequencies, p.Tone.Amplitude)
	th := grid.Thresholds{CellDb: b.Detection.Cell.MidpointDb, SubDb: b.Detection.Subwindow.MidpointDb}
	c := grid.Coverage{MinCells: p.Counts.MinCells, CMin: p.Coverage.CMin, GMax: int64(p.Coverage.GMaxMs * 8)}
	return grid.Pass(w, cells, l, offline.Roles(p, peer), th, c, b.P), nil
}
