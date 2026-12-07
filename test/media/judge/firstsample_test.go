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
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/judge"
)

// late returns a direction whose first packet arrives delay after 1 s
// from w0 and plays 40 ms after it arrives, like the rest, except that
// the third plays 10 ms sooner. A bracketed frame precedes them all.
func late(delay time.Duration) (align.Stream, []align.Placed) {
	var st align.Stream
	var ps []align.Placed
	ps = append(ps, align.Placed{Pkt: 0, Frame: 0, Method: align.Bracketed, Pos: 0, Lo: 0, Hi: 100})
	for k := range 4 {
		at := time.Second + delay + time.Duration(k)*20*time.Millisecond
		st.Pkts = append(st.Pkts, align.Pkt{At: t0.Add(at)})
		play := at + 40*time.Millisecond
		if k == 2 {
			play -= 10 * time.Millisecond
		}
		pos := int64(play / (125 * time.Microsecond))
		ps = append(ps,
			align.Placed{Pkt: k, Frame: 0, Method: align.Exact, Pos: pos, Lo: pos, Hi: pos},
			align.Placed{Pkt: k, Frame: 1, Method: align.Exact, Pos: pos + 80, Lo: pos + 80, Hi: pos + 80})
	}
	return st, ps
}

func TestFirstSample(t *testing.T) {
	for _, delay := range []time.Duration{0, 200 * time.Millisecond, 2000 * time.Millisecond} {
		st, ps := late(delay)
		c, _ := align.CausalBound(st, ps, t0)
		f, ok := judge.FirstSample(st, ps, t0, c)
		if !ok {
			t.Fatalf("delay %v: no first sample, want one", delay)
		}
		// r stays 40 ms; taking the WAV's start as the first RTP would
		// give 1040 ms plus the delay.
		if f.Pkt != 0 || f.R != 40*time.Millisecond || f.X != 10*time.Millisecond {
			t.Errorf("delay %v: %+v, want packet 0, r 40ms, x 10ms", delay, f)
		}
		if naive := time.Duration(f.Pos) * 125 * time.Microsecond; naive != time.Second+delay+40*time.Millisecond {
			t.Errorf("delay %v: position %v, want %v", delay, naive, time.Second+delay+40*time.Millisecond)
		}
		if f.R != c.W0MinusBound+f.X {
			t.Errorf("delay %v: r %v, want w0 - L %v plus x %v", delay, f.R, c.W0MinusBound, f.X)
		}
	}
}

// A correlated frame counts, and the frames' order in the slice does not.
func TestFirstSampleCorrelated(t *testing.T) {
	st, ps := late(0)
	ps[1].Method, ps[2].Method = align.Correlated, align.Correlated
	slices.Reverse(ps)
	c, _ := align.CausalBound(st, ps, t0)
	if f, ok := judge.FirstSample(st, ps, t0, c); !ok || f.Pkt != 0 || f.Pos != ps[len(ps)-2].Pos {
		t.Errorf("first sample %+v, want packet 0", f)
	}
}

func TestFirstSampleNone(t *testing.T) {
	st, _ := late(0)
	ps := []align.Placed{{Pkt: 0, Method: align.Bracketed, Pos: 10, Lo: 0, Hi: 20}}
	c, _ := align.CausalBound(st, ps, t0)
	if _, ok := judge.FirstSample(st, ps, t0, c); ok {
		t.Error("a first sample from bracketed frames alone, want none")
	}
}
