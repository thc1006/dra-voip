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

package g0b

import (
	"math"
	"time"

	"github.com/thc1006/dra-voip/test/media/clock"
)

// The pre-run window: after 50 probes of warm-up, 10 s of probes by the
// host's t1.
const (
	warmupProbes = 50
	preRunSpan   = 10 * time.Second
)

// PreRunResult is the pre-run check of one clock VM: the host's t1 of the
// first and last probe of its window, the probes before it and those
// evaluated in it, and the largest ε_rel. Reason is why the run must not
// start, empty when it may.
type PreRunResult struct {
	VM                string
	From, To          HostNS
	Warmup, Evaluated int
	EpsilonMs         float64
	Reason            string
}

// window picks the pre-run window of ps: from the probe startProbe gives
// to the first answered probe at least 10 s after it by the host's t1, so
// that the window spans 10 s. last is the window's last answered probe,
// -1 without a start; filled tells whether that probe has come.
func window(ps []clock.Probe) (r PreRunResult, last int, filled bool) {
	start := startProbe(ps)
	if start < 0 {
		return r, -1, false
	}
	end := ps[start].T1 + int64(preRunSpan)
	r.Warmup, r.From, last = start, HostNS(ps[start].T1), start
	for i := start; i < len(ps) && !filled; i++ {
		if !ps[i].Lost {
			r.Evaluated, last, filled = r.Evaluated+1, i, ps[i].T1 >= end
		}
	}
	r.To = HostNS(ps[last].T1)
	return r, last, filled
}

// startProbe is the first answered probe after the warm-up that some
// answered probe before it answered no later, on the VM's clock, than it
// arrived: its t3 is not after this one's t2.
func startProbe(ps []clock.Probe) int {
	minT3 := int64(math.MaxInt64)
	for i, q := range ps {
		if q.Lost {
			continue
		}
		if i >= warmupProbes && minT3 <= q.T2 {
			return i
		}
		minT3 = min(minT3, q.T3)
	}
	return -1
}
