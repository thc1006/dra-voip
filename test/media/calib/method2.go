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

	"github.com/thc1006/dra-voip/test/media/align"
)

// MinLabeled is the fewest labeled markers that can set method 2's
// thresholds.
const MinLabeled = 20

// Sample is one labeled marker: the correlation of the reference marker
// with the recording at its label, and the highest at any other position
// of its search, the ones next to the label included, as align.Peak
// takes the second highest.
type Sample struct{ Correct, Wrong float64 }

// Measure returns the Sample of reference marker x labeled at label in
// wav, searched from lo to hi; false if the correlation is undefined at
// the label or nowhere else.
func Measure(wav, x []int16, label, lo, hi int64) (Sample, bool) {
	if label < 0 || label+int64(len(x)) > int64(len(wav)) {
		return Sample{}, false
	}
	c, ok := align.NCC(wav[label:label+int64(len(x))], x)
	if !ok {
		return Sample{}, false
	}
	s := Sample{Correct: c, Wrong: math.Inf(-1)}
	for p := max(lo, 0); p <= min(hi, int64(len(wav)-len(x))); p++ {
		if p == label {
			continue
		}
		if r, ok := align.NCC(wav[p:p+int64(len(x))], x); ok {
			s.Wrong = max(s.Wrong, r)
		}
	}
	return s, !math.IsInf(s.Wrong, -1)
}

// Method2 is method 2's thresholds and the statistics they come from:
// the lowest correct and highest wrong correlation, the smallest margin of
// a marker's correct correlation over its wrong ones, the largest
// residual and the floor added to it.
type Method2 struct {
	Thresholds                                          align.Method2
	Markers                                             int
	MinCorrect, MaxWrong, MinMargin, MaxResidual, Floor float64
}

// DeriveMethod2 sets method 2's thresholds: the correlation
// threshold midway between the lowest correct and the highest wrong
// correlation, the gap threshold half the smallest margin of a marker's
// correct correlation over its wrong ones, and the residual tolerance the
// largest residual times 1.5 plus floor, the residual's resolution from
// ResidualFloor. Method 2 is disabled with fewer than MinLabeled markers
// or when the lowest correct correlation is not above the highest wrong
// one.
func DeriveMethod2(samples []Sample, floor float64) Method2 {
	m := Method2{Markers: len(samples), Floor: floor}
	if len(samples) == 0 {
		return m
	}
	m.MinCorrect, m.MaxWrong, m.MinMargin = math.Inf(1), math.Inf(-1), math.Inf(1)
	for _, s := range samples {
		m.MinCorrect = min(m.MinCorrect, s.Correct)
		m.MaxWrong = max(m.MaxWrong, s.Wrong)
		m.MinMargin = min(m.MinMargin, s.Correct-s.Wrong)
		m.MaxResidual = max(m.MaxResidual, 1-s.Correct)
	}
	if len(samples) < MinLabeled || m.MinCorrect <= m.MaxWrong {
		return m
	}
	m.Thresholds = align.Method2{
		Enabled:     true,
		MinCorr:     (m.MinCorrect + m.MaxWrong) / 2,
		MinGap:      m.MinMargin / 2,
		MaxResidual: m.MaxResidual*1.5 + floor,
	}
	return m
}

// ResidualFloor bounds the residual of reference marker x, already
// through PCMU, played at half its amplitude or more with no other
// change: each sample cut back to 16 bits is off by under one step, and
// for y = g*x + e the residual is about |e|^2 / (2 * g^2 * |x - mean|^2),
// here at most 2*len(x) over x's squared deviations. The float64 sums add
// about len(x) rounding steps.
func ResidualFloor(x []int16) float64 {
	var sum, dev float64
	for _, v := range x {
		sum += float64(v)
	}
	mean := sum / float64(len(x))
	for _, v := range x {
		dev += (float64(v) - mean) * (float64(v) - mean)
	}
	n := float64(len(x))
	return 2*n/dev + n*math.Pow(2, -52)
}
