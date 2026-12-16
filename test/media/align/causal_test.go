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

package align_test

import (
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
)

const ms = time.Millisecond

// arrivals returns a stream whose packets arrive at t0 plus each offset.
func arrivals(offsets ...time.Duration) align.Stream {
	var s align.Stream
	for _, d := range offsets {
		s.Pkts = append(s.Pkts, align.Pkt{At: t0.Add(d)})
	}
	return s
}

func exactAt(pkt int, pos int64) []align.Placed {
	return []align.Placed{
		{Pkt: pkt, Frame: 0, Method: align.Exact, Pos: pos, Lo: pos, Hi: pos},
		{Pkt: pkt, Frame: 1, Method: align.Exact, Pos: pos + 80, Lo: pos + 80, Hi: pos + 80},
	}
}

func TestFirstRTPOffset(t *testing.T) {
	w0 := t0.Add(-1979 * ms)
	c, _ := align.CausalBound(arrivals(0, 20*ms), nil, w0)
	if !c.HasFirstRTP || c.FirstRTPOffset != 1979*ms {
		t.Errorf("first RTP offset = %v, %v, want 1979ms", c.FirstRTPOffset, c.HasFirstRTP)
	}
	if c, _ := align.CausalBound(align.Stream{}, nil, w0); c.HasFirstRTP {
		t.Errorf("no packets: first RTP offset %v, want none", c.FirstRTPOffset)
	}
}

func TestCausalBound(t *testing.T) {
	// Arrival minus position: 10, 10 and 8 ms.
	s := arrivals(10*ms, 30*ms, 48*ms)
	ps := append(append(exactAt(0, 0), exactAt(1, 160)...), exactAt(2, 320)...)
	ps[4].Method, ps[5].Method = align.Correlated, align.Correlated
	c, ok := align.CausalBound(s, ps, t0.Add(15*ms))
	if !ok || !c.Bound.Equal(t0.Add(10*ms)) || c.W0MinusBound != 5*ms {
		t.Errorf("bound = %+v, %v, want t0+10ms and w0 5ms after it", c, ok)
	}

	// A correlated frame bounds too.
	ps[0].Method, ps[1].Method = align.Correlated, align.Correlated
	if c, ok := align.CausalBound(arrivals(12*ms, 30*ms, 48*ms), ps, t0.Add(15*ms)); !ok || !c.Bound.Equal(t0.Add(12*ms)) {
		t.Errorf("correlated first packet: bound = %+v, %v, want t0+12ms", c, ok)
	}

	// A frame placed alone bounds by its own position.
	half := exactAt(0, 0)[1:]
	if c, ok := align.CausalBound(s, half, t0); !ok || !c.Bound.Equal(t0) {
		t.Errorf("second frame alone: bound = %+v, %v, want t0", c, ok)
	}
	if c, ok := align.CausalBound(s, nil, t0); ok {
		t.Errorf("nothing placed: bound = %+v, want none", c)
	}
}

// A bracketed frame's position may be off by its bracket, which would
// raise the bound; it does not count, nor does an unplaced one.
func TestCausalIgnoresBracket(t *testing.T) {
	s := arrivals(10*ms, 500*ms, 600*ms)
	ps := append(exactAt(0, 0),
		align.Placed{Pkt: 1, Method: align.Bracketed, Pos: 160, Lo: 80, Hi: 4000},
		align.Placed{Pkt: 2, Method: align.Unplaced, Pos: -1, Lo: -1, Hi: -1})
	if c, ok := align.CausalBound(s, ps, t0.Add(15*ms)); !ok || !c.Bound.Equal(t0.Add(10*ms)) {
		t.Errorf("bound = %+v, %v, want t0+10ms", c, ok)
	}
}

// A late callback puts w0 before the bound: the recording starts at t0, a
// packet arrives at 1003 ms and the callback that runs at 1007 ms writes it
// at its nominal position, 1000 ms.
func TestW0BeforeBound(t *testing.T) {
	c, ok := align.CausalBound(arrivals(1003*ms), exactAt(0, 8000), t0)
	if !ok || c.W0MinusBound != -3*ms {
		t.Errorf("w0 minus bound = %v, %v, want -3ms", c.W0MinusBound, ok)
	}
	lo, hi := -1300*time.Microsecond, 17100*time.Microsecond
	if c.Within(lo, hi) {
		t.Errorf("within [%v, %v], want not", lo, hi)
	}
	if !c.Within(-3*ms, hi) {
		t.Errorf("not within [-3ms, %v], want within", hi)
	}
}

// w0 moved by 50 ms either way falls outside the accepted interval.
func TestW0Shift(t *testing.T) {
	s := arrivals(10*ms, 30*ms)
	ps := append(exactAt(0, 0), exactAt(1, 160)...)
	lo, hi := -1300*time.Microsecond, 17100*time.Microsecond
	for _, c := range []struct {
		w0 time.Duration
		ok bool
	}{
		{15 * ms, true},
		{65 * ms, false},
		{-35 * ms, false},
		{10*ms + lo, true},
		{10*ms + hi, true},
		{10*ms + lo - time.Microsecond, false},
		{10*ms + hi + time.Microsecond, false},
	} {
		cb, _ := align.CausalBound(s, ps, t0.Add(c.w0))
		if cb.W0MinusBound != c.w0-10*ms {
			t.Errorf("w0 at t0 plus %v: w0 minus bound %v, want it signed, %v", c.w0, cb.W0MinusBound, c.w0-10*ms)
		}
		if got := cb.Within(lo, hi); got != c.ok {
			t.Errorf("w0 at t0 plus %v: within %v, want %v (%+v)", c.w0, got, c.ok, cb)
		}
	}
	if cb, _ := align.CausalBound(s, nil, t0); cb.Within(lo, hi) {
		t.Error("no bound: within, want not")
	}
}
