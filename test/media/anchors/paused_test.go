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
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/anchors"
)

const threshold = 255 * ms

// TestPausedStall400 stalls the callbacks for 400 ms around an injection and
// lets them catch up. One phase ends the stall at a write's due time, so the
// size after it is what it would have been without the stall.
func TestPausedStall400(t *testing.T) {
	rng := rand.New(rand.NewPCG(21, 22))
	for i := range 51 {
		m := newModel(constant(0), 1000, rng.Float64()*20e6)
		from := math.Round(8e9 + rng.Float64()*240e6)
		if i == 0 {
			from = m.cb[12*40] - 400e6
		}
		m.stall(from, 400e6)
		reads := m.polls(-200e6 - rng.Float64()*5e6)
		injection := int64(from + rng.Float64()*400e6)
		p := anchors.Paused(anchors.Find(reads, 0), reads, injection, injection+500*ms, 0, threshold)
		if !p.Paused || p.Why == "" {
			t.Errorf("stall from %.0f: %+v", from, p)
		}
	}
}

func TestPausedTwoBatches(t *testing.T) {
	reads := polls(seg{5, 0}, seg{48, size(1)}, seg{96, size(3)}, seg{48, size(4)}, seg{2, size(4) + 320})
	r := anchors.Find(reads, 0)
	injection := r.Ordinary[0].At.End + ms
	p := anchors.Paused(r, reads, injection, injection+100*ms, 0, threshold)
	if !p.Paused || !strings.Contains(p.Why, "two batches") || p.Widest.Upper > threshold {
		t.Errorf("got %+v, want paused for two batches in one poll", p)
	}
	// The jump into the injection's own anchor comes before the range.
	reads = polls(seg{5, 0}, seg{48, size(1)}, seg{48, size(3)}, seg{48, size(4)}, seg{48, size(5)}, seg{2, size(5) + 320})
	r = anchors.Find(reads, 0)
	injection = r.Ordinary[1].At.End + ms
	if p := anchors.Paused(r, reads, injection, injection+300*ms, 0, threshold); p.Paused {
		t.Errorf("two batches into the injection's anchor: got %+v", p)
	}
}

// clean returns polls that take no time, with anchors 245, 250 and 240 ms
// apart at most, and an injection between the second and the third.
func clean() ([]anchors.Read, anchors.Result, int64) {
	reads := polls(seg{5, 0}, seg{48, size(1)}, seg{49, size(2)}, seg{47, size(3)}, seg{48, size(4)}, seg{2, size(4) + 320})
	for i := range reads {
		reads[i].End = reads[i].Start
	}
	return reads, anchors.Find(reads, 0), reads[80].Start
}

func TestNotPausedClean(t *testing.T) {
	reads, r, injection := clean()
	p := anchors.Paused(r, reads, injection, reads[120].Start, 0, threshold)
	if want := (anchors.Span{Lower: 240 * ms, Upper: 250 * ms}); p.Paused || p.Widest != want {
		t.Errorf("got %+v, want not paused and widest %+v", p, want)
	}
	if p := anchors.Paused(r, reads, injection, reads[120].Start, 0, 250*ms); p.Paused {
		t.Errorf("widest gap at the threshold: got %+v", p)
	}
}

func TestPausedRangeEdges(t *testing.T) {
	for _, tc := range []struct {
		name    string
		widen   int // anchor whose Prev and later polls move 60 ms later, -1 for none
		window  int // poll the window starts at
		epsilon int64
		paused  bool
		why     string
	}{
		{"wide gap before the injection's anchor", 1, 120, 0, false, ""},
		{"epsilon reaches back to a wide gap", 1, 120, 80 * ms, true, "over"},
		{"wide gap in range", 2, 120, 0, true, "over"},
		{"wide gap into the window's anchor", 3, 120, 0, true, "over"},
		{"wide gap after the window's anchor", 3, 90, 0, false, ""},
		{"epsilon reaches on to a wide gap", 3, 90, 60 * ms, true, "over"},
		{"no anchor after the window", -1, 150, 0, false, "no anchor after the window start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads, r, injection := clean()
			if tc.widen >= 0 {
				for i := r.Ordinary[tc.widen].Index - 1; i < len(reads); i++ {
					reads[i].Start += 60 * ms
					reads[i].End += 60 * ms
				}
				r = anchors.Find(reads, 0)
			}
			p := anchors.Paused(r, reads, injection, reads[tc.window].Start, tc.epsilon, threshold)
			if p.Paused != tc.paused || !strings.Contains(p.Why, tc.why) {
				t.Errorf("got %+v, want paused %v, why containing %q", p, tc.paused, tc.why)
			}
		})
	}
}

func TestPausedMissingAnchors(t *testing.T) {
	reads, r, _ := clean()
	if p := anchors.Paused(r, reads, reads[3].Start, reads[120].Start, 0, threshold); !p.Paused || p.Why != "no anchor before the injection" {
		t.Errorf("injection before the first anchor: got %+v", p)
	}
	noPatch := polls(seg{5, 0}, seg{60, 4096}, seg{2, 4416})
	if p := anchors.Paused(anchors.Find(noPatch, 0), noPatch, 100*ms, 200*ms, 0, threshold); !p.Paused || p.Why != "no anchor" {
		t.Errorf("no anchor: got %+v", p)
	}
}
