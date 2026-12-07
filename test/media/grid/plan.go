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
	"slices"

	"github.com/thc1006/dra-voip/test/media/oracle"
)

// Span is the WAV samples from From up to, not including, To.
type Span struct{ From, To int64 }

func (s Span) overlaps(o Span) bool { return s.From < o.To && o.From < s.To }

// Exclude is a marker's samples in the WAV. Spill extends it by the
// grid's SpillMs, for a marker whose next packet was not matched exactly.
// Bracket is a marker known only by its bracket: it always spills, and
// the cells it touches get no subwindows.
type Exclude struct {
	Span
	Spill, Bracket bool
}

// Cell is one cell of the grid, numbered from WAV sample 0. A cell that
// does not participate says why in Why: bracket, marker (a located
// marker's own samples touch it), spill (only a marker's spill does) or
// window. It lists the subwindows checked in its place.
type Cell struct {
	Index int
	Span
	Participates bool
	Subs         []Span
	Why          string
}

// Plan returns the cells of the grid that window, cut to the recording's
// frameCount, touches. A cell participates if it lies wholly in the
// window and no exclusion touches it. In any other cell but one touched
// by a bracket, each run of samples in the window and outside every
// exclusion is cut into subwindows; a remainder shorter than a
// subwindow is not checked.
func Plan(frameCount int64, window Span, exclude []Exclude, g oracle.Grid) []Cell {
	cellN, subN := Cells(g)
	cell, sub := int64(cellN), int64(subN)
	w := Span{max(window.From, 0), min(window.To, frameCount)}
	var masks, brackets, markers []Span
	for _, e := range exclude {
		s := e.Span
		if e.Spill || e.Bracket {
			s.To += int64(g.SpillMs) * sampleRate / 1000
		}
		if e.Bracket {
			brackets = append(brackets, s)
		} else {
			markers = append(markers, e.Span)
		}
		masks = append(masks, s)
	}
	var cells []Cell
	for i := w.From / cell; i*cell < w.To; i++ {
		c := Cell{Index: int(i), Span: Span{i * cell, (i + 1) * cell}}
		touches := func(s Span) bool { return s.overlaps(c.Span) }
		switch {
		case slices.ContainsFunc(brackets, touches):
			c.Why = "bracket"
		case slices.ContainsFunc(markers, touches):
			c.Why = "marker"
		case slices.ContainsFunc(masks, touches):
			c.Why = "spill"
		case c.From < w.From || c.To > w.To:
			c.Why = "window"
		default:
			c.Participates = true
		}
		if c.Why != "bracket" && !c.Participates {
			c.Subs = subwindows(Span{max(c.From, w.From), min(c.To, w.To)}, masks, sub)
		}
		cells = append(cells, c)
	}
	return cells
}

// subwindows cuts each run of r outside masks into spans of n samples.
func subwindows(r Span, masks []Span, n int64) []Span {
	var subs []Span
	for from := r.From; from < r.To; {
		if i := slices.IndexFunc(masks, func(m Span) bool { return m.From <= from && from < m.To }); i >= 0 {
			from = masks[i].To
			continue
		}
		// The run ends where the next mask starts.
		to := r.To
		for _, m := range masks {
			if m.From > from {
				to = min(to, m.From)
			}
		}
		for s := from; s+n <= to; s += n {
			subs = append(subs, Span{s, s + n})
		}
		from = to
	}
	return subs
}
