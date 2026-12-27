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

package grid

import (
	"math"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
)

var (
	// A receives B's tone; its own and C's and D's must be absent.
	roleA = Roles{Peer: 1, Absent: []int{0, 2, 3}}
	thr   = Thresholds{CellDb: -27, SubDb: -25}
	cov   = Coverage{MinCells: 20, CMin: 0.5, GMax: 4000}
)

// call returns seconds of B's tone with B's markers, as A records it,
// with tone f mixed in for 80 ms after each marker if f is not 0.
func call(seconds int, f float64) ([]int16, []Exclude) {
	wav := playfile.Reference(playfile.Build(playfile.Spec{UA: "ua-b", Freq: tone.Frequencies[1], Amplitude: 8192, Seconds: seconds}))
	var ex []Exclude
	for s := range seconds {
		m := Span{int64(s) * 8000, int64(s)*8000 + 160}
		ex = append(ex, Exclude{Span: m})
		if f != 0 {
			for i, v := range tone.Sine(f, 8192, 0, sampleRate, 640) {
				wav[m.To+int64(i)] = int16(max(min(int(wav[m.To+int64(i)])+int(v), math.MaxInt16), math.MinInt16))
			}
		}
	}
	return wav, ex
}

func judge(wav []int16, window Span, ex []Exclude) PassResult {
	cells := Plan(int64(len(wav)), window, ex, g0)
	return Pass(window, cells, Measure(wav, cells, tone.Frequencies, 8192), roleA, thr, cov, 0.95)
}

func TestPassClean(t *testing.T) {
	wav, ex := call(10, 0)
	r := judge(wav, Span{8000, 76000}, ex)
	// 85 cells, of which the 9 marker cells only get subwindows.
	if r.Result != "pass" || len(r.Reasons) > 0 || r.Nominal != 85 || r.Participating != 76 || r.WithPeer != 76 || r.SubOnly != 9*640 || r.LongestUnchecked != 160 {
		t.Errorf("clean call: %+v", r)
	}
}

func TestPassOwnInSubwindow(t *testing.T) {
	wav, ex := call(10, tone.Frequencies[2])
	r := judge(wav, Span{8000, 76000}, ex)
	if r.Result != "fail" || !slices.Contains(r.Reasons, "content/pass") || len(r.Hits) == 0 {
		t.Fatalf("third tone after the markers: %+v", r)
	}
	// The participating cells never see it: only the marker cells'
	// subwindows do.
	for _, h := range r.Hits {
		if h.Cell%10 != 0 || h.Sub < 0 || h.Tone != 2 {
			t.Errorf("hit %+v, want tone 2 in a subwindow of a marker cell", h)
		}
	}
}

// synthetic returns n cells of 800 samples from 0, the first k of them
// participating, with the peer's tone in each.
func synthetic(n, k int) ([]Cell, Levels) {
	cells := make([]Cell, n)
	l := Levels{Cells: make([][4]float64, n), Subs: make([][][4]float64, n)}
	for i := range cells {
		cells[i] = Cell{Index: i, Span: Span{int64(i) * 800, int64(i+1) * 800}, Participates: i < k}
		l.Cells[i] = [4]float64{-60, 0, -60, -60}
	}
	return cells, l
}

// TestPassCoverageVoid checks each coverage bound at and one past it,
// and the same coverage with the unchecked cells together or spread.
func TestPassCoverageVoid(t *testing.T) {
	for _, c := range []struct {
		name         string
		n, k, spread int // n cells, k participating, every spread-th
		gmax         int64
		want, reason string
	}{
		{"20 cells", 20, 20, 1, 1 << 40, "pass", ""},
		{"19 cells", 19, 19, 1, 1 << 40, "void", "observation-requirement/coverage"},
		{"under half", 50, 24, 1, 1 << 40, "void", "observation-requirement/coverage"},
		{"gap at G_max", 50, 25, 1, 25 * 800, "pass", ""},
		{"gap over G_max", 50, 25, 1, 25*800 - 1, "void", "declared-limit/gap"},
		// Coverage is in cells of 800 samples; 50% of 50 is 25 and
		// of 51 is 25.5.
		{"one over half of 50", 50, 26, 1, 1 << 40, "pass", ""},
		{"one under half of 51", 51, 25, 1, 1 << 40, "void", "observation-requirement/coverage"},
		{"one over half of 51", 51, 26, 1, 1 << 40, "pass", ""},
		// G_max is 4000 samples (500 ms), the gap 5 cells of 800.
		{"gap 4000 of 4000", 40, 35, 1, 4000, "pass", ""},
		{"gap 4000 of 3999", 40, 35, 1, 3999, "void", "declared-limit/gap"},
		{"gap 4000 of 4001", 40, 35, 1, 4001, "pass", ""},
		{"gap 3200 of 4000", 40, 36, 1, 4000, "pass", ""},
		{"gap 4800 of 4000", 40, 34, 1, 4000, "void", "declared-limit/gap"},
		{"half together", 40, 20, 1, 800, "void", "declared-limit/gap"},
		{"half spread", 40, 20, 2, 800, "pass", ""},
		{"no cells", 4, 0, 1, 1 << 40, "void", "observation-requirement/coverage"},
	} {
		cells, l := synthetic(c.n, c.n)
		for i := range cells {
			cells[i].Participates = i%c.spread == 0 && i/c.spread < c.k
		}
		r := Pass(Span{0, int64(c.n) * 800}, cells, l, roleA, thr, Coverage{MinCells: 20, CMin: 0.5, GMax: c.gmax}, 0.95)
		if r.Result != c.want || (c.reason != "" && !slices.Contains(r.Reasons, c.reason)) || r.Nominal != c.n {
			t.Errorf("%s: %s %q, %d nominal; want %s %q", c.name, r.Result, r.Reasons, r.Nominal, c.want, c.reason)
		}
	}
	// A window across cell ends: 20 nominal cells in 21.
	cells, l := synthetic(21, 21)
	cells[0].Participates, cells[20].Participates = false, false
	if r := Pass(Span{400, 16400}, cells, l, roleA, thr, cov, 0.95); r.Nominal != 20 {
		t.Errorf("window from 400 to 16400: %d nominal cells, want 20", r.Nominal)
	}
}

// TestPassBracketed voids a direction whose bracketed cells and cells
// without the peer's tone are together more than the fraction 1-p.
func TestPassBracketed(t *testing.T) {
	for _, c := range []struct {
		name               string
		bracketed, without int
		want               string
		reasons            []string
	}{
		{"5 of 100 bracketed", 5, 0, "pass", nil},
		{"6 of 100 bracketed", 6, 0, "void", []string{"observation-requirement/coverage"}},
		{"3 bracketed and 2 others without the tone", 3, 2, "pass", nil},
		{"3 bracketed and 3 others without the tone", 3, 3, "void", []string{"observation-requirement/coverage"}},
		{"none bracketed and 5 without the tone", 0, 5, "pass", nil},
		{"6 bracketed and 6 others without the tone", 6, 6, "fail", []string{"observation-requirement/coverage", "acceptance-limit/p-percent"}},
		{"none bracketed and 6 without the tone", 0, 6, "fail", []string{"acceptance-limit/p-percent"}},
	} {
		cells, l := synthetic(100, 100)
		for i := range c.bracketed {
			cells[10*i].Participates, cells[10*i].Why = false, "bracket"
		}
		for i := range c.without {
			l.Cells[10*i+5][roleA.Peer] = -60
		}
		r := Pass(Span{0, 100 * 800}, cells, l, roleA, thr, cov, 0.95)
		if r.Result != c.want || !slices.Equal(r.Reasons, c.reasons) || r.Bracketed != c.bracketed {
			t.Errorf("%s: %s %q, %d bracketed; want %s %q", c.name, r.Result, r.Reasons, r.Bracketed, c.want, c.reasons)
		}
	}
}

// TestPassVoidKeepsHits fails what was seen whatever the coverage.
func TestPassVoidKeepsHits(t *testing.T) {
	cells, l := synthetic(19, 19)
	// A level at the threshold is present.
	l.Cells[3][2] = -27
	r := Pass(Span{0, 19 * 800}, cells, l, roleA, thr, cov, 0.95)
	if r.Result != "fail" || !slices.Contains(r.Reasons, "observation-requirement/coverage") || len(r.Hits) != 1 || r.Hits[0] != (Hit{Cell: 3, Sub: -1, Tone: 2, LevelDb: -27}) {
		t.Errorf("hit without coverage: %+v", r)
	}
	// 17 of 19 cells with the peer is short of P, coverage or not.
	l.Cells[3][2], l.Cells[4][1], l.Cells[5][1] = -60, -60, -60
	if r := Pass(Span{0, 19 * 800}, cells, l, roleA, thr, cov, 0.95); r.Result != "fail" || !slices.Equal(r.Reasons, []string{"observation-requirement/coverage", "acceptance-limit/p-percent"}) {
		t.Errorf("short of P without coverage: %+v", r)
	}
	cells, l = synthetic(20, 20)
	l.Cells[4][1], l.Cells[5][1] = -60, -27
	if r := Pass(Span{0, 20 * 800}, cells, l, roleA, thr, cov, 0.95); r.Result != "pass" {
		t.Errorf("19 of 20 cells with the peer, one at the threshold: %+v", r)
	}
	l.Cells[5][1] = -27.0001
	if r := Pass(Span{0, 20 * 800}, cells, l, roleA, thr, cov, 0.95); r.Result != "fail" || !slices.Equal(r.Reasons, []string{"acceptance-limit/p-percent"}) {
		t.Errorf("18 of 20 cells with the peer: %+v", r)
	}
	// Subwindows have their own threshold, -25 dB.
	l.Cells[5][1] = 0
	cells[7].Participates, cells[7].Subs = false, []Span{{5600, 5920}}
	for level, hit := range map[float64]bool{-26: false, -25: true} {
		l.Subs[7] = [][4]float64{{-60, 0, level, -60}}
		if r := Pass(Span{0, 20 * 800}, cells, l, roleA, thr, Coverage{MinCells: 19, CMin: 0.5, GMax: 800}, 0.95); (len(r.Hits) == 1) != hit {
			t.Errorf("C's tone at %g dB in a subwindow: hits %v, want %v", level, r.Hits, hit)
		}
	}
}
