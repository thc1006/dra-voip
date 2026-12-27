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

package judge_test

import (
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/grid"
	"github.com/thc1006/dra-voip/test/media/judge"
)

// preRules wants 4 participating cells before E_min, within 8 nominal
// cells, with nothing unchecked for over 300 ms (2400 frames).
var preRules = judge.PreRules{Roles: grid.Roles{Peer: 1, Absent: []int{0, 2, 3}},
	Thresholds: grid.Thresholds{CellDb: -27, SubDb: -25}, P: 0.95, N: 4, Span: 8, GMax: 2400}

// preCells returns 20 cells of 800 frames. Those in out do not take part,
// those in subs carry one subwindow, and those in own hold the receiver's
// own tone; every participating cell holds the peer's.
func preCells(out, subs, own []int) ([]grid.Cell, grid.Levels) {
	var cells []grid.Cell
	var l grid.Levels
	for i := range 20 {
		c := grid.Cell{Index: i, Span: grid.Span{From: int64(800 * i), To: int64(800 * (i + 1))}, Participates: !slices.Contains(out, i)}
		lv := [4]float64{-60, 0, -60, -60}
		if slices.Contains(own, i) {
			lv[0] = 0
		}
		var sl [][4]float64
		if slices.Contains(subs, i) {
			c.Subs = []grid.Span{{From: c.From, To: c.From + 320}}
			sl = append(sl, lv)
		}
		cells = append(cells, c)
		l.Cells = append(l.Cells, lv)
		l.Subs = append(l.Subs, sl)
	}
	return cells, l
}

// TestPreInjection takes the cells that end by E_min's lower bound, frame
// 12000, so cell 14 back, skipping those that do not take part.
func TestPreInjection(t *testing.T) {
	for _, tc := range []struct {
		name           string
		out, subs, own []int
		want           []string
	}{
		{"four cells", nil, nil, nil, nil},
		{"skipping two", []int{13, 14}, []int{13}, nil, nil},
		{"own tone in a cell after E_min", nil, nil, []int{15}, nil},
		{"own tone in one of them", nil, nil, []int{12}, []string{"observation-requirement/pre-injection-cells"}},
		{"own tone in a subwindow between them", []int{13}, []int{13}, []int{13}, []string{"observation-requirement/pre-injection-cells"}},
		{"span of 8 nominal cells", []int{11, 12, 13, 14}, []int{11, 12, 13, 14}, nil, nil},
		{"span of 9 nominal cells", []int{10, 11, 12, 13, 14}, []int{10, 11, 12, 13, 14}, nil, []string{"declared-limit/pre-injection-span"}},
		{"unchecked 2400 frames", []int{11, 12, 13}, nil, nil, nil},
		{"unchecked 3200 frames", []int{10, 11, 12, 13}, nil, nil, []string{"declared-limit/pre-injection-gap"}},
		{"unchecked after the last of them", []int{11, 12, 13, 14}, nil, nil, []string{"declared-limit/pre-injection-gap"}},
		{"too few cells", []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}, nil, nil,
			[]string{"observation-requirement/pre-injection-cells", "declared-limit/pre-injection-span", "declared-limit/pre-injection-gap"}},
	} {
		cells, l := preCells(tc.out, tc.subs, tc.own)
		j := judge.PreInjection(dir, "ua-b/out/rec.wav", cells, l, 12000, preRules)
		var got []string
		for _, r := range j.Reasons {
			got = append(got, string(judge.KeyOf(r)))
		}
		want := judge.Holds
		if tc.want != nil {
			want = judge.InjectionInvalid
		}
		if j.Result != want || !slices.Equal(got, tc.want) || j.Kind != judge.InjectionPreconditions {
			t.Errorf("%s: %s %s %q, want injection-preconditions %s %q", tc.name, j.Kind, j.Result, j.Reasons, want, tc.want)
		}
	}
}

// TestPreInjectionOneOver is one participating cell short of N, when the
// injection comes at frame 2400, and an unchecked run of 2400 frames one
// over a G_max of 2399.
func TestPreInjectionOneOver(t *testing.T) {
	cells, l := preCells(nil, nil, nil)
	j := judge.PreInjection(dir, "ua-b/out/rec.wav", cells, l, 2400, preRules)
	if want := []string{"observation-requirement/pre-injection-cells"}; !slices.Equal(keys(j), want) {
		t.Errorf("three cells: %q, want %q", j.Reasons, want)
	}
	rules := preRules
	rules.GMax = 2399
	cells, l = preCells([]int{11, 12, 13}, nil, nil)
	j = judge.PreInjection(dir, "ua-b/out/rec.wav", cells, l, 12000, rules)
	if want := []string{"declared-limit/pre-injection-gap"}; !slices.Equal(keys(j), want) {
		t.Errorf("2400 frames unchecked: %q, want %q", j.Reasons, want)
	}
}

// TestPreInjectionBracketed refuses cells before the injection with one
// among them that a marker's bracket hides.
func TestPreInjectionBracketed(t *testing.T) {
	cells, l := preCells([]int{13}, nil, nil)
	cells[13].Why = "bracket"
	j := judge.PreInjection(dir, "ua-b/out/rec.wav", cells, l, 12000, preRules)
	if want := []string{"observation-requirement/pre-injection-cells"}; j.Result != judge.InjectionInvalid || !slices.Equal(keys(j), want) {
		t.Errorf("%s %q, want injection-invalid %q", j.Result, j.Reasons, want)
	}
}

// TestUnaffected wants the direction the injection leaves alone to pass.
func TestUnaffected(t *testing.T) {
	ok := judge.Unaffected(dir, "ua-a/out/rec.wav", grid.PassResult{Result: "pass"})
	if ok.Result != judge.Holds || ok.Reasons != nil {
		t.Errorf("pass: %s %q, want holds", ok.Result, ok.Reasons)
	}
	for _, r := range []string{"fail", "void"} {
		j := judge.Unaffected(dir, "ua-a/out/rec.wav", grid.PassResult{Result: r, Reasons: []string{"observation-requirement/coverage"}})
		want := []string{"observation-requirement/unaffected-pass: PASS is " + r + ": observation-requirement/coverage"}
		if j.Result != judge.InjectionInvalid || !slices.Equal(j.Reasons, want) {
			t.Errorf("%s: %s %q, want injection-invalid %q", r, j.Result, j.Reasons, want)
		}
	}
}
