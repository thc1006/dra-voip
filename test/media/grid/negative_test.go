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

import "testing"

// silent returns n participating cells without the peer's tone.
func silent(n int) ([]Cell, Levels) {
	cells, l := synthetic(n, n)
	for i := range l.Cells {
		l.Cells[i][1] = -60
	}
	return cells, l
}

func TestNegativeQ(t *testing.T) {
	for _, c := range []struct {
		peer int
		over bool
	}{{0, false}, {1, false}, {2, true}} {
		cells, l := silent(20)
		for i := range c.peer {
			l.Cells[i][1] = -27 // at the threshold: present
		}
		r := Negative(cells, l, 1, thr, 0.05)
		if r.Participating != 20 || r.WithPeer != c.peer || r.OverQ != c.over {
			t.Errorf("%d of 20 cells with the peer: %+v, want over Q %v", c.peer, r, c.over)
		}
	}
	if r := Negative(nil, Levels{}, 1, thr, 0.05); r.Participating != 0 || r.OverQ {
		t.Errorf("no cells: %+v", r)
	}
}

func TestNegativeIgnoresNonParticipating(t *testing.T) {
	cells, l := silent(25)
	for i := 20; i < 25; i++ {
		// Cells that do not participate have no cell level: the zero
		// value would read as 0 dB, the peer present.
		cells[i].Participates = false
		l.Cells[i] = [4]float64{}
		cells[i].Subs = []Span{{cells[i].From, cells[i].From + 320}}
		l.Subs[i] = [][4]float64{{0, 0, 0, 0}}
	}
	if r := Negative(cells, l, 1, thr, 0.05); r.Participating != 20 || r.WithPeer != 0 || r.OverQ {
		t.Errorf("peer only where cells do not participate: %+v", r)
	}
	// 1 of 19 is over 5%; 1 of 25 would not be.
	cells[19].Participates = false
	l.Cells[0][1] = 0
	if r := Negative(cells, l, 1, thr, 0.05); r.Participating != 19 || r.WithPeer != 1 || !r.OverQ {
		t.Errorf("1 of 19 participating cells with the peer: %+v", r)
	}
}
