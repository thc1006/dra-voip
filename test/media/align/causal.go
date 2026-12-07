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

package align

import "time"

// sampleTime is the recording time of one sample at 8 kHz.
const sampleTime = time.Second / 8000

// Causal checks a direction's w0 against the arrival of its placed frames.
type Causal struct {
	// Bound is the latest capture time minus nominal recording time (the
	// position at 8 kHz) over the frames placed by exact match or
	// correlation. No sample is recorded before it arrives, so while the
	// recorder keeps its nominal rate w0 is no earlier than Bound. A late
	// bridge callback that catches up breaks that, so W0MinusBound is
	// signed and only checked against a calibrated interval; it checks the
	// log's w0 and places no event, which the recording anchors do.
	// Bracketed frames do not count, as their error could raise it.
	Bound        time.Time
	HasBound     bool
	W0MinusBound time.Duration
	// FirstRTPOffset is the stream's first capture time minus w0, how far
	// the recording's time axis is shifted.
	FirstRTPOffset time.Duration
	HasFirstRTP    bool
}

// CausalBound returns Bound and W0MinusBound for recv's placed frames,
// and whether any frame gives a bound.
func CausalBound(recv Stream, placed []Placed, w0 time.Time) (Causal, bool) {
	var c Causal
	if len(recv.Pkts) > 0 {
		c.FirstRTPOffset, c.HasFirstRTP = recv.Pkts[0].At.Sub(w0), true
	}
	for _, p := range placed {
		if p.Method != Exact && p.Method != Correlated {
			continue
		}
		b := recv.Pkts[p.Pkt].At.Add(-time.Duration(p.Pos) * sampleTime)
		if !c.HasBound || b.After(c.Bound) {
			c.Bound, c.HasBound = b, true
		}
	}
	if c.HasBound {
		c.W0MinusBound = w0.Sub(c.Bound)
	}
	return c, c.HasBound
}

// Within reports whether w0 minus the bound is from lo to hi. Without a
// bound it is false, so check HasBound first: a direction with no placed
// frame is not timed at all, which is not w0 out of tolerance.
func (c Causal) Within(lo, hi time.Duration) bool {
	return c.HasBound && c.W0MinusBound >= lo && c.W0MinusBound <= hi
}
