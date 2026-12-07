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
	"fmt"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/judge"
)

const tick = 20 * ms

// stop holds pjsua's callbacks scheduled in [from, to). They run at to,
// back to back. In a whole stop the process is stopped, so a packet that
// arrives in it goes into the jitter buffer only after them.
type stop struct {
	from, to int64
	whole    bool
}

// recorder simulates pjsua's recorder and wavpoll: callback k, from 1,
// is scheduled at k ticks; callback 12n+1 writes batch n of 1920 frames;
// the file is closed with a partial batch after callback calls. Polls
// start every 5 ms, 1 ms off the ticks, and take 0.1 ms.
type recorder struct {
	calls int64
	stops []stop
}

func (s recorder) runAt(k int64) int64 {
	t := k * tick
	for _, st := range s.stops {
		if t >= st.from && t < st.to {
			return st.to
		}
	}
	return t
}

func (s recorder) anchors() (anchors.Result, int64) {
	end := s.runAt(s.calls) + 10*ms
	size := func(t int64) int64 {
		var n int64
		for k := int64(13); k <= s.calls; k += 12 {
			if s.runAt(k) <= t {
				n++
			}
		}
		switch {
		case t >= end:
			return 44 + 3840*n + 320
		case n == 0:
			return 0
		}
		return 44 + 3840*n
	}
	var reads []anchors.Read
	for at := ms; at < end+20*ms; at += 5 * ms {
		reads = append(reads, anchors.Read{Start: at, End: at + ms/10, Size: size(at)})
	}
	return anchors.Find(reads, 0), s.calls * 160
}

// playedAt returns the frame where a packet that arrived at a starts to
// play with a jitter buffer delay of jb callbacks.
func (s recorder) playedAt(a, jb int64) int64 {
	k := int64(1)
	for s.runAt(k) <= a {
		k++
	}
	for _, st := range s.stops {
		if st.whole && a >= st.from && a < st.to {
			for k*tick < st.to {
				k++
			}
		}
	}
	return (k + jb - 1) * 160
}

// TestTailDerivedFromConstants checks the sum of the derived terms, 776 ms
// with the G0 pjmedia values, and the lag of one callback of a clean call.
func TestTailDerivedFromConstants(t *testing.T) {
	r := batches(30)
	got := judge.DerivedTail(r, 2000*ms, 20*ms, 1920*31, media, judge.Clocks{})
	// The deadline at 2020 ms is first ordered by anchor 9, read from 2157 ms.
	sum := int64(media.JBMaxMs + media.WSOLADelayMs + media.FrameMs + media.PLCMaxMs + media.BridgePtimeMs + 1)
	if sum != 776 {
		t.Fatalf("derived terms %d ms, want 776", sum)
	}
	if want := 1920*9 + 160 + frames8k(sum) + 160; !got.Derived || got.Frame != want || got.Lag != 1 || got.Anchor.Anchor.Index != 9 {
		t.Errorf("tail %+v, want frame %d from anchor 9 with a lag of 1", got, want)
	}
	late := judge.DerivedTail(r, 7300*ms, 20*ms, 1920*31, media, judge.Clocks{})
	if want := 1920*31 + frames8k(sum); late.Frame != want || late.Lag != 0 {
		t.Errorf("no anchor after the deadline: tail %+v, want frame %d", late, want)
	}
	vm := judge.DerivedTail(r, 2000*ms, 155*ms, 1920*31, media, judge.Clocks{VM: true, EpsilonRel: 3 * ms})
	if want := 1920*10 + 160 + frames8k(sum) + 160; vm.Frame != want {
		t.Errorf("deadline 2155 ms within epsilon of anchor 9: tail %d, want %d from anchor 10", vm.Frame, want)
	}
}

// TestTailFallsBack derives the tail when the last packet is not placed or
// its bracket is too wide.
func TestTailFallsBack(t *testing.T) {
	r := batches(30)
	derived := judge.DerivedTail(r, 2000*ms, 20*ms, 1920*31, media, judge.Clocks{})
	for _, tc := range []struct {
		name    string
		p       judge.LastPacket
		derived bool
	}{
		{"placed", judge.LastPacket{Arrival: 1900 * ms, Placed: true, Lo: 12000, Hi: 12000}, false},
		{"bracket at the tolerance", judge.LastPacket{Arrival: 1900 * ms, Placed: true, Lo: 12000, Hi: 12000 + frames8k(150)}, false},
		{"bracket too wide", judge.LastPacket{Arrival: 1900 * ms, Placed: true, Lo: 12000, Hi: 12000 + frames8k(150) + 1}, true},
		{"not placed", judge.LastPacket{Arrival: 1900 * ms}, true},
	} {
		got := judge.NegativeStart(r, tc.p, 2000*ms, 20*ms, 1920*31, 150*ms, media, judge.Clocks{})
		want := judge.Tail{Frame: judge.MeasuredTail(tc.p, 2000*ms, 20*ms, media, judge.Clocks{})}
		if tc.derived {
			want = derived
		}
		if got != want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, want)
		}
	}
}

// widest returns the largest upper bound of a gap between adjacent anchors.
func widest(r anchors.Result) int64 {
	var w int64
	for i := 1; i < len(r.Ordinary); i++ {
		w = max(w, anchors.Gap(r.Ordinary[i-1], r.Ordinary[i]).Upper)
	}
	return w
}

// stalls returns the stalls of the stall tests around a deadline: one of
// 10 ms and one of 400 ms from 3 ms before it; eight that delay the batch
// writes after it by 5 ms, 10 ms and so on to 40 ms, each anchor gap at
// most the anchor threshold; and eight from 200 ms, each 5.5 ms longer,
// from 3 ms before it with 40 ms between them.
func stalls(deadline int64, whole bool) map[string][]stop {
	var batch, long []stop
	k := deadline/tick + 1
	for k%12 != 1 {
		k++
	}
	for i := range int64(8) {
		at := (k + 12*i) * tick
		batch = append(batch, stop{at, at + (i+1)*5*ms, whole})
	}
	from := deadline - 3*ms
	for i := range int64(8) {
		d := 200*ms + i*11*ms/2
		long = append(long, stop{from, from + d, whole})
		from += d + 40*ms
	}
	return map[string][]stop{
		"10 ms":           {{deadline - 3*ms, deadline + 7*ms, whole}},
		"400 ms":          {{deadline - 3*ms, deadline + 397*ms, whole}},
		"batch staircase": batch,
		"long staircase":  long,
	}
}

// TestTailDerivedStalls puts the stalls of stalls around the deadline,
// with callbacks only late or the whole process stopped. A legal packet
// arriving at the deadline or just before it, with the longest jitter
// buffer delay, plays and fills with PLC before the derived tail.
func TestTailDerivedStalls(t *testing.T) {
	const deadline = 10*1000*ms + 7*ms
	// The anchor threshold is the widest gap of a clean call plus 5 ms.
	clean, _ := recorder{calls: 1500}.anchors()
	threshold := widest(clean) + 5*ms
	cases := map[string][]stop{"clean": nil}
	for _, whole := range []bool{false, true} {
		for name, st := range stalls(deadline, whole) {
			cases[fmt.Sprintf("%s, whole %v", name, whole)] = st
		}
	}
	for name, st := range cases {
		s := recorder{calls: 1500, stops: st}
		r, frameCount := s.anchors()
		if r.Void != "" {
			t.Fatalf("%s: anchors void: %s", name, r.Void)
		}
		if strings.HasPrefix(name, "batch") || strings.HasPrefix(name, "10 ms") {
			if w := widest(r); w > threshold {
				t.Errorf("%s: anchor gap up to %d ns, over the threshold %d", name, w, threshold)
			}
		}
		tail := judge.DerivedTail(r, deadline-20*ms, 20*ms, frameCount, media, judge.Clocks{})
		for _, a := range []int64{deadline - 1, deadline} {
			end := s.playedAt(a, int64(media.JBMaxMs)/20) + 160 + frames8k(int64(media.PLCMaxMs))
			if tail.Frame < end {
				t.Errorf("%s, arrival %d: tail %d before the legal sound's end %d (lag %d)", name, a, tail.Frame, end, tail.Lag)
			}
		}
	}
}
