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

package suite

import (
	"fmt"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/baseline"
)

func order(runs []Run, attempt int) []string {
	var o []string
	for _, r := range runs {
		if r.Attempt == attempt {
			o = append(o, fmt.Sprintf("%s %s", r.CaseID, r.Variant))
		}
	}
	return o
}

func TestPlanRunsEachItemOncePerRound(t *testing.T) {
	items := baseline.Items("g0a-podman")
	runs := Plan(items, 3, 7)
	if len(runs) != 3*len(items) {
		t.Fatalf("Plan has %d runs, want %d", len(runs), 3*len(items))
	}
	var table []string
	for _, it := range items {
		table = append(table, fmt.Sprintf("%s %s", it.CaseID, it.Variant))
	}
	want := slices.Sorted(slices.Values(table))
	for a := 1; a <= 3; a++ {
		got := order(runs, a)
		if slices.Equal(got, table) {
			t.Errorf("round %d is in the table's order, want it shuffled", a)
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("round %d runs %q, want %q", a, got, want)
		}
	}
	if slices.Equal(order(runs, 1), order(runs, 2)) {
		t.Errorf("rounds 1 and 2 have the same order %q", order(runs, 1))
	}
}

func TestPlanFollowsSeed(t *testing.T) {
	items := baseline.Items("g0a-podman")
	a, b, c := Plan(items, 3, 7), Plan(items, 3, 7), Plan(items, 3, 8)
	if !slices.EqualFunc(a, b, func(x, y Run) bool { return x.CaseID == y.CaseID && x.Variant == y.Variant }) {
		t.Errorf("two plans of seed 7 differ")
	}
	if slices.Equal(order(a, 1), order(c, 1)) {
		t.Errorf("seeds 7 and 8 give round 1 the same order %q", order(a, 1))
	}
}
