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

package calib_test

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/grid"
)

// cleanDirection has two participating cells and one that is not, whose
// subwindow still counts. Index 1 is the peer's tone.
func cleanDirection() ([]grid.Cell, grid.Levels) {
	cells := []grid.Cell{
		{Participates: true, Subs: []grid.Span{{}}},
		{Participates: true},
		{Subs: []grid.Span{{}}},
	}
	l := grid.Levels{
		Cells: [][4]float64{{-60, -3, -70, -80}, {-50, -1, math.Inf(-1), -75}, {}},
		Subs:  [][][4]float64{{{-40, -6, -90, -90}}, nil, {{-45, -2, -90, -90}}},
	}
	return cells, l
}

func power(db float64) float64 { return math.Pow(10, db/10) }

func TestPassLevels(t *testing.T) {
	cells, l := cleanDirection()
	peer, cell, sub := calib.PassLevels(cells, l, grid.Roles{Peer: 1, Absent: []int{0, 2, 3}})
	if want := []float64{power(-3), power(-1)}; !slices.Equal(peer, want) {
		t.Errorf("peer cells = %v, want %v", peer, want)
	}
	// Silence is a level of 0, not -Inf, so it can be written as JSON.
	if want := (calib.Levels{PresentMin: power(-3), PresentMax: power(-1), AbsentMin: 0, AbsentMax: power(-50)}); cell != want {
		t.Errorf("cell = %+v, want %+v", cell, want)
	}
	if want := (calib.Levels{PresentMin: power(-6), PresentMax: power(-2), AbsentMin: power(-90), AbsentMax: power(-40)}); sub != want {
		t.Errorf("subwindow = %+v, want %+v", sub, want)
	}
}

func TestNegativeLevels(t *testing.T) {
	cells, l := cleanDirection()
	cells[0].From, cells[1].From = 1600, 2400
	want := []calib.NegativeCell{{FromMs: 100, Level: power(-3)}, {FromMs: 200, Level: power(-1)}}
	if got := calib.NegativeLevels(cells, l, 1, 800); !slices.Equal(got, want) {
		t.Errorf("negative cells = %v, want %v", got, want)
	}
}

func TestAnchorGapMax(t *testing.T) {
	read := func(s, e int64) anchors.Read { return anchors.Read{Start: s, End: e} }
	r := anchors.Result{Ordinary: []anchors.Anchor{
		{Prev: read(0, 1e6), At: read(20e6, 21e6)},
		{Prev: read(80e6, 81e6), At: read(100e6, 101e6)},
		{Prev: read(120e6, 121e6), At: read(140e6, 141e6)},
	}}
	// Upper bounds: 101 - 0 = 101 ms, then 141 - 80 = 61 ms.
	if got := calib.AnchorGapMax(r, nil, nil); got != 101*time.Millisecond {
		t.Errorf("AnchorGapMax = %v, want 101ms", got)
	}
	if got := calib.AnchorGapMax(anchors.Result{Ordinary: r.Ordinary[:1]}, nil, nil); got != 0 {
		t.Errorf("AnchorGapMax of one anchor = %v, want 0", got)
	}
	// An injection at 110 ms and a window from 115 ms check only the gap
	// from the second anchor to the third.
	if got := calib.AnchorGapMax(r, nil, &anchors.Span{Lower: 110e6, Upper: 115e6}); got != 61*time.Millisecond {
		t.Errorf("AnchorGapMax around an injection = %v, want 61ms", got)
	}
}

func TestBracketWidthMax(t *testing.T) {
	placed := []align.Placed{{Pos: 10, Lo: 10, Hi: 10}, {Pos: -1, Lo: 100, Hi: 180}, {Pos: -1, Lo: -1, Hi: -1}}
	if got := calib.BracketWidthMax(placed); got != 10*time.Millisecond {
		t.Errorf("BracketWidthMax = %v, want 10ms (80 samples)", got)
	}
}

func TestPassLevelsNoCells(t *testing.T) {
	peer, cell, sub := calib.PassLevels(nil, grid.Levels{}, grid.Roles{Peer: 1})
	if peer != nil || cell != (calib.Levels{}) || sub != (calib.Levels{}) {
		t.Errorf("no cells: %v, %+v, %+v, want nothing", peer, cell, sub)
	}
}
