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

package judge_test

import (
	"testing"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/grid"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
)

// mixLead is the silence before B's play file in A's recording.
const mixLead = 400

// mixed returns A's recording of B's 4a file, ten seconds of 1031 Hz with
// 1523 Hz mixed in from second 5, its cells and their levels. With
// replaced, B's file is 1523 Hz alone.
func mixed(replaced bool) ([]grid.Cell, grid.Levels) {
	spec := playfile.Spec{UA: "ua-b", Freq: tone.Frequencies[1], Amplitude: 8192, Seconds: 10,
		Mix: &playfile.Mix{Freq: tone.Frequencies[2], FromSecond: 5}}
	if replaced {
		spec.Freq, spec.Mix = tone.Frequencies[2], nil
	}
	return cellLevels(playfile.Reference(playfile.Build(spec)))
}

// cellLevels returns the cells and levels of play as A records it, after
// mixLead samples of silence, with the markers left out.
func cellLevels(play []int16) ([]grid.Cell, grid.Levels) {
	wav := append(make([]int16, mixLead), play...)
	var ex []grid.Exclude
	for s := range 10 {
		ex = append(ex, grid.Exclude{Span: grid.Span{From: mixLead + int64(s)*8000, To: mixLead + int64(s)*8000 + 160}})
	}
	g := oracle.Grid{Window: "hann", CellMs: 100, SubMs: 40, SpillMs: 85}
	cells := grid.Plan(int64(len(wav)), grid.Span{From: 0, To: int64(len(wav))}, ex, g)
	return cells, grid.Measure(wav, cells, tone.Frequencies, 8192)
}

// placedAt places the frame at content 40000, second 5, from lo to hi.
func placedAt(lo, hi int64) []align.Placed {
	m := align.Exact
	if lo != hi {
		m = align.Bracketed
	}
	return []align.Placed{
		{Pkt: 249, Frame: 1, Content: 39920, Method: align.Exact, Pos: lo - 80, Lo: lo - 80, Hi: lo - 80},
		{Pkt: 250, Frame: 0, Content: 40000, Method: m, Pos: lo, Lo: lo, Hi: hi},
	}
}

var mixThr = grid.Thresholds{CellDb: -27, SubDb: -25}

func TestMix(t *testing.T) {
	cells, l := mixed(false)
	m, ok := judge.CheckMix(placedAt(mixLead+40000, mixLead+40000), 40000, cells, l, mixThr, 1, 2)
	if !ok || !m.NoneBefore || !m.After || !m.PeerBefore || !m.PeerAfter || !m.Holds() {
		t.Errorf("mix %+v, want all three to hold", m)
	}
	if m.Lo != mixLead+40000 || m.Hi != mixLead+40000 {
		t.Errorf("switch at %d to %d, want %d to %d", m.Lo, m.Hi, mixLead+40000, mixLead+40000)
	}
}

// Placed 250 ms late, the switch leaves 1523 Hz in cells taken as before
// it.
func TestMixLate(t *testing.T) {
	cells, l := mixed(false)
	m, ok := judge.CheckMix(placedAt(mixLead+42000, mixLead+42000), 40000, cells, l, mixThr, 1, 2)
	if !ok || m.NoneBefore || m.Holds() {
		t.Errorf("mix %+v %v, want it checked and 1523 Hz before the switch", m, ok)
	}
}

// A bracket around the switch leaves its cells out of both sides.
func TestMixBracket(t *testing.T) {
	cells, l := mixed(false)
	m, ok := judge.CheckMix(placedAt(mixLead+39600, mixLead+40800), 40000, cells, l, mixThr, 1, 2)
	if !ok || !m.Holds() || m.Lo != mixLead+39600 || m.Hi != mixLead+40800 {
		t.Errorf("mix %+v, want it to hold from %d to %d", m, mixLead+39600, mixLead+40800)
	}
}

// B's file replaced by 1523 Hz alone is not a mix.
func TestMixReplaced(t *testing.T) {
	cells, l := mixed(true)
	m, ok := judge.CheckMix(placedAt(mixLead+40000, mixLead+40000), 40000, cells, l, mixThr, 1, 2)
	if !ok || m.NoneBefore || m.PeerBefore || m.PeerAfter || !m.After || m.Holds() {
		t.Errorf("mix %+v %v, want it checked, 1523 Hz throughout and no 1031 Hz", m, ok)
	}
}

func TestMixUnplaced(t *testing.T) {
	cells, l := mixed(false)
	ps := placedAt(mixLead+40000, mixLead+40000)
	ps[1].Method, ps[1].Pos, ps[1].Lo, ps[1].Hi = align.Unplaced, -1, -1, -1
	if _, ok := judge.CheckMix(ps, 40000, cells, l, mixThr, 1, 2); ok {
		t.Error("CheckMix ok for a switch not in the recording, want false")
	}
}

// B's file turns to 1523 Hz alone at second 5: the third tone comes in,
// but replaces B's.
func TestMixSwitched(t *testing.T) {
	b := playfile.Reference(playfile.Build(playfile.Spec{UA: "ua-b", Freq: tone.Frequencies[1], Amplitude: 8192, Seconds: 10}))
	c := playfile.Reference(playfile.Build(playfile.Spec{UA: "ua-b", Freq: tone.Frequencies[2], Amplitude: 8192, Seconds: 10}))
	cells, l := cellLevels(append(b[:40000], c[40000:]...))
	m, ok := judge.CheckMix(placedAt(mixLead+40000, mixLead+40000), 40000, cells, l, mixThr, 1, 2)
	if !ok || !m.NoneBefore || !m.After || !m.PeerBefore || m.PeerAfter || m.Holds() {
		t.Errorf("mix %+v %v, want it checked and no 1031 Hz after the switch", m, ok)
	}
}

// Only cells wholly on one side of the bracket count, and a level at the
// threshold is present, in a cell or a subwindow before.
func TestMixCells(t *testing.T) {
	cell := func(from int64) grid.Cell {
		return grid.Cell{Span: grid.Span{From: from, To: from + 800}, Participates: true}
	}
	cells := []grid.Cell{cell(0), cell(800), cell(1600), cell(2400), cell(3200)}
	at := func(peer, mixed float64) [4]float64 { return [4]float64{-90, peer, mixed, -90} }
	l := grid.Levels{Cells: [][4]float64{at(0, -90), at(0, 0), at(0, 0), at(0, 0), at(0, -90)}, Subs: make([][][4]float64, 5)}
	// The bracket from 1000 to 3000 straddles cells 1 and 3.
	m, _ := judge.CheckMix(placedAt(1000, 3000), 40000, cells, l, mixThr, 1, 2)
	if !m.NoneBefore || m.After {
		t.Errorf("mix %+v, want straddling cells on neither side", m)
	}
	cells[0].Subs = []grid.Span{{From: 0, To: 320}}
	l.Subs[0] = [][4]float64{at(0, mixThr.SubDb)}
	if m, _ := judge.CheckMix(placedAt(1000, 3000), 40000, cells, l, mixThr, 1, 2); m.NoneBefore {
		t.Errorf("mix %+v, want the tone at the threshold in a subwindow before", m)
	}
	l.Subs[0] = nil
	cells[0].Subs = nil
	l.Cells[0][2] = mixThr.CellDb
	if m, _ := judge.CheckMix(placedAt(1000, 3000), 40000, cells, l, mixThr, 1, 2); m.NoneBefore {
		t.Errorf("mix %+v, want the tone at the threshold present before", m)
	}
}
