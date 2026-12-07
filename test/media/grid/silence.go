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

// Gap bounds the longest run of cells without the peer's tone. The lower
// bound is the longest run of participating cells without it, which is
// certain; the upper also counts the cells in and beside a run that do
// not participate, which may hold the peer or not.
type Gap struct {
	LowerCells, UpperCells int
}

// LongestSilence returns the longest silence of the peer, freqs index
// peer, over cells in order. A participating cell with the peer's tone
// ends both runs, and any cell that does not participate ends the lower
// one. A cell with a located marker, the peer's own signal, also ends
// the upper run, though the rest of it may be silent: it counts in the
// upper runs on both sides. A cell only a marker's spill reaches does
// not end it.
func LongestSilence(cells []Cell, l Levels, peer int, t Thresholds) Gap {
	var g Gap
	lower, upper := 0, 0
	for i, c := range cells {
		switch {
		case c.Participates && l.Cells[i][peer] >= t.CellDb:
			lower, upper = 0, 0
		case c.Participates:
			lower++
			upper++
		case c.Why == "marker":
			g.UpperCells = max(g.UpperCells, upper+1)
			lower, upper = 0, 1
		default:
			lower = 0
			upper++
		}
		g.LowerCells = max(g.LowerCells, lower)
		g.UpperCells = max(g.UpperCells, upper)
	}
	return g
}
