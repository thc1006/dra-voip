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

package anchors

// framesPerCallback is the 20 ms the bridge hands the recorder per tick.
const framesPerCallback = 160

// Span is a range of ns.
type Span struct {
	Lower, Upper int64
}

// Gap bounds the time between the writes of a and b, adjacent ordinary
// anchors with a first.
func Gap(a, b Anchor) Span {
	return Span{Lower: b.Prev.Start - a.At.End, Upper: b.At.End - a.Prev.Start}
}

// Bound is a frame count and the anchor that gives it, nil if none does.
type Bound struct {
	Frames int64
	Anchor *Anchor
}

// EventBounds bounds the frames the recorder had taken in when an event
// happened between eMin and eMax, ns on the main timeline. epsilon bounds
// the offset of the polls' clock from that timeline. Each bound only orders
// an anchor against the event; it never turns time into frames. lo is the
// frames in the file at the last anchor polled before the event; hi is the
// first anchor whose batch was written after it, plus the 160 frames the
// writing callback adds, or frameCount if there is none.
func EventBounds(r Result, eMin, eMax, epsilon, frameCount int64) (lo, hi Bound) {
	hi.Frames = frameCount
	for i := range r.Ordinary {
		a := &r.Ordinary[i]
		if a.At.End+epsilon < eMin {
			lo = Bound{Frames: a.Frames, Anchor: a}
		}
		if hi.Anchor == nil && a.Prev.Start-epsilon > eMax {
			hi = Bound{Frames: a.Frames + framesPerCallback, Anchor: a}
		}
	}
	return lo, hi
}
