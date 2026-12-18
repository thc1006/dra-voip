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
	"github.com/thc1006/dra-voip/test/media/anchors"
)

// jbPackets is pjsua's 500 ms jitter buffer in 20 ms packets.
const jbPackets = 25

// cleanMismatch places st in wav and checks it as a clean call.
func cleanMismatch(st align.Stream, wav []int16, r anchors.Result, jb ...time.Time) []int {
	spec, _, cm, _ := call()
	ps := align.Place(wav, st, cm, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), spec, align.Method2{})
	return align.CleanMismatch(st, ps, r, jb, 0, int64(len(wav)), jbPackets)
}

// cut returns wav without samples from to to, play file positions.
func cut(wav []int16, from, to int64) []int16 {
	return slices.Delete(slices.Clone(wav), lead+int(from), lead+int(to))
}

func TestCleanAllMatch(t *testing.T) {
	_, st, _, wav := call()
	if got := cleanMismatch(st, wav, anchors.Result{}); got != nil {
		t.Errorf("mismatched packets %v, want none", got)
	}
}

func TestCleanFirstDropped(t *testing.T) {
	_, st, _, wav := call()
	for _, tc := range []struct {
		name     string
		from, to int64
		want     []int
	}{
		{"first packet", 0, 160, nil},
		{"first two packets", 0, 320, nil},
		{"as many as the jitter buffer holds", 0, 160 * jbPackets, nil},
		{"one more", 0, 160 * (jbPackets + 1), []int{jbPackets}},
		{"second packet", 160, 320, []int{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cleanMismatch(st, cut(wav, tc.from, tc.to), anchors.Result{}); !slices.Equal(got, tc.want) {
				t.Errorf("mismatched packets %v, want %v", got, tc.want)
			}
		})
	}
}

// Nothing placed leaves no packet dropped at the start: all mismatch.
func TestCleanNoneMatch(t *testing.T) {
	_, st, _, wav := call()
	got := cleanMismatch(st, make([]int16, len(wav)), anchors.Result{})
	if len(got) != len(st.Pkts) {
		t.Errorf("%d mismatched packets, want all %d", len(got), len(st.Pkts))
	}
}

func TestCleanLastFrame(t *testing.T) {
	_, st, _, wav := call()
	last := len(st.Pkts) - 1
	end := int64(len(wav) - lead)
	if got := cleanMismatch(st, cut(wav, end-80, end), anchors.Result{}); got != nil {
		t.Errorf("without the last frame: mismatched packets %v, want none", got)
	}
	if got := cleanMismatch(st, cut(wav, end-160, end), anchors.Result{}); !slices.Equal(got, []int{last}) {
		t.Errorf("without the last packet: mismatched packets %v, want [%d]", got, last)
	}
}

func TestCleanShortPacket(t *testing.T) {
	_, st, _, wav := call()
	st.Pkts[101].Samples = st.Pkts[101].Samples[:80]
	if got := cleanMismatch(st, wav, anchors.Result{}); !slices.Equal(got, []int{101}) {
		t.Errorf("mismatched packets %v, want [101]", got)
	}
}

// around returns anchors that bound an event at e between frames lo and
// hi of a recording.
func around(e time.Time, lo, hi int64) anchors.Result {
	n, m := e.UnixNano(), int64(ms)
	return anchors.Result{Ordinary: []anchors.Anchor{
		{Prev: anchors.Read{Start: n - 6*m, End: n - 5*m}, At: anchors.Read{Start: n - 2*m, End: n - m}, Frames: lo},
		{Prev: anchors.Read{Start: n + m, End: n + 2*m}, At: anchors.Read{Start: n + 5*m, End: n + 6*m}, Frames: hi - 160},
	}}
}

// A packet zeroed by concealment at content 16160, after the marker of
// second 2, is bracketed between its neighbors, frames lead+16080 to
// lead+16320, and its frames span up to lead+16400. It is not required within 160 frames of an empty
// jitter buffer's bounds in the recording, and is beyond that.
func TestCleanNearJBEvent(t *testing.T) {
	_, st, _, wav := call()
	wav = slices.Clone(wav)
	clear(wav[lead+16160 : lead+16320])
	const lo, hi = lead + 16080, lead + 16400
	at := t0.Add(5 * time.Second)
	for _, tc := range []struct {
		name       string
		evLo, evHi int64
		want       []int
	}{
		{"before, just within", lo - 400, lo - 160 + 1, nil},
		{"before, a bridge period away", lo - 400, lo - 160, []int{101}},
		{"after, just within", hi + 160 - 1, hi + 400, nil},
		{"after, a bridge period away", hi + 160, hi + 400, []int{101}},
		{"after, two bridge periods away", hi + 320, hi + 600, []int{101}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cleanMismatch(st, wav, around(at, tc.evLo, tc.evHi), at); !slices.Equal(got, tc.want) {
				t.Errorf("mismatched packets %v, want %v", got, tc.want)
			}
		})
	}
	if got := cleanMismatch(st, wav, anchors.Result{}); !slices.Equal(got, []int{101}) {
		t.Errorf("without an event: mismatched packets %v, want [101]", got)
	}
}

// Recorded samples that differ from the first 3 s of packets are not a
// jitter buffer drop: beyond the 25 packets it can hold, they mismatch.
func TestCleanStartReplaced(t *testing.T) {
	_, st, _, wav := call()
	wav = slices.Clone(wav)
	for i := lead; i < lead+3*8000; i++ {
		wav[i] = -wav[i] + 1
	}
	got := cleanMismatch(st, wav, anchors.Result{})
	if want := 150 - jbPackets; len(got) != want || got[0] != jbPackets || got[len(got)-1] != 149 {
		t.Errorf("mismatched packets %v, want the %d from 25 to 149", got, want)
	}
}

// The first packet with a placed frame is required in full: placed by
// correlation, it mismatches.
func TestCleanFirstPlacedCorrelated(t *testing.T) {
	st := align.Stream{Pkts: make([]align.Pkt, 3)}
	for i := range st.Pkts {
		st.Pkts[i].Samples = make([]int16, 160)
	}
	ps := []align.Placed{
		{Pkt: 0, Frame: 0, Pos: -1, Lo: -1, Hi: -1}, {Pkt: 0, Frame: 1, Pos: -1, Lo: -1, Hi: -1},
		{Pkt: 1, Frame: 0, Method: align.Correlated}, {Pkt: 1, Frame: 1, Method: align.Correlated, Pos: 80, Lo: 80, Hi: 80},
		{Pkt: 2, Frame: 0, Method: align.Exact, Pos: 160, Lo: 160, Hi: 160}, {Pkt: 2, Frame: 1, Method: align.Exact, Pos: 240, Lo: 240, Hi: 240},
	}
	if got := align.CleanMismatch(st, ps, anchors.Result{}, nil, 0, 320, jbPackets); !slices.Equal(got, []int{1}) {
		t.Errorf("mismatched packets %v, want [1]", got)
	}
}

// reordered returns st with sequence numbers from seq0 and its first
// packets in arrival order, given as offsets from seq0, and the recording
// wav without the packets at offsets missing, in ascending order.
func reordered(st align.Stream, wav []int16, seq0 uint16, order, missing []int) (align.Stream, []int16) {
	pkts := slices.Clone(st.Pkts)
	for i := range pkts {
		pkts[i].Seq = seq0 + uint16(i)
	}
	for i, k := range order {
		pkts[i] = st.Pkts[k]
		pkts[i].Seq = seq0 + uint16(k)
	}
	for i := range pkts {
		pkts[i].At = t0.Add(time.Duration(i) * 20 * time.Millisecond)
	}
	for _, k := range slices.Backward(missing) {
		wav = cut(wav, int64(k)*160, int64(k+1)*160)
	}
	return align.Stream{Pkts: pkts}, wav
}

// late returns an arrival order in which the packet at offset 0 arrives
// after n others.
func late(n int) []int {
	order := make([]int, n+1)
	for i := range n {
		order[i] = i + 1
	}
	return order
}

// Under netem the first packet pjmedia plays may not be the stream's
// first: older packets that arrive after it are not played. The orders
// are those of lab check runs.
func TestCleanReorderedStart(t *testing.T) {
	_, st, _, wav := call()
	for _, tc := range []struct {
		name           string
		seq0           uint16
		order, missing []int
		want           []int
	}{
		// 5907, 5905, 5906, 5911, 5910, 5909, 5913, 5908, 5912.
		{"two older after the first", 5905, []int{2, 0, 1, 6, 5, 4, 8, 3, 7}, []int{0, 1}, nil},
		// 18917, 18920, 18916, 18918, 18919.
		{"one older after two", 18916, []int{1, 4, 0, 2, 3}, []int{0}, nil},
		{"across the wrap", 65534, []int{2, 0, 1, 6, 5, 4, 8, 3, 7}, []int{0, 1}, nil},
		{"a later one missing", 5905, []int{2, 0, 1, 6, 5, 4, 8, 3, 7}, []int{0, 1, 4}, []int{5}},
		{"older, 25th to arrive", 100, late(24), []int{0}, nil},
		{"older, 26th to arrive", 100, late(25), []int{0}, []int{25}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, wav := reordered(st, wav, tc.seq0, tc.order, tc.missing)
			if got := cleanMismatch(st, wav, anchors.Result{}); !slices.Equal(got, tc.want) {
				t.Errorf("mismatched packets %v, want %v", got, tc.want)
			}
		})
	}
}

// A frame placed by exact match or correlation shows that pjmedia played
// its packet, so an older packet with one is required in full. frames
// gives each packet's two methods; placed frames follow arrival order.
func TestCleanOlderPlayed(t *testing.T) {
	const u, e, c, b = align.Unplaced, align.Exact, align.Correlated, align.Bracketed
	for _, tc := range []struct {
		name   string
		seqs   []uint16
		frames [][2]align.Method
		want   []int
	}{
		{"older, correlated", []uint16{11, 10, 12}, [][2]align.Method{{e, e}, {c, c}, {e, e}}, []int{1}},
		{"older, one frame exact", []uint16{11, 10, 12, 13}, [][2]align.Method{{e, e}, {e, u}, {e, e}, {e, e}}, []int{1}},
		{"older, bracketed", []uint16{11, 10, 12}, [][2]align.Method{{e, e}, {b, b}, {e, e}}, nil},
		{"the first placed packet, bracketed", []uint16{10, 11, 12}, [][2]align.Method{{b, u}, {e, e}, {e, e}}, []int{0}},
		{"older than the first played, not the first to arrive", []uint16{101, 103, 102, 104}, [][2]align.Method{{u, u}, {e, e}, {u, u}, {e, e}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := align.Stream{Pkts: make([]align.Pkt, len(tc.seqs))}
			var ps []align.Placed
			for i, seq := range tc.seqs {
				st.Pkts[i] = align.Pkt{Seq: seq, Samples: make([]int16, 160)}
				for f, m := range tc.frames[i] {
					pos := int64(i)*160 + int64(f)*80
					if m == u {
						pos = -1
					}
					ps = append(ps, align.Placed{Pkt: i, Frame: f, Method: m, Pos: pos, Lo: pos, Hi: pos})
				}
			}
			if got := align.CleanMismatch(st, ps, anchors.Result{}, nil, 0, 1000, jbPackets); !slices.Equal(got, tc.want) {
				t.Errorf("mismatched packets %v, want %v", got, tc.want)
			}
		})
	}
}
