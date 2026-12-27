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

import "slices"

// Roles gives, by index into the frequencies of Measure, the peer's tone
// and the tones that must be absent: the receiver's own, the third and
// the fourth.
type Roles struct {
	Peer   int
	Absent []int
}

// Thresholds are the detection thresholds, in dB, of the cell and of the
// subwindow. A tone at or over its threshold is present.
type Thresholds struct {
	CellDb, SubDb float64
}

// Coverage is the least a PASS must observe: MinCells participating
// cells and at least the fraction CMin of the nominal cells, with no run
// of more than GMax samples that no cell or subwindow checks.
type Coverage struct {
	MinCells int
	CMin     float64
	GMax     int64
}

// Hit is a tone that must be absent found present in a cell, or in
// subwindow Sub of it; Sub is -1 for the cell itself.
type Hit struct {
	Cell, Sub, Tone int
	LevelDb         float64
}

// PassResult is the PASS judgment of one direction. Result is pass, fail
// or void, and Reasons holds the keys of what failed or voided it.
type PassResult struct {
	Result        string
	Reasons       []string
	Hits          []Hit
	Participating int
	// Bracketed is the cells left out because a marker may lie in them.
	Bracketed int
	Nominal   int
	WithPeer  int
	// SubOnly is the samples checked only in subwindows; Unchecked and
	// LongestUnchecked are those no check covers.
	SubOnly, Unchecked, LongestUnchecked int64
}

// Pass judges window: no cell or subwindow may hold a tone that must be
// absent, at least the fraction p of the participating cells must hold
// the peer's tone, and the coverage must be met. Either violation, once
// seen, fails the direction whatever the coverage; a direction without
// one is void short of coverage, as is one with no participating cell, or
// one whose bracketed cells, if none held the peer's tone, would take it
// under p. The reasons say which.
func Pass(window Span, cells []Cell, l Levels, r Roles, t Thresholds, c Coverage, p float64) PassResult {
	var res PassResult
	if len(cells) > 0 {
		res.Nominal = int((window.To - window.From) / (cells[0].To - cells[0].From))
	}
	var checked []Span
	for i, cell := range cells {
		if cell.Participates {
			res.Participating++
			checked = append(checked, cell.Span)
			if l.Cells[i][r.Peer] >= t.CellDb {
				res.WithPeer++
			}
			res.Hits = append(res.Hits, hits(i, -1, l.Cells[i], r, t.CellDb)...)
		}
		if cell.Why == "bracket" {
			res.Bracketed++
		}
		for j, s := range cell.Subs {
			checked = append(checked, s)
			res.SubOnly += s.To - s.From
			res.Hits = append(res.Hits, hits(i, j, l.Subs[i][j], r, t.SubDb)...)
		}
	}
	res.Unchecked, res.LongestUnchecked = gaps(window, checked)
	hidden := res.Bracketed > 0 && float64(res.WithPeer) < p*float64(res.Participating+res.Bracketed)
	if hidden || res.Participating < c.MinCells || float64(res.Participating) < c.CMin*float64(res.Nominal) {
		res.Reasons = append(res.Reasons, "observation-requirement/coverage")
	}
	if res.LongestUnchecked > c.GMax {
		res.Reasons = append(res.Reasons, "declared-limit/gap")
	}
	// With no participating cell nothing is short: 0 < 0 is false.
	short := float64(res.WithPeer) < p*float64(res.Participating)
	if short {
		res.Reasons = append(res.Reasons, "acceptance-limit/p-percent")
	}
	switch {
	case len(res.Hits) > 0:
		res.Result = "fail"
		res.Reasons = append(res.Reasons, "content/pass")
	case short:
		res.Result = "fail"
	case len(res.Reasons) > 0:
		res.Result = "void"
	default:
		res.Result = "pass"
	}
	return res
}

func hits(cell, sub int, l [4]float64, r Roles, thr float64) []Hit {
	var out []Hit
	for _, a := range r.Absent {
		if l[a] >= thr {
			out = append(out, Hit{Cell: cell, Sub: sub, Tone: a, LevelDb: l[a]})
		}
	}
	return out
}

// gaps returns the total and the longest run of window outside checked.
func gaps(window Span, checked []Span) (total, longest int64) {
	slices.SortFunc(checked, func(a, b Span) int { return int(a.From - b.From) })
	at := window.From
	for _, s := range append(checked, Span{window.To, window.To}) {
		if s.From > at {
			total += s.From - at
			longest = max(longest, s.From-at)
		}
		at = max(at, s.To)
	}
	return total, longest
}
