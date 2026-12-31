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

	"github.com/thc1006/dra-voip/test/media/playfile"
)

// frameSamples is a pjmedia frame, 10 ms; a packet carries two.
const frameSamples = 80

// pjmedia's jitter buffer spans at most jbSpan, 500 ms (--jb-max-size).
const jbSpan = 4000

// Placed is one frame of a received packet in the recording.
type Placed struct {
	// Pkt indexes the stream's packets; Frame is 0 or 1, the packet's
	// first or second 80 samples.
	Pkt, Frame int
	// Content is the play file position of the frame's first sample.
	Content int64
	Method  Method
	// Pos is the recording position of the frame's first sample, -1 if
	// unplaced. Lo and Hi bound it; they equal Pos unless it is bracketed.
	Pos, Lo, Hi int64
}

// Place places each frame of recv's 160-sample packets in wav by exact
// match: the packet where wav holds its 160 samples in one place,
// otherwise each frame where wav holds its 80. The search runs from the
// located marker before the packet to the one after, or to an end of wav.
// A packet or frame found in more than one place keeps only the places
// between the packets placed whole before and after it, and is placed if
// one remains. A tone frame is placed only where the content between the
// markers or packets placed around it spans at most a second, as the tone
// repeats every second. Playout is monotonic, so two placed frames out of
// content order, or overlapping, are both unplaced, until none are.
//
// A packet with marker samples that no exact match placed is placed at the
// correlation peak of its samples in the same search, if m2 accepts the
// peak and it lies between the frames placed exactly before and after the
// packet. The check takes the exact frames as they are; frames out of
// order, correlated ones included, are unplaced after it.
//
// Any other frame is bracketed between the nearest frames placed before
// and after it, or left unplaced without one on each side.
func Place(wav []int16, recv Stream, cm ContentMap, markers []MarkerHit, play playfile.Spec, m2 Method2) []Placed {
	return PlaceTimed(wav, recv, cm, markers, play, m2, 0, 0)
}

// PlaceTimed is Place for a recorder that made up for no more than catchUp
// of its stops before the recording's frame upto, 0 if unknown. Up to there
// it also places a whole tone packet where by arrival no other packet can
// have been played (onlyAt).
func PlaceTimed(wav []int16, recv Stream, cm ContentMap, markers []MarkerHit, play playfile.Spec, m2 Method2, catchUp time.Duration, upto int64) []Placed {
	var located []MarkerHit
	for _, m := range markers {
		if m.Pos >= 0 {
			located = append(located, m)
		}
	}
	first, end := int64(1<<62), int64(-1<<62)
	for _, p := range recv.Pkts {
		c := cm.Content(p.TS)
		first, end = min(first, c), max(end, c+2*frameSamples)
	}
	var out []Placed
	var whole [][]int64
	var spans [][2]int64
	for i, p := range recv.Pkts {
		if len(p.Samples) != 2*frameSamples {
			continue
		}
		c := cm.Content(p.TS)
		lo, hi, from, to := searchRange(located, c, int64(len(wav)), first, end)
		whole = append(whole, find(wav, p.Samples, lo, hi))
		spans = append(spans, [2]int64{from, to})
		for f := range 2 {
			out = append(out, Placed{Pkt: i, Frame: f, Content: c + int64(f*frameSamples), Pos: -1, Lo: -1, Hi: -1})
		}
	}
	set := func(k int, pos int64, m Method) {
		out[k].Method, out[k].Pos, out[k].Lo, out[k].Hi = m, pos, pos, pos
	}
	for k, w := range whole {
		if len(w) == 1 && alone(play, out[2*k].Content, 2*frameSamples, spans[k][0], spans[k][1]) {
			set(2*k, w[0], Exact)
			set(2*k+1, w[0]+frameSamples, Exact)
		}
	}
	arrived := firstCopies(recv)
	// A frame placed narrows the search for the frames around it, so the
	// two passes run until they place no more.
	halves := make([][]int64, len(out))
	hspans := make([][2]int64, len(out))
	searched := make([]bool, len(out))
	for n := -1; n != len(placed(out)); {
		skeleton := placed(out)
		n = len(skeleton)
		for k, w := range whole {
			c := out[2*k].Content
			if len(w) == 0 || out[2*k].Pos >= 0 {
				continue
			}
			in, from, to := between(skeleton, c, 2*frameSamples, w)
			if len(in) != 1 || !alone(play, c, 2*frameSamples, max(from, spans[k][0]), min(to, spans[k][1])) {
				in = slices.DeleteFunc(in, func(pos int64) bool {
					return catchUp <= 0 || !onlyAt(arrived, cm, skeleton, out[2*k], pos, catchUp, upto)
				})
			}
			if len(in) == 1 {
				set(2*k, in[0], Exact)
				set(2*k+1, in[0]+frameSamples, Exact)
			}
		}
		skeleton = placed(out)
		for k := range out {
			if out[k].Pos >= 0 {
				continue
			}
			if !searched[k] {
				p := recv.Pkts[out[k].Pkt]
				x := p.Samples[out[k].Frame*frameSamples : (out[k].Frame+1)*frameSamples]
				lo, hi, from, to := searchRange(located, cm.Content(p.TS), int64(len(wav)), first, end)
				halves[k], hspans[k], searched[k] = find(wav, x, lo, hi), [2]int64{from, to}, true
			}
			in, from, to := between(skeleton, out[k].Content, frameSamples, halves[k])
			if len(in) == 1 && alone(play, out[k].Content, frameSamples, max(from, hspans[k][0]), min(to, hspans[k][1])) {
				set(k, in[0], Exact)
			}
		}
	}
	exact := placed(out)
	for k := 0; k < len(out); k += 2 {
		c := out[k].Content
		if out[k].Pos >= 0 || out[k+1].Pos >= 0 || !hasMarker(play, c, 2*frameSamples) {
			continue
		}
		lo, hi, _, _ := searchRange(located, c, int64(len(wav)), first, end)
		pos, best, second, ok := Peak(wav, recv.Pkts[out[k].Pkt].Samples, lo, hi)
		if in, _, _ := between(exact, c, 2*frameSamples, []int64{pos}); ok && m2.Accept(best, second) && len(in) == 1 {
			set(k, pos, Correlated)
			set(k+1, pos+frameSamples, Correlated)
		}
	}
	untangle(out)
	sk := placed(out)
	for k := range out {
		c := out[k].Content
		i, _ := slices.BinarySearchFunc(sk, c, func(p Placed, c int64) int { return cmp.Compare(p.Content, c) })
		if out[k].Pos >= 0 || i == 0 || i == len(sk) || sk[i].Content == c {
			continue
		}
		est, lo, hi := bracket(sk[i-1], sk[i], c)
		out[k].Method, out[k].Pos, out[k].Lo, out[k].Hi = Bracketed, est, lo, hi
	}
	return out
}

// hasMarker reports whether the n samples from content c overlap a marker
// of play.
func hasMarker(play playfile.Spec, c, n int64) bool {
	for _, sec := range []int64{c / playfile.PeriodSamples, (c + n - 1) / playfile.PeriodSamples} {
		m := playfile.MarkerStart(play, int(sec))
		if m >= 0 && c < m+playfile.MarkerSamples && m < c+n {
			return true
		}
	}
	return false
}

// searchRange returns the first and last start positions to search for a
// packet at content c, the located markers at or before c and after it,
// and the content from and to them, which is all that part of the
// recording holds. Without a marker the range runs to an end of the
// recording, n samples, and the content to the stream's first or end.
func searchRange(located []MarkerHit, c, n, first, end int64) (lo, hi, from, to int64) {
	lo, hi, from, to = 0, n-1, first, end
	for _, m := range located {
		if m.Content <= c {
			lo, from = m.Pos, m.Content
		} else {
			hi, to = m.Pos, m.Content
			break
		}
	}
	return lo, hi, from, to
}

// alone reports whether n samples from content c, found once where the
// recording holds content from to to, can be no other content's: the tone
// repeats every second, and a marker never.
func alone(play playfile.Spec, c, n, from, to int64) bool {
	return to-from <= playfile.PeriodSamples || hasMarker(play, c, n)
}

// firstCopies is recv with every packet at the arrival of its first copy,
// the one pjmedia plays.
func firstCopies(recv Stream) Stream {
	at := map[uint32]time.Time{}
	recv.Pkts = slices.Clone(recv.Pkts)
	for i, p := range recv.Pkts {
		if _, ok := at[p.TS]; !ok {
			at[p.TS] = p.At
		}
		recv.Pkts[i].At = at[p.TS]
	}
	return recv
}

// held is the longest packet k of recv can take from its arrival to its
// place in the recording. An empty jitter buffer plays again only once it
// spans enough packets, so a packet in it can also wait for one behind it
// that took longer to arrive. A recorder that catches up adds to it. The
// time that the packet lies unread in pjsua's socket is not counted.
func held(recv Stream, cm ContentMap, k int, catchUp time.Duration) int64 {
	p, longer := recv.Pkts[k], int64(0)
	for _, q := range recv.Pkts {
		if d := cm.Content(q.TS) - cm.Content(p.TS); d > 0 && d <= jbSpan {
			longer = max(longer, int64(q.At.Sub(p.At)/sampleTime)-d)
		}
	}
	return jbSpan + int64(catchUp/sampleTime) + longer
}

// onlyAt reports whether p's packet is the only one of recv that can have
// been played at pos, by its arrival. The samples there are of p's content
// or of content whole seconds away, whose packet was received too. A packet
// played at pos took no longer than held from its arrival, counted from the
// frame of sk before p, and was there before it was played, counted from
// the frame after p, which itself took no longer than held. A recorder that
// makes up for no more than catchUp keeps the played packet within them, so
// the frame after p must lie before upto.
func onlyAt(recv Stream, cm ContentMap, sk []Placed, p Placed, pos int64, catchUp time.Duration, upto int64) bool {
	i, _ := slices.BinarySearchFunc(sk, p.Content, func(q Placed, c int64) int { return cmp.Compare(q.Content, c) })
	if i == 0 || i == len(sk) {
		return false
	}
	prev, next := sk[i-1], sk[i]
	if next.Pos+frameSamples > upto {
		return false
	}
	start := func(q Placed) int64 { return q.Pos - int64(q.Frame)*frameSamples }
	// longer is how much longer packet k took to pos than q's to its place.
	longer := func(k int, pos int64, q Placed) int64 {
		return pos - start(q) - int64(recv.Pkts[k].At.Sub(recv.Pkts[q.Pkt].At)/sampleTime)
	}
	nextHeld := held(recv, cm, next.Pkt, catchUp)
	can := func(k int) bool {
		return longer(k, pos, prev) <= held(recv, cm, k, catchUp) && longer(k, pos, next) >= -nextHeld
	}
	if longer(next.Pkt, start(next), prev) > nextHeld || !can(p.Pkt) {
		return false
	}
	for k, other := range recv.Pkts {
		d := cm.Content(other.TS) - p.Content
		if d != 0 && d%playfile.PeriodSamples == 0 && can(k) {
			return false
		}
	}
	return true
}

// untangle unplaces both frames of each pair of placed frames, next in
// content order, that playout cannot give: the later one starting before
// the earlier one ends. It repeats until no pair is left.
func untangle(out []Placed) {
	for {
		var idx []int
		for k, p := range out {
			if p.Pos >= 0 {
				idx = append(idx, k)
			}
		}
		slices.SortStableFunc(idx, func(i, j int) int { return cmp.Compare(out[i].Content, out[j].Content) })
		bad := map[int]bool{}
		for n := 1; n < len(idx); n++ {
			a, b := out[idx[n-1]], out[idx[n]]
			if a.Content < b.Content && b.Pos < a.Pos+frameSamples {
				bad[idx[n-1]], bad[idx[n]] = true, true
			}
		}
		if len(bad) == 0 {
			return
		}
		for k := range bad {
			out[k].Method, out[k].Pos, out[k].Lo, out[k].Hi = Unplaced, -1, -1, -1
		}
	}
}

// placed returns the placed frames in content order.
func placed(ps []Placed) []Placed {
	var out []Placed
	for _, p := range ps {
		if p.Pos >= 0 {
			out = append(out, p)
		}
	}
	slices.SortStableFunc(out, func(a, b Placed) int { return cmp.Compare(a.Content, b.Content) })
	return out
}

// between returns the positions of cands at which n samples from content
// c fit after the frame of sk before c and before the one after, and the
// content from and to those frames.
func between(sk []Placed, c, n int64, cands []int64) (in []int64, from, to int64) {
	lo, hi := int64(-1<<62), int64(1<<62)
	from, to = lo, hi
	i, _ := slices.BinarySearchFunc(sk, c, func(p Placed, c int64) int { return cmp.Compare(p.Content, c) })
	if i > 0 {
		lo, from = sk[i-1].Pos+frameSamples, sk[i-1].Content+frameSamples
	}
	for j := i; j < len(sk); j++ {
		if sk[j].Content >= c+n {
			hi, to = sk[j].Pos, sk[j].Content
			break
		}
	}
	for _, p := range cands {
		if p >= lo && p+n <= hi {
			in = append(in, p)
		}
	}
	return in, from, to
}

// bracket returns where a frame at content c, after prev's, lies between
// the placed frames prev and next: estimated from prev by content
// distance, clamped to next, so within the closed interval of their
// positions, which bounds the error. It relies only on playout being
// monotonic.
func bracket(prev, next Placed, c int64) (est, lo, hi int64) {
	return min(prev.Pos+c-prev.Content, next.Pos), prev.Pos, next.Pos
}
