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
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/judge"
)

// frameNs is one frame at 8 kHz.
const frameNs = ms / 8

// derivedJB is the derived jitter buffer delay in frames.
var derivedJB = frames8k(int64(media.JBMaxMs + media.WSOLADelayMs + media.FrameMs))

// TestDelayClean measures delays in a clean call, where batch 20 is written
// at 4820 ms and batch 21 at 5060 ms. A delay of 450 ms is under the
// derived 515 ms, but a packet arriving 100 ms after an anchor may have
// played up to 550 ms after it, so it maybe exceeds.
func TestDelayClean(t *testing.T) {
	r, frameCount := recorder{calls: 1500}.anchors()
	at := func(a, delay int64) judge.LastPacket {
		f := a/frameNs + frames8k(delay)
		return judge.LastPacket{Arrival: a, Placed: true, Lo: f, Hi: f}
	}
	for _, tc := range []struct {
		name           string
		p              judge.LastPacket
		exceeds, maybe bool
	}{
		{"450 ms, 2 ms after an anchor", at(4822*ms, 450), false, false},
		{"450 ms, 100 ms after an anchor", at(4920*ms+ms/2, 450), false, true},
		{"800 ms", at(4920*ms+ms/2, 800), true, true},
	} {
		d := judge.CheckDelay(r, tc.p, frameCount, media, judge.Clocks{})
		if d.Exceeds != tc.exceeds || d.Maybe != tc.maybe {
			t.Errorf("%s: %+v, want exceeds %v, maybe %v (derived %d)", tc.name, d, tc.exceeds, tc.maybe, derivedJB)
		}
	}
	p := at(4920*ms+ms/2, 450)
	p.Lo -= 100
	if d := judge.CheckDelay(r, p, frameCount, media, judge.Clocks{}); d.Least != 42964-100-(1920*21+160)-160 || d.Most != 42964-1920*20 {
		t.Errorf("bracketed: %+v, want the earlier end in Least and the later in Most", d)
	}
}

// TestDelayStopped stops pjsua for 300 ms from 5 ms before batch 20's
// callback. A packet arrives in the stop and, with the jitter buffer at
// its 500 ms most, plays only after the catch-up: the anchors must not
// show a delay over the derived one, but callbacks only late leave the
// packet in time.
func TestDelayStopped(t *testing.T) {
	for _, whole := range []bool{true, false} {
		s := recorder{calls: 1500, stops: []stop{{4815 * ms, 5115*ms + ms/2, whole}}}
		r, frameCount := s.anchors()
		f := s.playedAt(4965*ms, int64(media.JBMaxMs)/20)
		p := judge.LastPacket{Arrival: 4965 * ms, Placed: true, Lo: f, Hi: f}
		if d := judge.CheckDelay(r, p, frameCount, media, judge.Clocks{}); d.Exceeds {
			t.Errorf("whole %v: %+v exceeds the derived %d", whole, d, derivedJB)
		}
	}
}

// TestDelayUnderThreshold measures a 520 ms delay, over the derived 515 ms
// by less than the anchors can tell, under the stalls of stalls that keep
// every anchor gap within the threshold. Its packet arrives at 10007 ms or 2
// ms into the first stalled batch write; the delay may exceed, and is not
// shown to.
func TestDelayUnderThreshold(t *testing.T) {
	const deadline = 10*1000*ms + 7*ms
	for _, whole := range []bool{false, true} {
		st := stalls(deadline, whole)
		for _, name := range []string{"10 ms", "batch staircase"} {
			s := recorder{calls: 1500, stops: st[name]}
			r, frameCount := s.anchors()
			for _, a := range []int64{deadline, 10102 * ms} {
				f := s.playedAt(a, 26)
				p := judge.LastPacket{Arrival: a, Placed: true, Lo: f, Hi: f}
				if d := judge.CheckDelay(r, p, frameCount, media, judge.Clocks{}); !d.Maybe || d.Exceeds {
					t.Errorf("%s, whole %v, arrival %d: %+v, want maybe and not exceeds", name, whole, a, d)
				}
			}
		}
	}
}

// TestTailVoid voids a derived tail once the direction's own measured
// delay exceeded the derived one, and says for which packet and by how
// much.
func TestTailVoid(t *testing.T) {
	over := judge.Delay{Least: 4300, Most: 4500, Derived: 4120, Exceeds: true, Maybe: true}
	want := []string{"derivation/tail-bound-exceeded: a jitter buffer delay of at least 4300 frames (537.5 ms) for packet 7, over the derived 4120 (515 ms)"}
	if got := (judge.Tail{Derived: true}).Void(over, 7); !slices.Equal(got, want) {
		t.Errorf("derived after an excess: %q, want %q", got, want)
	}
	for _, tc := range []struct {
		tail judge.Tail
		d    judge.Delay
	}{{judge.Tail{Derived: true}, judge.Delay{Least: 4000, Derived: 4120}}, {judge.Tail{}, over}} {
		if got := tc.tail.Void(tc.d, 7); got != nil {
			t.Errorf("%+v, %+v: %q, want none", tc.tail, tc.d, got)
		}
	}
}

// TestDelayBoundaries puts each bound at the derived delay and a frame
// over it: only over counts.
func TestDelayBoundaries(t *testing.T) {
	r, frameCount := recorder{calls: 1500}.anchors()
	least := func(over int64) judge.LastPacket {
		// The first anchor after 4920.5 ms holds 1920*21 frames, lag 1.
		f := 1920*21 + 160 + 160 + derivedJB + over
		return judge.LastPacket{Arrival: 4920*ms + ms/2, Placed: true, Lo: f, Hi: f}
	}
	most := func(over int64) judge.LastPacket {
		// The last anchor before 4822 ms holds 1920*20 frames.
		f := 1920*20 + derivedJB + over
		return judge.LastPacket{Arrival: 4822 * ms, Placed: true, Lo: f, Hi: f}
	}
	for _, tc := range []struct {
		name           string
		p              judge.LastPacket
		exceeds, maybe bool
	}{
		{"least at the derived delay", least(0), false, true},
		{"least a frame over", least(1), true, true},
		{"most at the derived delay", most(0), false, false},
		{"most a frame over", most(1), false, true},
		{"most 60 frames under", most(-60), false, false},
	} {
		d := judge.CheckDelay(r, tc.p, frameCount, media, judge.Clocks{})
		if d.Exceeds != tc.exceeds || d.Maybe != tc.maybe {
			t.Errorf("%s: %+v, want exceeds %v, maybe %v", tc.name, d, tc.exceeds, tc.maybe)
		}
	}
}

// TestDelayEpsilon orders the arrival against the polls with epsilon on a
// VM's clock: anchor 20, read from 4816 ms, is within 3 ms of an arrival
// at 4814 ms and no longer bounds it.
func TestDelayEpsilon(t *testing.T) {
	r, frameCount := recorder{calls: 1500}.anchors()
	f := 1920*20 + 160 + 160 + derivedJB + 1
	p := judge.LastPacket{Arrival: 4814 * ms, Placed: true, Lo: f, Hi: f}
	if d := judge.CheckDelay(r, p, frameCount, media, judge.Clocks{EpsilonRel: 3 * ms}); !d.Exceeds {
		t.Errorf("one clock: %+v, want exceeds by anchor 20", d)
	}
	if d := judge.CheckDelay(r, p, frameCount, media, judge.Clocks{VM: true, EpsilonRel: 3 * ms}); d.Exceeds {
		t.Errorf("VM clock: %+v, want anchor 21 and no excess", d)
	}
}
