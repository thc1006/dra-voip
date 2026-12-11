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
	"fmt"
	"math"
	"slices"

	"github.com/thc1006/dra-voip/test/media/oracle"
)

// t1SlackMs is what the delay X of the first real sample may differ by
// between two T1 calls: a bridge period and a packet, 20 ms each.
const t1SlackMs = 40

// T1Run is a T1 run of one environment whose w0 less the causal bound
// was in W0Causal, the interval it was judged by: its delay and the r
// and X of its first real sample, in ms, as analysis.json's firstSample
// has them.
type T1Run struct {
	RunID    string
	DelayMs  int
	RMs, XMs float64
	W0Causal oracle.Interval
}

// T1Pair compares the r of two T1 runs with different delays. LimitMs is
// B: the width of the two w0 intervals joined, plus t1SlackMs. XDiffMs
// is how far apart their X are; XOver, over t1SlackMs, says that B's
// premise failed.
type T1Pair struct {
	A, B                     string
	DiffMs, LimitMs, XDiffMs float64
	Over, XOver              bool
}

// t1Delays are T1's delays in ms, each run three times.
var t1Delays = []int{0, 200, 2000}

// T1Pairs compares every two runs whose delays differ, 27 pairs for
// three runs of each of three delays. A pair Over its limit means the
// analyzer or the premise behind the limit is wrong. stops say why the
// pairs prove nothing: a delay without its three runs, a run whose w0
// was void being left out by the caller, or an r not measured.
func T1Pairs(runs []T1Run) ([]T1Pair, []string) {
	var stops []string
	for _, d := range t1Delays {
		if n := len(slices.DeleteFunc(slices.Clone(runs), func(r T1Run) bool { return r.DelayMs != d })); n != 3 {
			stops = append(stops, fmt.Sprintf("%d runs with a delay of %d ms, want 3", n, d))
		}
	}
	var out []T1Pair
	for i, a := range runs {
		if !slices.Contains(t1Delays, a.DelayMs) {
			stops = append(stops, fmt.Sprintf("run %s: a delay of %d ms is not T1's", a.RunID, a.DelayMs))
		}
		if math.IsNaN(a.RMs) || math.IsInf(a.RMs, 0) {
			stops = append(stops, fmt.Sprintf("run %s: r was not measured", a.RunID))
		}
		for _, b := range runs[i+1:] {
			if a.DelayMs == b.DelayMs {
				continue
			}
			width := max(a.W0Causal.Hi, b.W0Causal.Hi) - min(a.W0Causal.Lo, b.W0Causal.Lo)
			p := T1Pair{A: a.RunID, B: b.RunID, DiffMs: math.Abs(a.RMs - b.RMs), LimitMs: width + t1SlackMs, XDiffMs: math.Abs(a.XMs - b.XMs)}
			p.Over, p.XOver = p.DiffMs > p.LimitMs, p.XDiffMs > t1SlackMs
			out = append(out, p)
		}
	}
	return out, stops
}
