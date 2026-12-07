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

package judge

import (
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
)

// FirstReal is the first sample of a recording that came from the peer,
// for self-test T1. R is how much later it played than its packet
// arrived: its time in the recording less the arrival less w0. X is the
// part of R above the smallest such delay of the placed frames, so R is
// w0 less the causal bound, plus X.
type FirstReal struct {
	// Pkt indexes the stream's packet that carried it; Pos is its frame.
	Pkt  int
	Pos  int64
	R, X time.Duration
}

// FirstSample returns the earliest frame of recv placed by exact match or
// correlation, and its R and X; c is recv's causal bound. Bracketed
// frames do not count: what plays before the first packet is not the
// peer's sound. It is false when no frame was placed so.
func FirstSample(recv align.Stream, placed []align.Placed, w0 time.Time, c align.Causal) (FirstReal, bool) {
	first := -1
	for i, p := range placed {
		if p.Method != align.Exact && p.Method != align.Correlated {
			continue
		}
		if first < 0 || p.Pos < placed[first].Pos {
			first = i
		}
	}
	if first < 0 {
		return FirstReal{}, false
	}
	p := placed[first]
	played := time.Duration(p.Pos * frameNs)
	arrived := recv.Pkts[p.Pkt].At
	return FirstReal{
		Pkt: p.Pkt,
		Pos: p.Pos,
		R:   played - arrived.Sub(w0),
		X:   c.Bound.Sub(arrived) + played,
	}, true
}
