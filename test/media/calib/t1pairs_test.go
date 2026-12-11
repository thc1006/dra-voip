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
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

func TestT1PairsAcrossRuns(t *testing.T) {
	w0 := oracle.Interval{Lo: -1, Hi: 5}
	var runs []calib.T1Run
	for i, delay := range []int{0, 200, 2000} {
		for attempt := range 3 {
			r := float64(10 + i + attempt)
			runs = append(runs, calib.T1Run{RunID: fmt.Sprint(delay, "/", attempt), DelayMs: delay, RMs: r, W0Causal: w0})
		}
	}
	// One call of 200 ms plays about 60 ms later than the others.
	runs[4].RMs = 70
	pairs, stops := calib.T1Pairs(runs)
	if stops != nil {
		t.Errorf("stops %q, want none", stops)
	}
	if len(pairs) != 27 {
		t.Fatalf("%d pairs, want 27", len(pairs))
	}
	over := 0
	for _, p := range pairs {
		if p.A[:len(p.A)-2] == p.B[:len(p.B)-2] {
			t.Errorf("%s and %s have the same delay", p.A, p.B)
		}
		if p.LimitMs != 46 {
			t.Errorf("%s and %s: limit %g ms, want 46", p.A, p.B, p.LimitMs)
		}
		if p.Over {
			over++
			if p.A != "200/1" && p.B != "200/1" {
				t.Errorf("%s and %s over by %g ms, want only pairs with 200/1", p.A, p.B, p.DiffMs)
			}
		}
	}
	if over != 6 {
		t.Errorf("%d pairs over the limit, want the 6 of 200/1 with other delays", over)
	}
}

func TestT1PairsJoinIntervals(t *testing.T) {
	// Each call is judged by its own interval; B spans both.
	pairs, _ := calib.T1Pairs([]calib.T1Run{
		{RunID: "a", DelayMs: 0, RMs: 3, W0Causal: oracle.Interval{Lo: 0, Hi: 2}},
		{RunID: "b", DelayMs: 2000, RMs: 54, W0Causal: oracle.Interval{Lo: 10, Hi: 11}},
	})
	if len(pairs) != 1 || pairs[0].LimitMs != 51 || pairs[0].DiffMs != 51 || pairs[0].Over {
		t.Errorf("pairs %+v, want one at its limit of 51 ms", pairs)
	}
}

func TestT1PairsCarryX(t *testing.T) {
	pairs, _ := calib.T1Pairs([]calib.T1Run{
		{RunID: "a", DelayMs: 0, RMs: 3, XMs: 21, W0Causal: oracle.Interval{Lo: 0, Hi: 2}},
		{RunID: "b", DelayMs: 200, RMs: 90, XMs: 87, W0Causal: oracle.Interval{Lo: 0, Hi: 2}},
	})
	if len(pairs) != 1 || !pairs[0].Over || !pairs[0].XOver || pairs[0].XDiffMs != 66 {
		t.Errorf("pairs %+v, want one over its limit with X 66 ms apart, over 40", pairs)
	}
	// X apart by more than 40 ms breaks B's premise even with r close.
	pairs, _ = calib.T1Pairs([]calib.T1Run{
		{RunID: "a", DelayMs: 0, RMs: 3, XMs: 1, W0Causal: oracle.Interval{Lo: 0, Hi: 2}},
		{RunID: "b", DelayMs: 200, RMs: 4, XMs: 42, W0Causal: oracle.Interval{Lo: 0, Hi: 2}},
	})
	if len(pairs) != 1 || pairs[0].Over || !pairs[0].XOver {
		t.Errorf("pairs %+v, want one within B with X over 40 ms apart", pairs)
	}
}

func TestT1PairsStops(t *testing.T) {
	w0 := oracle.Interval{Lo: -1, Hi: 5}
	full := func() []calib.T1Run {
		var runs []calib.T1Run
		for _, delay := range []int{0, 200, 2000} {
			for attempt := range 3 {
				runs = append(runs, calib.T1Run{RunID: fmt.Sprint(delay, "/", attempt), DelayMs: delay, RMs: 10, W0Causal: w0})
			}
		}
		return runs
	}
	unmeasured := full()
	unmeasured[4].RMs = math.NaN()
	for _, c := range []struct {
		name string
		runs []calib.T1Run
		want string
	}{
		{"r not measured", unmeasured, "run 200/1: r was not measured"},
		// A run whose w0 was void is left out.
		{"run missing", append(full()[:4], full()[5:]...), "2 runs with a delay of 200 ms, want 3"},
		{"no runs", nil, "0 runs with a delay of 0 ms, want 3"},
		{"other delay", append(full(), calib.T1Run{RunID: "400/0", DelayMs: 400, RMs: 10, W0Causal: w0}), "run 400/0: a delay of 400 ms is not T1's"},
	} {
		if _, stops := calib.T1Pairs(c.runs); !slices.Contains(stops, c.want) {
			t.Errorf("%s: stops %q, want %q among them", c.name, stops, c.want)
		}
	}
}
