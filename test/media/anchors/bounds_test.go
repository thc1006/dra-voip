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

package anchors_test

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/thc1006/dra-voip/test/media/anchors"
)

// TestGapLateRead delays the first anchor's poll to 7 ms after the poll
// before it. The upper bound counts from that earlier poll, 2 ms more than
// taking the anchor's poll minus 5 ms.
func TestGapLateRead(t *testing.T) {
	reads := polls(seg{5, 0}, seg{48, size(1)}, seg{48, size(2)}, seg{3, size(2) + 320})
	for i := 5; i < len(reads); i++ {
		reads[i].Start += 2 * ms
		reads[i].End += 2 * ms
	}
	r := anchors.Find(reads, 0)
	if len(r.Ordinary) != 2 {
		t.Fatalf("anchors %+v", r.Ordinary)
	}
	a, b := r.Ordinary[0], r.Ordinary[1]
	got := anchors.Gap(a, b)
	if want := (anchors.Span{Lower: 262*ms - (27*ms + took), Upper: 267*ms + took - 20*ms}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if naive := b.At.End - (a.At.Start - poll); got.Upper-naive != 2*ms {
		t.Errorf("upper %d is %d ns over the estimate from the anchor's poll, want 2 ms", got.Upper, got.Upper-naive)
	}
}

func TestEventBoundsBasic(t *testing.T) {
	reads := polls(seg{2, -1}, seg{50, 0}, seg{48, size(1)}, seg{48, size(2)}, seg{48, size(3)}, seg{10, size(3) + 320})
	r := anchors.Find(reads, 0)
	const frameCount = 5920
	a1, a2, a3 := r.Ordinary[0], r.Ordinary[1], r.Ordinary[2]
	for _, tc := range []struct {
		name       string
		eMin, eMax int64
		lo, hi     int64
		loA, hiA   int // anchor index in r.Ordinary, -1 for none
	}{
		{"between", a1.At.End + ms, a1.At.End + ms, 1920, 3840 + 160, 0, 1},
		{"at an anchor's end", a2.At.End, a2.At.End, 1920, 5760 + 160, 0, 2},
		{"just after an anchor's end", a2.At.End + 1, a2.At.End + 1, 3840, 5760 + 160, 1, 2},
		{"at an anchor's Prev", a2.Prev.Start, a2.Prev.Start, 1920, 5760 + 160, 0, 2},
		{"just before an anchor's Prev", a2.Prev.Start - 1, a2.Prev.Start - 1, 1920, 3840 + 160, 0, 1},
		{"an interval across an anchor", a1.At.End + ms, a3.Prev.Start - 1, 1920, 5760 + 160, 0, 2},
		{"before the first anchor", a1.Prev.Start - 1, a1.Prev.Start - 1, 0, 1920 + 160, -1, 0},
		{"after the last anchor", a3.At.End + ms, a3.At.End + ms, 5760, frameCount, 2, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lo, hi := anchors.EventBounds(r, tc.eMin, tc.eMax, 0, frameCount)
			if lo.Frames != tc.lo || hi.Frames != tc.hi {
				t.Errorf("frames [%d, %d], want [%d, %d]", lo.Frames, hi.Frames, tc.lo, tc.hi)
			}
			checkAnchor(t, "lower", r, lo.Anchor, tc.loA)
			checkAnchor(t, "upper", r, hi.Anchor, tc.hiA)
		})
	}
}

// checkAnchor checks that got points at r.Ordinary[want], or is nil if want
// is -1.
func checkAnchor(t *testing.T, bound string, r anchors.Result, got *anchors.Anchor, want int) {
	t.Helper()
	switch {
	case want < 0 && got != nil:
		t.Errorf("%s bound from anchor %+v, want none", bound, *got)
	case want >= 0 && got != &r.Ordinary[want]:
		t.Errorf("%s bound from anchor %v, want %+v", bound, got, r.Ordinary[want])
	}
}

// bounded checks that EventBounds holds the frames m's recorder had taken
// in at eMin and at eMax, host ns, and returns which bound fails.
func bounded(m *model, r anchors.Result, eMin, eMax float64, epsilon int64) (loOK, hiOK bool) {
	lo, hi := anchors.EventBounds(r, int64(eMin), int64(eMax), epsilon, m.frameCount())
	return lo.Frames <= m.truth(eMin), hi.Frames >= m.truth(eMax)
}

// TestEventBoundsEpsilon offsets the VM's clock by 20 ms and makes one
// callback next to a write 7 ms late, so two callbacks are 13 ms apart.
// Without epsilon, the lower bound takes an anchor polled after the event
// when the VM is behind, and the upper bound one written before it when the
// VM is ahead.
func TestEventBoundsEpsilon(t *testing.T) {
	for _, tc := range []struct {
		name     string
		theta    float64
		late     int // callback after the write, 0 for the write itself
		loBreaks bool
		hiBreaks bool
	}{
		{"vm 20 ms behind", -20e6, -1, true, false},
		{"vm 20 ms ahead", 20e6, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel(constant(tc.theta), 1000, 3e6)
			w := 12 * 40
			m.delay(w+tc.late, w+tc.late+1, 7e6)
			r := anchors.Find(m.polls(-200e6), 0)
			var loBroke, hiBroke bool
			for e := m.cb[w] - 40e6; e < m.cb[w]+40e6; e += 0.1e6 {
				if lo, hi := bounded(m, r, e, e, 20e6); !lo || !hi {
					t.Fatalf("event %.0f: bounds miss the truth with epsilon 20 ms (lower ok %v, upper ok %v)", e, lo, hi)
				}
				lo, hi := bounded(m, r, e, e, 0)
				loBroke, hiBroke = loBroke || !lo, hiBroke || !hi
			}
			if loBroke != tc.loBreaks || hiBroke != tc.hiBreaks {
				t.Errorf("without epsilon: lower broke %v, upper broke %v; want %v, %v", loBroke, hiBroke, tc.loBreaks, tc.hiBreaks)
			}
		})
	}
}

// ramp moves theta from -14.5 ms to +14.5 ms over the 20 s from host time 0.
func ramp(h float64) float64 { return -14.5e6 + 29e6*min(max(h, 0), 20e9)/20e9 }

// TestEventBoundsSimulated checks the bounds against the model's recorder,
// at random phases: a callback 7 ms late that the clock catches up, a VM
// clock slewed by 1450 ppm, and both.
func TestEventBoundsSimulated(t *testing.T) {
	rng := rand.New(rand.NewPCG(11, 12))
	for _, tc := range []struct {
		name    string
		theta   func(float64) float64
		epsilon int64
		late    bool
	}{
		{"late callback", constant(0), 0, true},
		{"slewed clock", ramp, 14.8e6, false},
		{"both", ramp, 14.8e6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 200 {
				m := newModel(tc.theta, 1000, rng.Float64()*20e6)
				near, span := m.cb[0], 19.5e9
				if tc.late {
					// The callback before a write, or the write.
					i := 12*(1+rng.IntN(80)) - rng.IntN(2)
					m.delay(i, i+1, 7e6)
					near, span = m.cb[i]-300e6, 600e6
				}
				r := anchors.Find(m.polls(-200e6-rng.Float64()*5e6), 0)
				for range 20 {
					eMin := math.Round(near + rng.Float64()*span)
					eMax := eMin + math.Round(rng.Float64()*10e6)
					if lo, hi := bounded(m, r, eMin, eMax, tc.epsilon); !lo || !hi {
						t.Fatalf("event [%.0f, %.0f]: lower ok %v, upper ok %v", eMin, eMax, lo, hi)
					}
				}
			}
		})
	}
}

// TestEventBoundsAcrossStall stalls the callbacks for 400 ms and lets them
// catch up, so the call keeps its length. The bounds still hold; the stall
// check voids such a call.
func TestEventBoundsAcrossStall(t *testing.T) {
	rng := rand.New(rand.NewPCG(13, 14))
	for range 50 {
		m := newModel(constant(0), 1000, rng.Float64()*20e6)
		from := math.Round(8e9 + rng.Float64()*240e6)
		m.stall(from, 400e6)
		r := anchors.Find(m.polls(-200e6-rng.Float64()*5e6), 0)
		for e := from - 300e6; e < from+700e6; e += 0.5e6 {
			if lo, hi := bounded(m, r, e, e, 0); !lo || !hi {
				t.Fatalf("stall from %.0f, event %.0f: lower ok %v, upper ok %v", from, e, lo, hi)
			}
		}
	}
}
