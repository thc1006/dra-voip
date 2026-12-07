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
	"cmp"
	"math"
	"slices"
)

// Feasible reports whether some theta that changes at most r per ns of the
// VM's clock fits every probe: for every pair of answered probes i and j,
// i's lower bound may exceed j's upper bound by at most r times the distance
// from i's T3 to j's T2. If one does not fit, i and j index the first pair
// found; otherwise both are -1.
func Feasible(probes []Probe, r float64) (ok bool, i, j int) {
	// at is a VM time, relative to base so that r*at keeps its precision.
	type end struct {
		at    int64
		bound float64
		probe int
	}
	var lows, ups []end
	base := int64(math.MinInt64)
	for k, p := range probes {
		if p.Lost {
			continue
		}
		if base == math.MinInt64 {
			base = p.T2
		}
		lows = append(lows, end{p.T3 - base, float64(p.T3 - p.T4), k})
		ups = append(ups, end{p.T2 - base, float64(p.T2 - p.T1), k})
	}
	byAt := func(a, b end) int { return cmp.Compare(a.at, b.at) }
	slices.SortFunc(lows, byAt)
	slices.SortFunc(ups, byAt)

	// Lower bounds at or before an upper one: L + r*a <= U + r*b.
	best, from, k := math.Inf(-1), -1, 0
	for _, u := range ups {
		for ; k < len(lows) && lows[k].at <= u.at; k++ {
			if s := lows[k].bound + r*float64(lows[k].at); s > best {
				best, from = s, lows[k].probe
			}
		}
		if best > u.bound+r*float64(u.at) {
			return false, from, u.probe
		}
	}
	// Lower bounds at or after an upper one: L - r*a <= U - r*b.
	best, from, k = math.Inf(-1), -1, len(lows)-1
	for _, u := range slices.Backward(ups) {
		for ; k >= 0 && lows[k].at >= u.at; k-- {
			if s := lows[k].bound - r*float64(lows[k].at); s > best {
				best, from = s, lows[k].probe
			}
		}
		if best > u.bound-r*float64(u.at) {
			return false, from, u.probe
		}
	}
	return true, -1, -1
}
