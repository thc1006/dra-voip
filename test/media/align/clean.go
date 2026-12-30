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

package align

import (
	"cmp"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/grid"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// CleanMismatch returns, in order, the packets of recv, a direction of a
// clean call, that the recording does not hold sample for sample: a
// packet not of two frames, or with a frame placed other than by exact
// match. Five kinds of frame are not required: those of the packets
// pjmedia drops in RTP source probation; of the maxDropped packets that
// reach the jitter buffer first, the most it holds, those before the
// first packet with a placed frame, and those of a packet earlier in
// sequence than that one and than each of them with a frame placed by
// exact match or correlation, too late to play; the second frame of the
// last packet; and a frame that may lie within a bridge period of an
// event in jb, when pjsua logged an empty jitter buffer or a lost frame.
// r bounds each event in the recording of frameCount frames
// (anchors.EventBounds), not w0 and a fixed rate: a late callback that
// catches up would misplace it. Callers check r.Void first.
func CleanMismatch(recv Stream, placed []Placed, r anchors.Result, jb []time.Time, epsilon, frameCount int64, maxDropped int) []int {
	// A bridge period, 20 ms, is one packet.
	const period = 2 * frameSamples
	var near []grid.Span
	for _, t := range jb {
		lo, hi := anchors.EventBounds(r, t.UnixNano(), t.UnixNano(), epsilon, frameCount)
		near = append(near, grid.Span{From: lo.Frames - period, To: hi.Frames + period})
	}
	first := -1
	for _, p := range placed {
		if p.Pos >= 0 && (first < 0 || p.Pkt < first) {
			first = p.Pkt
		}
	}
	played := make([]bool, len(recv.Pkts))
	for _, p := range placed {
		played[p.Pkt] = played[p.Pkt] || p.Method == Exact || p.Method == Correlated
	}
	probation := inProbation(recv.Pkts, played, first)
	start := probation + maxDropped
	dropped := min(first, start)
	refused := func(p Placed) bool {
		return p.Pkt >= 1 && p.Pkt <= probation && !played[p.Pkt]
	}
	older := func(i, j int) bool { return int16(recv.Pkts[i].Seq-recv.Pkts[j].Seq) < 0 }
	oldest := first
	for i := range min(start, len(played)) {
		if played[i] && older(i, oldest) {
			oldest = i
		}
	}
	tooLate := func(p Placed) bool {
		return first >= 0 && p.Pkt < start && older(p.Pkt, oldest)
	}
	bad := make([]bool, len(recv.Pkts))
	for i, p := range recv.Pkts {
		bad[i] = len(p.Samples) != 2*frameSamples
	}
	last := len(recv.Pkts) - 1
	for _, p := range placed {
		if p.Method == Exact || p.Pkt < dropped || refused(p) || tooLate(p) || p.Pkt == last && p.Frame == 1 || nearEvent(p, near) {
			continue
		}
		bad[p.Pkt] = true
	}
	var out []int
	for i, b := range bad {
		if b {
			out = append(out, i)
		}
	}
	return out
}

// inProbation returns how many packets after the first pjmedia drops
// before its RTP source is valid: all up to the first packet that follows
// in sequence the one that arrived just before it (rtp.c, MIN_SEQUENTIAL).
// It returns 0 if no packet does, or if one of them was played: pjmedia
// then got other packets than pkts. The first placed packet may be one of
// them, when the stream opened late, and so may a copy of another packet.
func inProbation(pkts []Pkt, played []bool, first int) int {
	n := 0
	for i := 1; i < len(pkts); i++ {
		if pkts[i].Seq == pkts[i-1].Seq+1 {
			n = i - 1
			break
		}
	}
	for i := 1; i <= n; i++ {
		same := func(p Pkt) bool { return p.Seq == pkts[i].Seq }
		if played[i] && i != first && !same(pkts[0]) && !slices.ContainsFunc(pkts[n+1:], same) {
			return 0
		}
	}
	return n
}

// nearEvent reports whether frame p may lie in one of the spans.
func nearEvent(p Placed, spans []grid.Span) bool {
	for _, s := range spans {
		if p.Pos >= 0 && p.Lo < s.To && p.Hi+frameSamples > s.From {
			return true
		}
	}
	return false
}

// Early returns the packets of recv that wav holds whole before the first
// placed frame of ps, each before the one found after it. By its arrival a
// packet can have been played there, and no received packet whole seconds
// away can (see held). r bounds the arrivals in the recording, epsilon ns
// their clock against the polls'.
func Early(wav []int16, recv Stream, ps []Placed, r anchors.Result, epsilon int64) []int {
	sk := placed(ps)
	if len(sk) == 0 {
		return nil
	}
	recv = firstCopies(recv)
	cm := ContentMap{TS0: recv.Pkts[sk[0].Pkt].TS, Content0: sk[0].Content - int64(sk[0].Frame)*frameSamples}
	content := func(k int) int64 { return cm.Content(recv.Pkts[k].TS) }
	can := func(k int, pos int64) bool {
		at := recv.Pkts[k].At.UnixNano()
		lo, hi := anchors.EventBounds(r, at, at+held(recv, cm, k, 0)*int64(sampleTime), epsilon, int64(len(wav)))
		return lo.Frames <= pos && pos < hi.Frames
	}
	order := make([]int, len(recv.Pkts))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int { return cmp.Compare(content(j), content(i)) })
	var out []int
	next, end := sk[0].Content, sk[0].Pos
	for _, k := range order {
		c, x := content(k), recv.Pkts[k].Samples
		if len(out) > 0 && c == next && slices.Equal(x, recv.Pkts[out[len(out)-1]].Samples) {
			// Another copy of the packet just found.
			out = append(out, k)
			continue
		}
		if len(x) != 2*frameSamples || c+2*frameSamples > next {
			continue
		}
		in := slices.DeleteFunc(find(wav, x, 0, end-2*frameSamples), func(pos int64) bool {
			return !can(k, pos) || slices.ContainsFunc(order, func(o int) bool {
				d := content(o) - c
				return d != 0 && d%playfile.PeriodSamples == 0 && can(o, pos)
			})
		})
		if len(in) == 1 {
			out = append(out, k)
			next, end = c, in[0]
		}
	}
	return out
}

// Skipped returns the packets of bad that pjmedia's jitter buffer, holding
// maxDropped packets, removed when it was full (jbuf.c L1097 to L1116). The
// exact frames on both sides of such a packet touch in the recording. The
// first packet maxDropped or more ahead of it arrived in the two bridge
// periods before the later frame was recorded, at the nominal rate from the
// last anchor of r before it. If the packets have more frames than discarded,
// the buffer's count, Skipped returns none. epsilon is as for Early.
func Skipped(recv Stream, ps []Placed, bad []int, r anchors.Result, epsilon int64, maxDropped, discarded int) []int {
	content, exact := map[int]int64{}, map[int64]int64{}
	for _, p := range ps {
		content[p.Pkt] = p.Content - int64(p.Frame)*frameSamples
		if p.Method == Exact {
			exact[p.Content] = p.Pos
		}
	}
	var out []int
	for _, i := range bad {
		c, whole := content[i]
		before, ok := exact[c-frameSamples]
		after, ok2 := exact[c+2*frameSamples]
		if !whole || !ok || !ok2 || after != before+frameSamples {
			continue
		}
		q := slices.IndexFunc(recv.Pkts, func(q Pkt) bool { return int(int32(q.TS-recv.Pkts[i].TS)) >= maxDropped*2*frameSamples })
		var a anchors.Anchor
		for _, o := range r.Ordinary {
			if o.Frames <= after {
				a = o
			}
		}
		if q < 0 {
			continue
		}
		since := recv.Pkts[q].At.UnixNano() - (after-a.Frames)*int64(sampleTime)
		if since >= a.Prev.Start-int64(2*frame)-epsilon && since <= a.At.End+epsilon {
			out = append(out, i)
		}
	}
	if 2*len(out) > discarded {
		return nil
	}
	return out
}
