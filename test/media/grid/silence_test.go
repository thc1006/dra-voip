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

// row returns cells from a pattern: P participates with the peer's tone,
// S participates without it; M is a marker cell, X a cell only a spill
// reaches, B a bracket's and W one across the window's end, none of them
// participating.
func row(pattern string) ([]Cell, Levels) {
	cells, l := synthetic(len(pattern), len(pattern))
	for i, ch := range pattern {
		switch ch {
		case 'S':
			l.Cells[i][1] = -60
		case 'M', 'X', 'B', 'W':
			cells[i].Participates = false
			cells[i].Why = map[rune]string{'M': "marker", 'X': "spill", 'B': "bracket", 'W': "window"}[ch]
			l.Cells[i] = [4]float64{}
		}
	}
	return cells, l
}

func TestLongestSilence(t *testing.T) {
	for _, c := range []struct {
		pattern      string
		lower, upper int
	}{
		{"PPPP", 0, 0},
		{"PSSSP", 3, 3},
		{"SSPSS", 2, 2},
		// The lower bound is the longest run of participating cells; the
		// upper adds the cells between and beside them that do not
		// participate.
		{"PSSWSSP", 2, 5},
		{"PWSSSWP", 3, 5},
		{"SSBBSS", 2, 6},
		// A located marker is the peer's signal: no run crosses it, but
		// the rest of its cell may be silent. A spill cell is not.
		{"PSSMSSSP", 3, 4},
		{"SSMSS", 2, 3},
		{"SSSMS", 3, 4},
		{"PPPPPMXSSS", 3, 5},
		{"WWW", 0, 3},
		{"", 0, 0},
	} {
		cells, l := row(c.pattern)
		if g := LongestSilence(cells, l, 1, thr); g.LowerCells != c.lower || g.UpperCells != c.upper {
			t.Errorf("%q: %+v, want %d to %d cells", c.pattern, g, c.lower, c.upper)
		}
	}
}
