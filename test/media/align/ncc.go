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

package align

import "math"

// Method2 places marker samples by normalized correlation where no exact
// match does, with thresholds that calibration sets from labeled markers.
type Method2 struct {
	Enabled bool
	// MinCorr is the lowest peak correlation, MinGap the lowest margin of
	// the peak over the highest correlation at any other position of the
	// search, the ones next to the peak included, and MaxResidual the
	// highest residual, 1 minus the peak.
	MinCorr, MinGap, MaxResidual float64
}

// Accept reports whether a peak of best places a marker, with second the
// highest correlation at any other position of the search.
func (m Method2) Accept(best, second float64) bool {
	return m.Enabled && best >= m.MinCorr && best-second >= m.MinGap && 1-best <= m.MaxResidual
}

// NCC returns the Pearson correlation of a and b, of equal length, and
// false if either is constant, where it is undefined.
func NCC(a, b []int16) (float64, bool) {
	var sa, sb float64
	for i := range a {
		sa += float64(a[i])
		sb += float64(b[i])
	}
	ma, mb := sa/float64(len(a)), sb/float64(len(b))
	var ab, aa, bb float64
	for i := range a {
		x, y := float64(a[i])-ma, float64(b[i])-mb
		ab += x * y
		aa += x * x
		bb += y * y
	}
	if aa == 0 || bb == 0 {
		return 0, false
	}
	return ab / math.Sqrt(aa*bb), true
}

// Peak returns the start position from lo to hi, inclusive, where wav
// correlates best with x, that correlation, and the highest at any other
// position, the ones next to the peak included. Positions where the
// correlation is undefined are skipped; ok is false if none is left.
func Peak(wav, x []int16, lo, hi int64) (pos int64, best, second float64, ok bool) {
	pos, best, second = -1, math.Inf(-1), math.Inf(-1)
	for p := max(lo, 0); p <= min(hi, int64(len(wav)-len(x))); p++ {
		r, def := NCC(wav[p:p+int64(len(x))], x)
		switch {
		case !def:
		case r > best:
			second, best, pos = best, r, p
		case r > second:
			second = r
		}
	}
	return pos, best, second, pos >= 0
}
