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

package calib_test

import (
	"math"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/calib"
)

// For the whole window and the subwindow, gaps of 15 and 19.9 dB do not
// hold and 20.0 dB, a power ratio of exactly 100, does.
func TestDetectGap(t *testing.T) {
	for name, absent := range map[string]float64{"100 ms": math.Ldexp(1, -20), "40 ms": math.Ldexp(1, -17)} {
		for _, c := range []struct {
			ratio float64
			holds bool
		}{
			{math.Pow(10, 1.5), false},
			{math.Pow(10, 1.99), false},
			{100, true},
		} {
			pmin := absent * c.ratio
			d := calib.Detect([]float64{1, pmin, 0.9}, []float64{absent / 10, absent, absent / 2})
			if d.Holds != c.holds {
				t.Errorf("%s, ratio %v: holds %v, want %v", name, c.ratio, d.Holds, c.holds)
			}
			gap := 10 * math.Log10(c.ratio)
			if !near(d.GapDB, gap) || !near(d.MarginDB, gap/2) || !near(d.MidDB, 10*math.Log10(pmin)-gap/2) {
				t.Errorf("%s, ratio %v: %+v, want a gap of %v dB", name, c.ratio, d, gap)
			}
			if d.PresentMin != pmin || d.PresentMax != 1 || d.AbsentMin != absent/10 || d.AbsentMax != absent {
				t.Errorf("%s, ratio %v: ends %+v", name, c.ratio, d)
			}
		}
	}
}

func TestDetectNoMidpoint(t *testing.T) {
	for name, d := range map[string]calib.Detection{
		"no present":  calib.Detect(nil, []float64{1e-6}),
		"no absent":   calib.Detect([]float64{1}, nil),
		"silent only": calib.Detect([]float64{1}, []float64{0, 0}),
	} {
		if d.Holds {
			t.Errorf("%s: %+v holds", name, d)
		}
	}
}

func TestUpperLimit(t *testing.T) {
	for _, c := range []struct{ maxv, res, want time.Duration }{
		{10 * time.Millisecond, time.Millisecond, 16 * time.Millisecond},
		{3, 0, 5},
		{0, 125 * time.Microsecond, 125 * time.Microsecond},
	} {
		if got := calib.UpperLimit(c.maxv, c.res); got != c.want {
			t.Errorf("UpperLimit(%v, %v) = %v, want %v", c.maxv, c.res, got, c.want)
		}
	}
}

func TestWiden(t *testing.T) {
	ms := time.Millisecond
	for _, c := range []struct{ lo, hi, res, wlo, whi time.Duration }{
		{-1300 * time.Microsecond, 17100 * time.Microsecond, ms, -11500 * time.Microsecond, 27300 * time.Microsecond},
		{-3 * ms, 1 * ms, ms, -6 * ms, 4 * ms},
		{0, 3, 0, -2, 5},
	} {
		if lo, hi := calib.Widen(c.lo, c.hi, c.res); lo != c.wlo || hi != c.whi {
			t.Errorf("Widen(%v, %v, %v) = %v, %v, want %v, %v", c.lo, c.hi, c.res, lo, hi, c.wlo, c.whi)
		}
	}
}

func TestPQ(t *testing.T) {
	for _, c := range []struct {
		clean []calib.Share
		p     float64
		holds bool
	}{
		{[]calib.Share{{99, 100}, {97, 100}}, 0.95, true},
		{[]calib.Share{{99, 100}, {9699, 10000}}, 0.9499, false},
		{[]calib.Share{{96, 100}}, 0.94, false},
		{[]calib.Share{{99, 100}, {0, 0}}, 0, false},
		{nil, 0, false},
	} {
		if p, ok := calib.P(c.clean); !near(p, c.p) || ok != c.holds {
			t.Errorf("P(%v) = %v, %v, want %v, %v", c.clean, p, ok, c.p, c.holds)
		}
	}
	for _, c := range []struct {
		neg   []calib.Share
		q     float64
		holds bool
	}{
		{[]calib.Share{{0, 100}, {3, 100}}, 0.05, true},
		{[]calib.Share{{1, 100}, {301, 10000}}, 0.0501, false},
		{[]calib.Share{{5, 100}}, 0.07, false},
		{[]calib.Share{{0, 0}}, 0, false},
	} {
		if q, ok := calib.Q(c.neg); !near(q, c.q) || ok != c.holds {
			t.Errorf("Q(%v) = %v, %v, want %v, %v", c.neg, q, ok, c.q, c.holds)
		}
	}
}
