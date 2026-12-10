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

package calib

import (
	"math"
	"slices"
	"time"
)

// Detection is the detection threshold of one window length, from
// the relative power, linear, of the cells with the peer's tone and of the
// cells with a tone that must be absent.
type Detection struct {
	PresentMin, PresentMax, AbsentMin, AbsentMax float64
	// MidDB is the threshold, midway in dB between PresentMin and
	// AbsentMax; MarginDB is the margin on each side, half of GapDB.
	MidDB, MarginDB, GapDB float64
	// Holds is whether the gap is 20 dB or more: PresentMin at least 100
	// times AbsentMax, compared as power, not as rounded dB.
	Holds bool
}

// Detect returns the threshold between present and absent. Without both
// or with an absent maximum of zero there is no midpoint and it does not
// hold.
func Detect(present, absent []float64) Detection {
	if len(present) == 0 || len(absent) == 0 {
		return Detection{}
	}
	d := Detection{
		PresentMin: slices.Min(present), PresentMax: slices.Max(present),
		AbsentMin: slices.Min(absent), AbsentMax: slices.Max(absent),
	}
	if d.AbsentMax <= 0 || d.PresentMin <= 0 {
		return d
	}
	pdB, adB := 10*math.Log10(d.PresentMin), 10*math.Log10(d.AbsentMax)
	d.MidDB, d.GapDB = (pdB+adB)/2, pdB-adB
	d.MarginDB = d.GapDB / 2
	d.Holds = d.PresentMin >= 100*d.AbsentMax
	return d
}

// UpperLimit returns the limit of a quantity from its calibration maximum:
// the maximum times 1.5, rounded up, plus the resolution.
func UpperLimit(maxv, resolution time.Duration) time.Duration {
	return maxv + (maxv+1)/2 + resolution
}

// Widen returns the accepted interval of a quantity from its calibration
// extremes: each end moved out by half the width and by the resolution.
func Widen(lo, hi, resolution time.Duration) (time.Duration, time.Duration) {
	half := (hi - lo + 1) / 2
	return lo - half - resolution, hi + half + resolution
}

// Share is the cells with the peer's tone out of the cells judged, of one
// call or one negative window.
type Share struct{ Hits, Cells int }

// shareMargin is the 2 points P takes off and Q adds.
const shareMargin = 0.02

// P returns the PASS share: the worst share of the clean calls less
// 2 points. It holds at 95% or more, compared in whole numbers.
func P(clean []Share) (float64, bool) {
	if !valid(clean) {
		return 0, false
	}
	w := clean[0]
	for _, s := range clean {
		if s.Hits*w.Cells < w.Hits*s.Cells {
			w = s
		}
	}
	return frac(w) - shareMargin, 100*w.Hits >= 97*w.Cells
}

// Q returns the negative share: the worst share of the negative
// windows plus 2 points. It holds at 5% or less.
func Q(negative []Share) (float64, bool) {
	if !valid(negative) {
		return 0, false
	}
	w := negative[0]
	for _, s := range negative {
		if s.Hits*w.Cells > w.Hits*s.Cells {
			w = s
		}
	}
	return frac(w) + shareMargin, 100*w.Hits <= 3*w.Cells
}

// valid reports whether there are shares and each judged a cell.
func valid(shares []Share) bool {
	return len(shares) > 0 && !slices.ContainsFunc(shares, func(s Share) bool { return s.Cells <= 0 || s.Hits < 0 || s.Hits > s.Cells })
}

func frac(s Share) float64 { return float64(s.Hits) / float64(s.Cells) }
