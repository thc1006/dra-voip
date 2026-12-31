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
	"math"
	"testing"

	"github.com/thc1006/dra-voip/test/media/tone"
)

// put writes tone f over s in wav.
func put(wav []int16, s Span, f float64) {
	copy(wav[s.From:s.To], tone.Sine(f, 8192, 0, sampleRate, int(s.To-s.From)))
}

// loudest returns the index of the loudest of four levels, or -1 if
// every one is under -30 dB.
func loudest(l [4]float64) int {
	best := -1
	for i, v := range l {
		if v > -30 && (best < 0 || v > l[best]) {
			best = i
		}
	}
	return best
}

func TestMeasureIndexes(t *testing.T) {
	wav := make([]int16, 4000)
	f := tone.Frequencies
	put(wav, Span{0, 800}, f[0])
	put(wav, Span{800, 1600}, f[1])
	put(wav, Span{1760, 2080}, f[2])
	put(wav, Span{2080, 2400}, f[3])
	put(wav, Span{3200, 4000}, f[3])
	cells := Plan(4000, Span{0, 4000}, []Exclude{{Span: Span{1600, 1760}}}, g0)
	l := Measure(wav, cells, f, 8192)
	if len(l.Cells) != len(cells) || len(l.Subs) != len(cells) {
		t.Fatalf("%d and %d levels for %d cells", len(l.Cells), len(l.Subs), len(cells))
	}
	for i, want := range []int{0, 1, -1, -1, 3} {
		if !cells[i].Participates {
			continue
		}
		if got := loudest(l.Cells[i]); got != want {
			t.Errorf("cell %d: loudest tone %d (%v), want %d", i, got, l.Cells[i], want)
		}
	}
	for i, hz := range f {
		if got, want := l.Cells[1][i], Level(wav[800:1600], hz, 8192); got != want {
			t.Errorf("cell 1, %g Hz: %v, want Level's %v", hz, got, want)
		}
		if got, want := l.Subs[2][1][i], Level(wav[2080:2400], hz, 8192); got != want {
			t.Errorf("cell 2, second subwindow, %g Hz: %v, want Level's %v", hz, got, want)
		}
	}
	if !math.IsInf(l.Cells[3][0], -1) {
		t.Errorf("silent cell 3: %v", l.Cells[3])
	}
	if len(l.Subs[2]) != 2 || loudest(l.Subs[2][0]) != 2 || loudest(l.Subs[2][1]) != 3 {
		t.Errorf("cell 2 subwindows: %v, want tones 2 then 3", l.Subs[2])
	}
	if len(l.Subs[0]) != 0 {
		t.Errorf("participating cell 0 has subwindow levels %v", l.Subs[0])
	}
}
