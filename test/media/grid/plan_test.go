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

package grid

import (
	"reflect"
	"testing"

	"github.com/thc1006/dra-voip/test/media/oracle"
)

var g0 = oracle.Grid{Window: "hann", CellMs: 100, SubMs: 40, SpillMs: 85}

// cellAt returns cell i of cells, failing the test if it is missing.
func cellAt(t *testing.T, cells []Cell, i int) Cell {
	t.Helper()
	for _, c := range cells {
		if c.Index == i {
			return c
		}
	}
	t.Fatalf("no cell %d in %v", i, cells)
	return Cell{}
}

func wantCell(t *testing.T, cells []Cell, i int, participates bool, why string, subs ...Span) {
	t.Helper()
	c := cellAt(t, cells, i)
	if c.Span != (Span{int64(i) * 800, int64(i+1) * 800}) || c.Participates != participates || c.Why != why || !reflect.DeepEqual(c.Subs, subs) {
		t.Errorf("cell %d = %+v, want participates %v, why %q, subs %v", i, c, participates, why, subs)
	}
}

func TestPlanMarkerCell(t *testing.T) {
	cells := Plan(24000, Span{0, 24000}, []Exclude{{Span: Span{8000, 8160}}}, g0)
	if len(cells) != 30 {
		t.Fatalf("%d cells, want 30", len(cells))
	}
	wantCell(t, cells, 9, true, "")
	wantCell(t, cells, 10, false, "marker", Span{8160, 8480}, Span{8480, 8800})
	wantCell(t, cells, 11, true, "")
	// A marker across a cell boundary takes both cells.
	cells = Plan(24000, Span{0, 24000}, []Exclude{{Span: Span{8700, 8860}}}, g0)
	wantCell(t, cells, 10, false, "marker", Span{8000, 8320}, Span{8320, 8640})
	wantCell(t, cells, 11, false, "marker", Span{8860, 9180}, Span{9180, 9500})
}

func TestPlanSpill(t *testing.T) {
	cells := Plan(24000, Span{0, 24000}, []Exclude{{Span: Span{8000, 8160}, Spill: true}}, g0)
	wantCell(t, cells, 10, false, "marker")
	// 85 ms after the marker's end is sample 8840.
	wantCell(t, cells, 11, false, "spill", Span{8840, 9160}, Span{9160, 9480})
	wantCell(t, cells, 12, true, "")
}

func TestPlanBracketNoSubs(t *testing.T) {
	// A bracket from 8000 to 8960 masks to 9640, into cell 12.
	cells := Plan(24000, Span{0, 24000}, []Exclude{{Span: Span{8000, 8960}, Bracket: true}, {Span: Span{8000, 8160}}}, g0)
	for i := 10; i <= 12; i++ {
		wantCell(t, cells, i, false, "bracket")
	}
	wantCell(t, cells, 13, true, "")
	wantCell(t, cells, 9, true, "")
}

func TestPlanStraddle(t *testing.T) {
	cells := Plan(3000, Span{450, 5000}, nil, g0)
	if len(cells) != 4 {
		t.Fatalf("%d cells, want 4: %v", len(cells), cells)
	}
	wantCell(t, cells, 0, false, "window", Span{450, 770})
	wantCell(t, cells, 1, true, "")
	wantCell(t, cells, 2, true, "")
	// The recording ends inside cell 3: 600 samples, one subwindow.
	wantCell(t, cells, 3, false, "window", Span{2400, 2720})
	cells = Plan(24000, Span{800, 2450}, nil, g0)
	wantCell(t, cells, 1, true, "")
	wantCell(t, cells, 3, false, "window")
	if len(Plan(24000, Span{800, 800}, nil, g0)) != 0 {
		t.Error("cells in an empty window")
	}
}

func TestPlanShortRemainder(t *testing.T) {
	// 500 samples before the marker hold one subwindow; the 180 after it
	// and the 140 after the marker are not checked.
	cells := Plan(24000, Span{0, 24000}, []Exclude{{Span: Span{8500, 8660}}}, g0)
	wantCell(t, cells, 10, false, "marker", Span{8000, 8320})
}
