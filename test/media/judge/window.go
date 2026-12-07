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

import "github.com/thc1006/dra-voip/test/media/anchors"

// The PASS window runs from a second after the call connects to half a
// second before the first BYE, in ns.
const (
	passAfterConnect = 1_000_000_000
	passBeforeBYE    = 500_000_000
)

// Event is a moment on the main time line, or an interval such as an
// injection's, from Min to Max ns.
type Event struct{ Min, Max int64 }

// At returns the event at t.
func At(t int64) Event { return Event{t, t} }

// InWAV is where an event falls in a recording: the recorder had taken in
// at least Lo frames and at most Hi when it happened.
type InWAV struct {
	Event  Event
	Lo, Hi anchors.Bound
}

// ToWAV bounds ev in a recording of frameCount frames whose polls gave r.
// The lower bound is ordered against ev.Min and the upper against ev.Max.
// epsilon bounds the offset of the polls' clock from the main time line.
// Callers check r.Void first: void anchors bound nothing.
func ToWAV(r anchors.Result, ev Event, epsilon, frameCount int64) InWAV {
	lo, hi := anchors.EventBounds(r, ev.Min, ev.Max, epsilon, frameCount)
	return InWAV{Event: ev, Lo: lo, Hi: hi}
}

// Span is the WAV frames from From up to, not including, To.
type Span struct{ From, To int64 }

// Window is a judgment window in a recording and the events that end it.
type Window struct {
	Span
	Start, End InWAV
}

// Between returns the window from start to end. It starts at the upper
// bound of start and ends at the lower bound of end, so the cells between
// an event's bounds stay out of it. ok is false if it is empty.
func Between(start, end InWAV) (w Window, ok bool) {
	w = Window{Span: Span{start.Hi.Frames, end.Lo.Frames}, Start: start, End: end}
	return w, w.From < w.To
}

// PassWindow returns the PASS window of a call that connected at connect
// and saw its first BYE at bye, ns on the main time line. There is none
// if the anchors are void.
func PassWindow(r anchors.Result, connect, bye, epsilon, frameCount int64) (Window, bool) {
	if r.Void != "" {
		return Window{}, false
	}
	return Between(ToWAV(r, At(connect+passAfterConnect), epsilon, frameCount),
		ToWAV(r, At(bye-passBeforeBYE), epsilon, frameCount))
}
