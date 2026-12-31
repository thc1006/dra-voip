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

// Package grid judges a recording in cells: which tones each cell and
// subwindow holds, which cells take part, PASS, the negative windows and
// the longest silence.
package grid

import (
	"fmt"
	"math"

	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/tone"
)

const sampleRate = 8000

// Cells returns the cell and subwindow lengths of g in samples.
func Cells(g oracle.Grid) (cell, sub int) {
	return g.CellMs * sampleRate / 1000, g.SubMs * sampleRate / 1000
}

// Level returns freq's level in x, Hann windowed, in dB relative to an
// ideal tone of the given amplitude over as many samples: amplitude times
// half the window's sum. Silence is -Inf. It panics if x is empty or
// amplitude is under 1.
func Level(x []int16, freq float64, amplitude int) float64 {
	return level(x, tone.NewMeter(len(x), freq, sampleRate, tone.Hann), amplitude)
}

// level is Level at the frequency of m, a Meter of len(x) samples.
func level(x []int16, m tone.Meter, amplitude int) float64 {
	if len(x) == 0 || amplitude < 1 {
		panic(fmt.Sprintf("grid: level of %d samples at amplitude %d", len(x), amplitude))
	}
	f := make([]float64, len(x))
	for i, v := range x {
		f[i] = float64(v)
	}
	// The periodic Hann window sums to n/2.
	ideal := float64(amplitude) * float64(len(x)) / 4
	return 20 * math.Log10(m.Magnitude(f)/ideal)
}
