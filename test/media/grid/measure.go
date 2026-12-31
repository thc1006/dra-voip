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

import "github.com/thc1006/dra-voip/test/media/tone"

// Levels holds each tone's level, in the order of the frequencies given
// to Measure, per cell and per subwindow, indexed like the cells. A cell
// that does not participate has no cell level, only its subwindows'.
type Levels struct {
	Cells [][4]float64
	Subs  [][][4]float64
}

// Measure returns the levels of freqs in wav for cells, from Plan on
// wav's length.
func Measure(wav []int16, cells []Cell, freqs [4]float64, amplitude int) Levels {
	meters := map[int64][4]tone.Meter{} // by length
	levels := func(s Span) [4]float64 {
		ms, ok := meters[s.To-s.From]
		if !ok {
			for i, f := range freqs {
				ms[i] = tone.NewMeter(int(s.To-s.From), f, sampleRate, tone.Hann)
			}
			meters[s.To-s.From] = ms
		}
		var l [4]float64
		for i, m := range ms {
			l[i] = level(wav[s.From:s.To], m, amplitude)
		}
		return l
	}
	out := Levels{Cells: make([][4]float64, len(cells)), Subs: make([][][4]float64, len(cells))}
	for i, c := range cells {
		if c.Participates {
			out.Cells[i] = levels(c.Span)
		}
		for _, s := range c.Subs {
			out.Subs[i] = append(out.Subs[i], levels(s))
		}
	}
	return out
}
