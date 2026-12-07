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
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/playfile"
)

// Method is how a marker or frame was placed in the recording.
type Method int

const (
	Unplaced Method = iota
	// Exact is an exact match of the samples.
	Exact
	// Correlated is the normalized correlation peak, for marker samples.
	Correlated
	// Bracketed is clamped between the nearest placed frames.
	Bracketed
)

// MarkerHit is a marker of the source play file that the stream carried
// whole, and where the recording has it.
type MarkerHit struct {
	Second int
	// Content is the play file position of the marker's first sample.
	Content int64
	// Arrival is the capture time of the packet with that sample.
	Arrival time.Time
	// Pos is the recording position of that sample, -1 if not located.
	Pos    int64
	Method Method
	// Residual is 1 minus the normalized correlation with the reference
	// marker at Pos.
	Residual float64
}

// LocateMarkers finds in wav the markers of play that recv carried whole,
// recv placed in play by cm. A marker is located where wav holds its
// reference samples (playfile.Reference). Where it does in more than one
// place, only the places between the markers before and after it that
// match once are kept, and it is located if one remains. A marker not
// located so is located at the correlation peak between the exactly
// located markers around it, if m2 accepts the peak. Two markers located
// out of play order are both dropped, until all are in order.
func LocateMarkers(wav []int16, recv Stream, cm ContentMap, play playfile.Spec, m2 Method2) []MarkerHit {
	ref := playfile.Reference(playfile.Build(play))
	var hits []MarkerHit
	var cands [][]int64
	for sec := range play.Seconds {
		m := playfile.MarkerStart(play, sec)
		at, ok := received(recv, cm, m, playfile.MarkerSamples)
		if !ok {
			continue
		}
		hits = append(hits, MarkerHit{Second: sec, Content: m, Arrival: at, Pos: -1})
		cands = append(cands, find(wav, ref[m:m+playfile.MarkerSamples], 0, int64(len(wav))))
	}
	for i, c := range cands {
		if len(c) == 1 {
			hits[i].Pos = c[0]
		}
	}
	for i, c := range cands {
		if len(c) < 2 {
			continue
		}
		lo, hi := neighbors(hits, i)
		var in []int64
		for _, p := range c {
			if p > lo && p < hi {
				in = append(in, p)
			}
		}
		if len(in) == 1 {
			hits[i].Pos = in[0]
		}
	}
	for i := range hits {
		if hits[i].Pos >= 0 {
			hits[i].Method = Exact
		}
	}
	var corr []MarkerHit
	for i, h := range hits {
		if h.Pos >= 0 {
			continue
		}
		lo, hi := neighbors(hits, i)
		x := ref[h.Content : h.Content+playfile.MarkerSamples]
		if p, best, second, ok := Peak(wav, x, lo+1, hi-1); ok && m2.Accept(best, second) {
			h.Pos, h.Method, h.Residual = p, Correlated, 1-best
			corr = append(corr, h)
		}
	}
	for _, h := range corr {
		hits[slices.IndexFunc(hits, func(x MarkerHit) bool { return x.Second == h.Second })] = h
	}
	// Positions rise with content: drop both of each pair that does not,
	// until none is left.
	for {
		var located []int
		for i := range hits {
			if hits[i].Pos >= 0 {
				located = append(located, i)
			}
		}
		bad := map[int]bool{}
		for k := 1; k < len(located); k++ {
			if a, b := located[k-1], located[k]; hits[b].Pos <= hits[a].Pos {
				bad[a], bad[b] = true, true
			}
		}
		if len(bad) == 0 {
			return hits
		}
		for i := range bad {
			hits[i].Pos, hits[i].Method, hits[i].Residual = -1, Unplaced, 0
		}
	}
}

// received returns the capture time of the packet of s with content
// position from, and whether s carried every sample from from to from+n.
func received(s Stream, cm ContentMap, from, n int64) (time.Time, bool) {
	var at time.Time
	got := make([]bool, n)
	for _, p := range s.Pkts {
		c := cm.Content(p.TS)
		for k := max(c, from); k < min(c+int64(len(p.Samples)), from+n); k++ {
			got[k-from] = true
		}
		if c <= from && from < c+int64(len(p.Samples)) && at.IsZero() {
			at = p.At
		}
	}
	return at, !slices.Contains(got, false)
}

// find returns the positions from lo to hi, inclusive, at which wav holds
// x.
func find(wav, x []int16, lo, hi int64) []int64 {
	var out []int64
	for p := max(lo, 0); p <= min(hi, int64(len(wav)-len(x))); p++ {
		if slices.Equal(wav[p:p+int64(len(x))], x) {
			out = append(out, p)
		}
	}
	return out
}

// neighbors returns the positions of the nearest located hits before and
// after hits[i], or -1 and the largest int64 without one.
func neighbors(hits []MarkerHit, i int) (lo, hi int64) {
	lo, hi = -1, 1<<62
	for j := i - 1; j >= 0; j-- {
		if hits[j].Pos >= 0 {
			lo = hits[j].Pos
			break
		}
	}
	for j := i + 1; j < len(hits); j++ {
		if hits[j].Pos >= 0 {
			hi = hits[j].Pos
			break
		}
	}
	return lo, hi
}
