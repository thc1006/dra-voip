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

package judge

import (
	"fmt"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/grid"
)

// PreRules are what the cells before an injection must meet: PASS's tone
// conditions, N participating cells within Span nominal cells, and no
// unchecked run of more than GMax frames.
type PreRules struct {
	Roles      grid.Roles
	Thresholds grid.Thresholds
	P          float64
	N, Span    int
	GMax       int64
}

// PreInjection judges the cells of direction d's recording wav before an
// injection. From the last cell that ends by before, the injection's
// lower bound in frames, it goes back to the N-th participating cell.
// Those cells and every subwindow between must meet PASS's tone
// conditions, without PASS's coverage but for its rule on bracketed
// cells; they may span at most Span nominal cells, and leave no run over
// GMax unchecked. Short of any of these, the injection is invalid.
func PreInjection(d Direction, wav string, cells []grid.Cell, l grid.Levels, before int64, r PreRules) Judgment {
	j := Judgment{Direction: d, Kind: InjectionPreconditions, Result: Holds, Evidence: []string{wav}}
	last := -1
	for i, c := range cells {
		if c.To <= before {
			last = i
		}
	}
	first, n := last+1, 0
	for i := last; i >= 0 && n < r.N; i-- {
		first = i
		if cells[i].Participates {
			n++
		}
	}
	var why []string
	if n < r.N {
		why = append(why, ObservationPreInjectionCells.Reason(fmt.Sprintf("%d participating cells before E_min, want %d", n, r.N)))
	}
	if n > 0 {
		in := cells[first : last+1]
		span := grid.Span{From: in[0].From, To: in[len(in)-1].To}
		lv := grid.Levels{Cells: l.Cells[first : last+1], Subs: l.Subs[first : last+1]}
		res := grid.Pass(span, in, lv, r.Roles, r.Thresholds, grid.Coverage{GMax: r.GMax}, r.P)
		if res.Result == "fail" {
			why = append(why, ObservationPreInjectionCells.Reason("they fail PASS's tone conditions: "+strings.Join(res.Reasons, ", ")))
		}
		if slices.Contains(res.Reasons, string(ObservationCoverage)) {
			why = append(why, ObservationPreInjectionCells.Reason(fmt.Sprintf("%d more lie in a marker's bracket", res.Bracketed)))
		}
		if len(in) > r.Span {
			why = append(why, LimitPreInjectionSpan.Reason(fmt.Sprintf("they span %d nominal cells, at most %d", len(in), r.Span)))
		}
		if slices.Contains(res.Reasons, "declared-limit/gap") {
			why = append(why, LimitPreInjectionGap.Reason(fmt.Sprintf("%d frames unchecked, at most %d", res.LongestUnchecked, r.GMax)))
		}
	}
	if why != nil {
		j.Result, j.Reasons = InjectionInvalid, why
	}
	return j
}

// Unaffected judges that the direction an injection leaves alone passed
// over the same time, as res, its PASS there, says.
func Unaffected(d Direction, wav string, res grid.PassResult) Judgment {
	j := Judgment{Direction: d, Kind: InjectionPreconditions, Result: Holds, Evidence: []string{wav}}
	if res.Result != "pass" {
		j.Result = InjectionInvalid
		j.Reasons = []string{ObservationUnaffectedPass.Reason("PASS is " + res.Result + ": " + strings.Join(res.Reasons, ", "))}
	}
	return j
}
