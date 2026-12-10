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

package calib

import (
	"math"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/grid"
)

func power(db float64) float64 { return math.Pow(10, db/10) }

// PassLevels returns the peer's level in each participating cell, and the
// extremes over those cells and over every subwindow, as PASS checks them.
func PassLevels(cells []grid.Cell, l grid.Levels, r grid.Roles) (peer []float64, cell, sub Levels) {
	cell, sub = empty(), empty()
	for i, c := range cells {
		if c.Participates {
			peer = append(peer, power(l.Cells[i][r.Peer]))
			cell.add(l.Cells[i], r)
		}
		for _, s := range l.Subs[i] {
			sub.add(s, r)
		}
	}
	return peer, cell.orZero(), sub.orZero()
}

func empty() Levels {
	return Levels{math.Inf(1), math.Inf(-1), math.Inf(1), math.Inf(-1)}
}

// orZero returns v, or zero if nothing was added, as JSON has no Inf.
func (v Levels) orZero() Levels {
	if math.IsInf(v.PresentMin, 1) {
		return Levels{}
	}
	return v
}

func (v *Levels) add(db [4]float64, r grid.Roles) {
	p := power(db[r.Peer])
	v.PresentMin, v.PresentMax = min(v.PresentMin, p), max(v.PresentMax, p)
	for _, a := range r.Absent {
		p := power(db[a])
		v.AbsentMin, v.AbsentMax = min(v.AbsentMin, p), max(v.AbsentMax, p)
	}
}

// NegativeLevels returns each participating cell of a negative window
// with the peer's level, placed after eMax, the frame of the injection's
// E_max in the recording.
func NegativeLevels(cells []grid.Cell, l grid.Levels, peer int, eMax int64) []NegativeCell {
	var out []NegativeCell
	for i, c := range cells {
		if c.Participates {
			out = append(out, NegativeCell{FromMs: float64(c.From-eMax) / 8, Level: power(l.Cells[i][peer])})
		}
	}
	return out
}

// AnchorGapMax returns the largest upper bound of the gap between two
// adjacent ordinary anchors of r, 0 with fewer than two. With cut, only
// the gaps anchors.Paused checks in reads count: from the last anchor
// before cut.Lower, the injection, to the first after cut.Upper, the
// negative window's start, ns on the main time line.
func AnchorGapMax(r anchors.Result, reads []anchors.Read, cut *anchors.Span) time.Duration {
	if cut != nil {
		return time.Duration(anchors.Paused(r, reads, cut.Lower, cut.Upper, 0, math.MaxInt64).Widest.Upper)
	}
	var most int64
	for i := 1; i < len(r.Ordinary); i++ {
		most = max(most, anchors.Gap(r.Ordinary[i-1], r.Ordinary[i]).Upper)
	}
	return time.Duration(most)
}

// BracketWidthMax returns the widest bracket of the frames placed.
func BracketWidthMax(placed []align.Placed) time.Duration {
	var most int64
	for _, p := range placed {
		most = max(most, p.Hi-p.Lo)
	}
	return time.Duration(most) * time.Second / 8000
}
