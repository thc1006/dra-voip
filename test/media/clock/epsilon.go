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

package clock

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
)

// ErrEmptyIntersection means the probes bound theta at a reading to an empty
// range, so the rate bound or the clocks' continuity did not hold.
var ErrEmptyIntersection = errors.New("probe bounds do not intersect")

// near is how far from a reading, on the VM's clock, Epsilon takes probes.
const near = 50_000_000

// Epsilon bounds theta, the VM's clock minus the host's, when the VM's clock
// reads v, all in ns. It takes every probe within 50 ms before and after v,
// and at least the nearest one on each side, as well as any probe answered
// across v. It carries each probe's upper bound from T2 and its lower bound
// from T3 to v at rate r, distances measured on the VM's clock, and returns
// their intersection and eps, the larger of its ends' magnitudes. Lost
// probes are skipped. An empty intersection returns ErrEmptyIntersection with
// both ends.
func Epsilon(probes []Probe, v int64, r float64) (lo, hi, eps float64, err error) {
	lo, hi = math.Inf(-1), math.Inf(1)
	use := func(p *Probe) {
		hi = min(hi, float64(p.T2-p.T1)+r*math.Abs(float64(v-p.T2)))
		lo = max(lo, float64(p.T3-p.T4)-r*math.Abs(float64(v-p.T3)))
	}
	var before, after *Probe
	var nb, na int
	for i := range probes {
		switch p := &probes[i]; {
		case p.Lost:
		case p.T3 <= v:
			if v-p.T3 <= near {
				use(p)
				nb++
			} else if before == nil || p.T3 > before.T3 {
				before = p
			}
		case p.T2 >= v:
			if p.T2-v <= near {
				use(p)
				na++
			} else if after == nil || p.T2 < after.T2 {
				after = p
			}
		default:
			use(p)
		}
	}
	for _, side := range []struct {
		n       int
		nearest *Probe
		name    string
	}{{nb, before, "before"}, {na, after, "after"}} {
		if side.n > 0 {
			continue
		}
		if side.nearest == nil {
			return lo, hi, 0, fmt.Errorf("no probe %s %d", side.name, v)
		}
		use(side.nearest)
	}
	if lo > hi {
		return lo, hi, 0, ErrEmptyIntersection
	}
	return lo, hi, max(math.Abs(lo), math.Abs(hi)), nil
}

// Nearby returns a function that gives, for a reading v of the VM's clock, the
// probes with which Epsilon's result is that of all probes. With many
// readings of a long record it saves Epsilon reading every probe for each.
func Nearby(probes []Probe) func(v int64) []Probe {
	answered := slices.DeleteFunc(slices.Clone(probes), func(p Probe) bool { return p.Lost })
	for i, p := range answered {
		// The VM's clock went back, so its readings cannot be searched.
		if p.T3 < p.T2 || i > 0 && (p.T2 <= answered[i-1].T2 || p.T3 <= answered[i-1].T3) {
			return func(int64) []Probe { return answered }
		}
	}
	return func(v int64) []Probe {
		from := sort.Search(len(answered), func(i int) bool { return answered[i].T3 >= v-near })
		to := sort.Search(len(answered), func(i int) bool { return answered[i].T2 > v+near })
		// With the nearest probe on each side.
		return answered[max(from-1, 0):min(to+1, len(answered))]
	}
}

// PreRun returns the largest Epsilon over the probes sent from from to to,
// ns of the host's clock, each taking its own T2 as the reading.
func PreRun(probes []Probe, from, to int64, r float64) (maxEps float64, err error) {
	n := 0
	for _, p := range probes {
		if p.Lost || p.T1 < from || p.T1 > to {
			continue
		}
		n++
		_, _, eps, err := Epsilon(probes, p.T2, r)
		if err != nil {
			return 0, fmt.Errorf("probe %d: %w", p.Seq, err)
		}
		maxEps = max(maxEps, eps)
	}
	if n == 0 {
		return 0, fmt.Errorf("no probe answered between %d and %d", from, to)
	}
	return maxEps, nil
}

// Causal bounds the host's clock when the VM's clock reads v, assuming only
// that neither clock runs backwards: it is no earlier than the T1 of a probe
// the VM got before v and no later than the T4 of one it answered after v.
// It is a diagnostic, not a bound on theta.
func Causal(probes []Probe, v int64) (lo, hi int64, ok bool) {
	lo, hi = math.MinInt64, math.MaxInt64
	for _, p := range probes {
		if p.Lost {
			continue
		}
		if p.T2 < v {
			lo = max(lo, p.T1)
		}
		if p.T3 > v {
			hi = min(hi, p.T4)
		}
	}
	return lo, hi, lo != math.MinInt64 && hi != math.MaxInt64
}
