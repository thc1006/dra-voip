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
