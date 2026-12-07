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
