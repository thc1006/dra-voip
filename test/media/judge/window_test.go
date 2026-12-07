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

package judge_test

import (
	"testing"

	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/judge"
)

const ms = int64(1_000_000)

// batches returns n ordinary anchors, one batch of 1920 frames every 240 ms:
// anchor k is polled from 3 ms before k*240 ms to 3 ms after.
func batches(n int) anchors.Result {
	var r anchors.Result
	for k := int64(1); k <= int64(n); k++ {
		t := k * 240 * ms
		r.Ordinary = append(r.Ordinary, anchors.Anchor{
			Index:  int(k),
			Prev:   anchors.Read{Start: t - 3*ms, End: t - 2*ms, Size: 44 + 3840*(k-1)},
			At:     anchors.Read{Start: t + 2*ms, End: t + 3*ms, Size: 44 + 3840*k},
			Frames: 1920 * k,
		})
	}
	return r
}

// TestWindowEdges puts the PASS window's ends exactly on anchor readings.
// A reading equal to the event does not order the anchor against it, so
// the next anchor out bounds the window.
func TestWindowEdges(t *testing.T) {
	r := batches(30)
	const frameCount = 1920 * 31
	for _, tc := range []struct {
		name         string
		connect, bye int64
		from, to     int64
		fromAt, toAt int // anchor numbers
	}{
		{"on readings", 197 * ms, 5303 * ms, 1920*6 + 160, 1920 * 19, 6, 19},
		{"inside readings", 197*ms - 1, 5303*ms + 1, 1920*5 + 160, 1920 * 20, 5, 20},
	} {
		w, ok := judge.PassWindow(r, tc.connect, tc.bye, 0, frameCount)
		if !ok || w.From != tc.from || w.To != tc.to {
			t.Errorf("%s: window [%d, %d) ok %v, want [%d, %d)", tc.name, w.From, w.To, ok, tc.from, tc.to)
			continue
		}
		if w.Start.Hi.Anchor.Index != tc.fromAt || w.End.Lo.Anchor.Index != tc.toAt {
			t.Errorf("%s: anchors %d and %d, want %d and %d", tc.name,
				w.Start.Hi.Anchor.Index, w.End.Lo.Anchor.Index, tc.fromAt, tc.toAt)
		}
		if w.Start.Event != judge.At(tc.connect+1000*ms) || w.End.Event != judge.At(tc.bye-500*ms) {
			t.Errorf("%s: events %+v and %+v", tc.name, w.Start.Event, w.End.Event)
		}
	}
}

// TestWindowEpsilon widens the comparison by the polls' clock offset: an
// anchor read within epsilon of the event no longer bounds it.
func TestWindowEpsilon(t *testing.T) {
	r := batches(30)
	w, ok := judge.PassWindow(r, 197*ms-2*ms, 5303*ms+2*ms, 5*ms, 1920*31)
	if !ok || w.From != 1920*6+160 || w.To != 1920*19 {
		t.Errorf("window [%d, %d) ok %v, want [%d, %d)", w.From, w.To, ok, 1920*6+160, 1920*19)
	}
}

// TestEventPointAndInterval bounds an interval event below by its start and
// above by its end.
func TestEventPointAndInterval(t *testing.T) {
	r := batches(10)
	const frameCount = 1920 * 11
	ev := judge.Event{Min: 724 * ms, Max: 1195 * ms}
	got := judge.ToWAV(r, ev, 0, frameCount)
	if got.Lo.Frames != 1920*3 || got.Hi.Frames != 1920*5+160 {
		t.Errorf("interval: [%d, %d], want [%d, %d]", got.Lo.Frames, got.Hi.Frames, 1920*3, 1920*5+160)
	}
	pt := judge.ToWAV(r, judge.At(ev.Min), 0, frameCount)
	if pt.Lo.Frames != 1920*3 || pt.Hi.Frames != 1920*4+160 {
		t.Errorf("point: [%d, %d], want [%d, %d]", pt.Lo.Frames, pt.Hi.Frames, 1920*3, 1920*4+160)
	}
	early := judge.ToWAV(r, judge.At(100*ms), 0, frameCount)
	if early.Lo.Frames != 0 || early.Lo.Anchor != nil {
		t.Errorf("before the first anchor: lower %+v, want 0 and no anchor", early.Lo)
	}
	late := judge.ToWAV(r, judge.At(2500*ms), 0, frameCount)
	if late.Hi.Frames != frameCount || late.Hi.Anchor != nil {
		t.Errorf("after the last anchor: upper %+v, want the frame count and no anchor", late.Hi)
	}
}

// TestWindowEmpty finds no window when the bounds cross, no anchor bounds
// the call or the anchors are void.
func TestWindowEmpty(t *testing.T) {
	if w, ok := judge.PassWindow(batches(10), 0, 1600*ms, 0, 1920*11); ok {
		t.Errorf("short call: window [%d, %d), want none", w.From, w.To)
	}
	if w, ok := judge.PassWindow(anchors.Result{Void: "no anchor"}, 0, 20000*ms, 0, 160000); ok {
		t.Errorf("no anchor: window [%d, %d), want none", w.From, w.To)
	}
	void := batches(30)
	void.Void = "two mid-batch reads between anchors"
	if w, ok := judge.PassWindow(void, 197*ms, 5303*ms, 0, 1920*31); ok {
		t.Errorf("void anchors: window [%d, %d), want none", w.From, w.To)
	}
	start := judge.InWAV{Hi: anchors.Bound{Frames: 100}}
	end := judge.InWAV{Lo: anchors.Bound{Frames: 100}}
	if w, ok := judge.Between(start, end); ok {
		t.Errorf("bounds meet: window [%d, %d), want none", w.From, w.To)
	}
}
