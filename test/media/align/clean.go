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

import (
	"time"

	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/grid"
)

// CleanMismatch returns, in order, the packets of recv, a direction of a
// clean call, that the recording does not hold sample for sample: a
// packet not of two frames, or with a frame placed other than by exact
// match. Four kinds of frame are not required: those of the packets at
// the start that the jitter buffer dropped, before the first packet with
// a placed frame and among the first maxDropped, the most it holds; those
// of a packet among the first maxDropped, earlier in sequence than that
// packet and with no frame placed by exact match or correlation, which
// pjmedia drops in RTP source probation or as too late to play;
// the second frame of the last packet; and a frame that may lie within a
// bridge period of an event in jb, when pjsua logged an empty jitter
// buffer or a lost frame. r bounds each event in the recording of
// frameCount frames (anchors.EventBounds), not w0 and a fixed rate: a
// late callback that catches up would misplace it. Callers check r.Void
// first.
func CleanMismatch(recv Stream, placed []Placed, r anchors.Result, jb []time.Time, epsilon, frameCount int64, maxDropped int) []int {
	// A bridge period, 20 ms, is one packet.
	const period = 2 * frameSamples
	var near []grid.Span
	for _, t := range jb {
		lo, hi := anchors.EventBounds(r, t.UnixNano(), t.UnixNano(), epsilon, frameCount)
		near = append(near, grid.Span{From: lo.Frames - period, To: hi.Frames + period})
	}
	first := -1
	for _, p := range placed {
		if p.Pos >= 0 && (first < 0 || p.Pkt < first) {
			first = p.Pkt
		}
	}
	dropped := min(first, maxDropped)
	played := make([]bool, len(recv.Pkts))
	for _, p := range placed {
		played[p.Pkt] = played[p.Pkt] || p.Method == Exact || p.Method == Correlated
	}
	tooLate := func(p Placed) bool {
		return first >= 0 && p.Pkt < maxDropped && !played[p.Pkt] && int16(recv.Pkts[p.Pkt].Seq-recv.Pkts[first].Seq) < 0
	}
	bad := make([]bool, len(recv.Pkts))
	for i, p := range recv.Pkts {
		bad[i] = len(p.Samples) != 2*frameSamples
	}
	last := len(recv.Pkts) - 1
	for _, p := range placed {
		if p.Method == Exact || p.Pkt < dropped || tooLate(p) || p.Pkt == last && p.Frame == 1 || nearEvent(p, near) {
			continue
		}
		bad[p.Pkt] = true
	}
	var out []int
	for i, b := range bad {
		if b {
			out = append(out, i)
		}
	}
	return out
}

// nearEvent reports whether frame p may lie in one of the spans.
func nearEvent(p Placed, spans []grid.Span) bool {
	for _, s := range spans {
		if p.Pos >= 0 && p.Lo < s.To && p.Hi+frameSamples > s.From {
			return true
		}
	}
	return false
}
