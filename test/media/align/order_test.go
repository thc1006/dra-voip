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
	"cmp"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// Two frames each found once between the packets placed whole around
// them, in swapped order: neither stays placed exactly, and no frame's
// bounds are inverted.
func TestExactFramesSwapped(t *testing.T) {
	spec, st, cm, wav := call()
	ref := playfile.Reference(playfile.Build(spec))
	for i := lead + 12000; i < lead+12320; i++ {
		wav[i] = 1234
	}
	copy(wav[lead+12000:], ref[12240:12320])
	copy(wav[lead+12240:], ref[12080:12160])
	ps := align.Place(wav, st, cm, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), spec, align.Method2{})
	var placed []align.Placed
	for _, p := range ps {
		if p.Pos >= 0 {
			placed = append(placed, p)
		}
		if p.Lo > p.Hi {
			t.Errorf("inverted bounds: %+v", p)
		}
	}
	slices.SortStableFunc(placed, func(a, b align.Placed) int { return cmp.Compare(a.Content, b.Content) })
	for k := 1; k < len(placed); k++ {
		if a, b := placed[k-1], placed[k]; a.Method != align.Bracketed && b.Method != align.Bracketed && b.Pos < a.Pos+80 {
			t.Errorf("out of order: %+v then %+v", a, b)
		}
	}
	for _, c := range []int64{12080, 12240} {
		if p := frameAt(t, ps, c-80, 1); p.Method == align.Exact {
			t.Errorf("swapped frame = %+v, want it not exact", p)
		}
	}
}

// A frame found where it would overlap the next packet placed whole is
// not placed there, and the next packet stays placed.
func TestExactFrameOverlapsNext(t *testing.T) {
	spec, st, cm, wav := call()
	// Frame 1 of the packet at 12000 becomes 40 samples of its own and the
	// first 40 of the packet at 12160, and the recording has it 40 early.
	y := make([]int16, 80)
	for k := range 40 {
		y[k] = int16(1000 + 37*k)
	}
	copy(y[40:], wav[lead+12160:lead+12200])
	copy(wav[lead+12120:], y[:40])
	p := &st.Pkts[75]
	p.Samples = append(slices.Clone(p.Samples[:80]), y...)
	ps := align.Place(wav, st, cm, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), spec, align.Method2{})
	if f := frameAt(t, ps, 12000, 1); f.Method == align.Exact {
		t.Errorf("overlapping frame = %+v, want it not exact", f)
	}
	if f := frameAt(t, ps, 12160, 0); f.Method != align.Exact || f.Pos != lead+12160 {
		t.Errorf("next packet = %+v, want exact at %d", f, lead+12160)
	}
}

// Two frames each found once between the packets placed whole around
// them, in order but overlapping: neither stays placed exactly.
func TestExactFramesOverlap(t *testing.T) {
	spec, st, cm, wav := call()
	f1 := slices.Clone(st.Pkts[75].Samples[80:])
	z := make([]int16, 40)
	for k := range z {
		z[k] = int16(2000 + 41*k)
	}
	// Frame 0 of the packet at 12160 starts with the end of frame 1 of the
	// packet at 12000, which the recording has 40 samples before it.
	p := &st.Pkts[76]
	p.Samples = append(append(slices.Clone(f1[40:]), z...), p.Samples[80:]...)
	clear(wav[lead+12000 : lead+12320])
	copy(wav[lead+12100:], f1)
	copy(wav[lead+12180:], z)
	ps := align.Place(wav, st, cm, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), spec, align.Method2{})
	for _, c := range []struct{ pkt, f int64 }{{12000, 1}, {12160, 0}} {
		if f := frameAt(t, ps, c.pkt, int(c.f)); f.Method == align.Exact {
			t.Errorf("overlapping frame %d of %d = %+v, want it not exact", c.f, c.pkt, f)
		}
	}
}

// Dropping one inverted pair can leave another: six second frames found
// once each, the first three late and the last three early, take three
// rounds.
func TestExactFramesTangled(t *testing.T) {
	spec, st, cm, wav := call()
	ref := playfile.Reference(playfile.Build(spec))
	for i := lead + 12000; i < lead+12960; i++ {
		wav[i] = 1234
	}
	contents := []int64{12080, 12240, 12400, 12560, 12720, 12880}
	for i, at := range []int64{12480, 12640, 12800, 12000, 12160, 12320} {
		copy(wav[lead+at:], ref[contents[i]:contents[i]+80])
	}
	ps := align.Place(wav, st, cm, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), spec, align.Method2{})
	for _, c := range contents {
		if f := frameAt(t, ps, c-80, 1); f.Method == align.Exact {
			t.Errorf("tangled frame at %d = %+v, want it not exact", c, f)
		}
	}
}
