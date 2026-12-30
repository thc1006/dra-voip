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
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
)

// frameAt returns the placement of frame f of the packet with content c.
func frameAt(t *testing.T, ps []align.Placed, c int64, f int) align.Placed {
	t.Helper()
	for _, p := range ps {
		if p.Content == c+80*int64(f) && p.Frame == f {
			return p
		}
	}
	t.Fatalf("no frame %d of content %d", f, c)
	return align.Placed{}
}

func TestExactWhole(t *testing.T) {
	spec, st, cm, wav := call()
	ps := align.Place(wav, st, cm, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), spec, align.Method2{})
	if len(ps) != 2*len(st.Pkts) {
		t.Fatalf("%d frames, want %d", len(ps), 2*len(st.Pkts))
	}
	for i, p := range ps {
		want := align.Placed{Pkt: i / 2, Frame: i % 2, Content: int64(80 * i), Method: align.Exact, Pos: lead + int64(80*i), Lo: lead + int64(80*i), Hi: lead + int64(80*i)}
		if p != want {
			t.Fatalf("frame %d = %+v, want %+v", i, p, want)
		}
	}
}

// The jitter buffer discards the first frame of the packet at content
// 12000: the second one is found alone, and the rest are 80 samples early.
func TestExactHalves(t *testing.T) {
	spec, st, cm, wav := call()
	wav = slices.Delete(wav, lead+12000, lead+12080)
	ps := align.Place(wav, st, cm, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), spec, align.Method2{})
	if p := frameAt(t, ps, 12000, 0); p.Method == align.Exact {
		t.Errorf("discarded frame = %+v, want it not matched", p)
	}
	for _, c := range []struct {
		content int64
		frame   int
		pos     int64
	}{
		{11840, 1, lead + 11920},
		{12000, 1, lead + 12000},
		{12160, 0, lead + 12080},
		{40000, 0, lead + 39920},
	} {
		if p := frameAt(t, ps, c.content, c.frame); p.Method != align.Exact || p.Pos != c.pos {
			t.Errorf("frame %d of %d = %+v, want exact at %d", c.frame, c.content, p, c.pos)
		}
	}
}

// A frame found twice between the packets placed around it is not placed;
// a copy outside them does not count.
func TestExactAmbiguous(t *testing.T) {
	spec, st, cm, wav := call()
	second := slices.Clone(wav[lead+12080 : lead+12160])
	for _, at := range []int64{lead + 10000, lead + 14000} {
		far := slices.Clone(wav)
		clear(far[lead+12000 : lead+12080])
		copy(far[at:], second)
		ps := align.Place(far, st, cm, align.LocateMarkers(far, st, cm, spec, align.Method2{}), spec, align.Method2{})
		if p := frameAt(t, ps, 12000, 1); p.Method != align.Exact || p.Pos != lead+12080 {
			t.Errorf("frame with a copy at %d = %+v, want exact at %d", at, p, lead+12080)
		}
	}

	// So does a copy of the whole packet.
	whole := slices.Clone(wav)
	copy(whole[lead+10000:], wav[lead+12000:lead+12160])
	ps := align.Place(whole, st, cm, align.LocateMarkers(whole, st, cm, spec, align.Method2{}), spec, align.Method2{})
	for f := range 2 {
		if p := frameAt(t, ps, 12000, f); p.Method != align.Exact || p.Pos != lead+12000+80*int64(f) {
			t.Errorf("packet with a copy: frame %d = %+v, want exact at %d", f, p, lead+12000+80*f)
		}
	}

	copy(wav[lead+12000:], second)
	ps = align.Place(wav, st, cm, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), spec, align.Method2{})
	for f := range 2 {
		if p := frameAt(t, ps, 12000, f); p.Method == align.Exact {
			t.Errorf("frame %d = %+v, want it not matched", f, p)
		}
	}
}

// A packet found whole twice keeps the place between the packets placed
// whole around it, even when one of its frames is found twice there too.
func TestExactWholeInOrder(t *testing.T) {
	spec, st, cm, wav := call()
	w := slices.Clone(wav)
	copy(w[lead+10000:], wav[lead+12000:lead+12160])
	copy(w[lead+12240:], wav[lead+12000:lead+12080])
	ps := align.Place(w, st, cm, align.LocateMarkers(w, st, cm, spec, align.Method2{}), spec, align.Method2{})
	for f := range 2 {
		if p := frameAt(t, ps, 12000, f); p.Method != align.Exact || p.Pos != lead+12000+80*int64(f) {
			t.Errorf("frame %d = %+v, want exact at %d", f, p, lead+12000+80*f)
		}
	}
}

// The search runs from the located marker before the packet to the one
// after it, both ends included.
func TestExactRangeEdges(t *testing.T) {
	spec, st, cm, wav := call()
	markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	one := st
	one.Pkts = st.Pkts[60:61] // content 9600, between markers 1 and 2
	x := one.Pkts[0].Samples
	lo, hi := markers[1].Pos, markers[2].Pos
	for _, c := range []struct {
		at    int64
		found bool
	}{
		{lo, true}, {hi, true}, {lo - 1, false}, {hi + 1, false},
	} {
		w := make([]int16, len(wav))
		copy(w[c.at:], x)
		ps := align.Place(w, one, cm, markers, spec, align.Method2{})
		if len(ps) != 2 {
			t.Fatalf("%d frames, want 2", len(ps))
		}
		if got := ps[0].Method == align.Exact && ps[0].Pos == c.at; got != c.found {
			t.Errorf("packet at %d: %+v, found %v, want %v", c.at, ps[0], got, c.found)
		}
	}
}

// Without the markers of seconds 2 and 3, the search for a packet of
// second 1 runs to second 4, and its tone recurs one and two seconds on.
// A copy found once there is not the packet's, unless it holds marker
// samples.
func TestExactRepeatedTone(t *testing.T) {
	spec, st, cm, wav := call()
	markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	far := []align.MarkerHit{markers[1], markers[4]}
	for _, c := range []struct {
		pkt   int
		at    int64
		found bool
	}{
		{60, lead + 25600, false}, // content 9600, two seconds on
		{100, lead + 16000, true}, // marker 2
	} {
		one := st
		one.Pkts = st.Pkts[c.pkt : c.pkt+1]
		w := make([]int16, len(wav))
		copy(w[c.at:], one.Pkts[0].Samples)
		ps := align.Place(w, one, cm, far, spec, align.Method2{})
		if got := ps[0].Method == align.Exact && ps[0].Pos == c.at; got != c.found {
			t.Errorf("packet %d at %d: %+v, found %v, want %v", c.pkt, c.at, ps[0], got, c.found)
		}
	}
}

// The marker packets placed whole bound the search for the tone between
// them.
func TestExactToneBetweenMarkerPackets(t *testing.T) {
	spec, st, cm, wav := call()
	markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	ps := align.Place(wav, st, cm, []align.MarkerHit{markers[1], markers[4]}, spec, align.Method2{})
	for i, p := range ps {
		if want := lead + int64(80*i); p.Method != align.Exact || p.Pos != want {
			t.Fatalf("frame %d = %+v, want exact at %d", i, p, want)
		}
	}
}

// With markers 2 and 3 not located and the second halves of their packets
// not played, only the halves with marker samples are placed at first.
// The tone around them is placed through them on the next round.
func TestExactToneAfterMarkerHalves(t *testing.T) {
	spec, st, cm, wav := call()
	markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	clear(wav[lead+16080 : lead+16160])
	clear(wav[lead+24080 : lead+24160])
	ps := align.Place(wav, st, cm, []align.MarkerHit{markers[1], markers[4]}, spec, align.Method2{})
	for i, p := range ps {
		if c := p.Content; c == 16080 || c == 24080 {
			continue
		}
		if want := lead + int64(80*i); p.Method != align.Exact || p.Pos != want {
			t.Fatalf("frame %d = %+v, want exact at %d", i, p, want)
		}
	}
}

// only returns a recording of wav's length that holds the packets of st
// with the given indexes where wav has them, and nothing else, with
// those packets as the stream.
func only(st align.Stream, wav []int16, pkts ...int) (align.Stream, []int16) {
	w := make([]int16, len(wav))
	one := st
	one.Pkts = nil
	for _, i := range pkts {
		at := lead + 160*i
		copy(w[at:at+160], wav[at:at+160])
		one.Pkts = append(one.Pkts, st.Pkts[i])
	}
	return one, w
}

// A packet found whole once in a search of more than a second is placed
// through the marker packets around it; its frames alone are ambiguous,
// as each has a copy there.
func TestExactWholeOnceBetweenMarkerPackets(t *testing.T) {
	spec, st, cm, wav := call()
	markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	one, w := only(st, wav, 50, 60, 100)
	copy(w[lead+12000:], wav[lead+9600:lead+9680])
	copy(w[lead+13000:], wav[lead+9680:lead+9760])
	ps := align.Place(w, one, cm, []align.MarkerHit{markers[1], markers[4]}, spec, align.Method2{})
	for f := range 2 {
		if p := frameAt(t, ps, 9600, f); p.Method != align.Exact || p.Pos != lead+9600+80*int64(f) {
			t.Errorf("frame %d = %+v, want exact at %d", f, p, lead+9600+80*f)
		}
	}
}

// The stream's content ends where its last packet's does: with marker 2
// last and not located, the content after marker 1 spans more than a
// second, so packet 60, found once, is not placed.
func TestExactStreamEnd(t *testing.T) {
	spec, st, cm, wav := call()
	markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	one, w := only(st, wav, 60)
	one.Pkts = append(one.Pkts, st.Pkts[100])
	ps := align.Place(w, one, cm, markers[1:2], spec, align.Method2{})
	if p := frameAt(t, ps, 9600, 0); p.Method == align.Exact {
		t.Errorf("frame 0 = %+v, want it not placed", p)
	}
}

// The content placed before a frame ends where that frame does: a half of
// marker 1 at 8000 and one of marker 2 at 16080 bound packet 60 to
// exactly a second.
func TestExactBetweenMarkerHalves(t *testing.T) {
	spec, st, cm, wav := call()
	markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	clear(wav[lead+8080 : lead+8160])
	clear(wav[lead+16000 : lead+16080])
	one := st
	one.Pkts = []align.Pkt{st.Pkts[50], st.Pkts[60], st.Pkts[100]}
	ps := align.Place(wav, one, cm, []align.MarkerHit{markers[0], markers[4]}, spec, align.Method2{})
	if p := frameAt(t, ps, 9600, 0); p.Method != align.Exact || p.Pos != lead+9600 {
		t.Errorf("frame 0 = %+v, want exact at %d", p, lead+9600)
	}
}

// catchUp is what the recorder makes up for at most.
const catchUp = 300 * time.Millisecond

// Without marker 2 in the recording, the tone of seconds 1 and 2 is still
// placed, in time with the markers around it, and its marker is bracketed
// by the tone on each side. A packet the recording lacks is not placed at
// the copy of its tone a second on.
func TestExactToneAroundLostMarker(t *testing.T) {
	spec, st, cm, wav := call()
	clear(wav[lead+16000 : lead+16160])
	clear(wav[lead+9600 : lead+9760])
	ps := align.PlaceTimed(wav, st, cm, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), spec, align.Method2{}, catchUp, lead+24080)
	lost := map[int64][2]int64{9600: {9520, 9760}, 9680: {9520, 9760}, 16000: {15920, 16160}, 16080: {15920, 16160}}
	for _, p := range ps {
		if b, ok := lost[p.Content]; ok {
			if p.Method != align.Bracketed || p.Lo != lead+b[0] || p.Hi != lead+b[1] {
				t.Errorf("lost frame %+v, want bracketed in [%d, %d]", p, lead+b[0], lead+b[1])
			}
		} else if p.Method != align.Exact || p.Pos != lead+p.Content {
			t.Fatalf("frame %+v, want exact at %d", p, lead+p.Content)
		}
	}
	ps = align.Place(wav, st, cm, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), spec, align.Method2{})
	if p := frameAt(t, ps, 12000, 0); p.Method == align.Exact {
		t.Errorf("frame %+v, want it not placed without a known catch-up", p)
	}
	// Marker 3's first frame ends past the frames whose catch-up is known.
	ps = align.PlaceTimed(wav, st, cm, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), spec, align.Method2{}, catchUp, lead+24079)
	if p := frameAt(t, ps, 12000, 0); p.Method == align.Exact {
		t.Errorf("frame %+v, want it not placed before a frame after the last anchor", p)
	}
}

// Packets 60 and 110 carry the same tone, a second apart, between markers 1
// and 3. The recording holds it once, and only the packet that must have
// been played there by its arrival is placed.
func TestExactOnlyInTime(t *testing.T) {
	const at60, at110 = 9600, 17600
	for _, c := range []struct {
		name  string
		pos   int64         // where the tone is
		late  map[int]int64 // samples packets arrive late
		m3    int64         // samples marker 3 is recorded late
		found int64         // the content placed there, or 0
	}{
		{"packet 60", at60, nil, 0, at60},
		{"packet 110", at110, nil, 0, at110},
		{"800 ms after its arrival", at60 + 6400, map[int]int64{110: 8000}, 0, at60},
		{"over 800 ms after its arrival", at60 + 6401, map[int]int64{110: 8000}, 0, 0},
		{"800 ms before its arrival", at60, map[int]int64{60: 6400, 110: 8000}, 0, at60},
		{"over 800 ms before its arrival", at60, map[int]int64{60: 6401, 110: 8000}, 0, 0},
		{"both in time after a hold of a second", at110, map[int]int64{60: 8000}, 0, 0},
		{"the other 800 ms before its arrival", at60, map[int]int64{110: -1600}, 0, 0},
		{"the other over 800 ms before its arrival", at60, map[int]int64{110: -1599}, 0, at60},
		{"900 ms as packet 65 came late", at60 + 7200, map[int]int64{65: 800}, 0, 0},
		{"900 ms as packet 85 came late", at60 + 7200, map[int]int64{85: 800}, 0, 0},
		{"900 ms, packet 65 less late", at60 + 7200, map[int]int64{65: 799}, 0, at110},
		{"900 ms, packet 86 late", at60 + 7200, map[int]int64{86: 800}, 0, at110},
		{"900 ms, packet 55 late", at60 + 7200, map[int]int64{55: 800}, 0, at110},
		{"marker 3 held by packet 155", at60, map[int]int64{155: 1600}, 0, 0},
		{"marker 3 held less by packet 155", at60, map[int]int64{155: 1599}, 0, at60},
		{"the recorder stopped for a second", at60, nil, -8000, 0},
		{"the recorder stopped for 200 ms", at60, nil, -1600, 0},
		{"the recorder stopped for less", at60, nil, -1599, at60},
		{"marker 3 over 800 ms after marker 1", at60 + 2400, map[int]int64{110: 8000}, 6401, 0},
		{"marker 3 800 ms after marker 1", at60 + 2400, map[int]int64{110: 8000}, 6400, at60},
	} {
		spec, st, cm, wav := call()
		markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
		markers[3].Pos += c.m3
		pos := map[int]int64{50: 8000, 60: c.pos, 110: c.pos, 150: 24000 + c.m3}
		one, w := st, make([]int16, len(wav))
		one.Pkts = nil
		for i, p := range st.Pkts {
			late, moved := c.late[i]
			at, heard := pos[i]
			if !moved && !heard {
				continue
			}
			p.At = p.At.Add(time.Duration(late) * time.Second / 8000)
			one.Pkts = append(one.Pkts, p)
			if heard {
				copy(w[lead+at:], p.Samples)
			}
		}
		ps := align.PlaceTimed(w, one, cm, []align.MarkerHit{markers[1], markers[3]}, spec, align.Method2{}, catchUp, int64(len(w)))
		for _, content := range []int64{at60, at110} {
			p := frameAt(t, ps, content, 0)
			if (p.Method == align.Exact) != (content == c.found) || content == c.found && p.Pos != lead+c.pos {
				t.Errorf("%s: %+v, want content %d alone placed at %d", c.name, p, c.found, lead+c.pos)
			}
		}
	}
}

// The recording holds the tone of packets 60 and 110 where either can have
// been played. A second copy, which pjmedia drops, rules out neither.
func TestExactSecondCopy(t *testing.T) {
	for pkt, late := range map[int]time.Duration{50: 600 * time.Millisecond, 60: 1100 * time.Millisecond} {
		spec, st, cm, wav := call()
		markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
		one, w := only(st, wav, 50, 150)
		copy(w[lead+11600:], st.Pkts[60].Samples)
		again := st.Pkts[pkt]
		again.At = again.At.Add(late)
		one.Pkts = append(one.Pkts, st.Pkts[60], st.Pkts[110], again)
		ps := align.PlaceTimed(w, one, cm, []align.MarkerHit{markers[1], markers[3]}, spec, align.Method2{}, catchUp, int64(len(w)))
		for _, content := range []int64{9600, 17600} {
			if p := frameAt(t, ps, content, 0); p.Method == align.Exact {
				t.Errorf("packet %d twice: %+v, want it not placed", pkt, p)
			}
		}
	}
}

// After the last located marker nothing bounds the time of a packet from
// behind, so the tone of a second without a marker stays unplaced there.
func TestExactAfterLastMarker(t *testing.T) {
	spec, st, cm, wav := call()
	markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	one, w := only(st, wav, 50, 60)
	one.Pkts = append(one.Pkts, st.Pkts[110])
	ps := align.PlaceTimed(w, one, cm, markers[1:2], spec, align.Method2{}, catchUp, int64(len(w)))
	if p := frameAt(t, ps, 9600, 0); p.Method == align.Exact {
		t.Errorf("frame 0 = %+v, want it not placed", p)
	}
}
