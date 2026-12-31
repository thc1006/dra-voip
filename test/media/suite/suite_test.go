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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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

func TestGroups(t *testing.T) {
	items := baseline.Items("g0b")
	runs := Groups(items, 3, 7)
	if len(runs) != 3*len(items) {
		t.Fatalf("Groups has %d runs, want %d", len(runs), 3*len(items))
	}
	for i, r := range runs {
		first := runs[i-i%3]
		if r.CaseID != first.CaseID || r.Variant != first.Variant || r.Attempt != i%3+1 {
			t.Errorf("run %d is %s %s attempt %d, want %s %s attempt %d", i, r.CaseID, r.Variant, r.Attempt, first.CaseID, first.Variant, i%3+1)
		}
	}
	if got := order(runs, 1); !slices.Equal(got, order(Plan(items, 1, 7), 1)) {
		t.Errorf("items in the order %q, want Plan's", got)
	}
}

func TestSaveLoad(t *testing.T) {
	dir := t.TempDir()
	s := Suite{ID: "s1", Environment: "g0a-podman", Purpose: "baseline", Seed: 7, Runs: Plan(baseline.Items("g0a-podman")[:2], 1, 7)}
	s.Runs[0].RunID = "r1"
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	s.Runs[1].RunID = "r2"
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil || !reflect.DeepEqual(got, s) {
		t.Errorf("Load = %+v, %v; want %+v", got, err, s)
	}
	if _, err := os.Stat(filepath.Join(dir, File+".tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Save left %s.tmp: %v", File, err)
	}
}

func TestLoadNetem(t *testing.T) {
	for _, tc := range []struct{ netem, why string }{
		{`{"delayMs":150,"jitterMs":70}`, ""},
		{`{"delayMs":100,"jitterMs":140}`, "suite.json: netem jitter 140 ms is over the delay 100 ms"},
		{`{}`, "suite.json: netem delay 0 ms"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, File), []byte(`{"suiteID":"s1","netem":`+tc.netem+`}`), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Load(dir)
		if (err == nil) != (tc.why == "") || err != nil && !strings.HasPrefix(err.Error(), tc.why) {
			t.Errorf("Load with netem %s = %v, want %q", tc.netem, err, tc.why)
		}
	}
}

func TestOnly(t *testing.T) {
	items := baseline.Items("g0a-podman")
	for _, tc := range []struct {
		list string
		want []string
	}{
		{"T8", []string{"T8 1.5s", "T8 400ms"}},
		{"T8/400ms,M01", []string{"M01 ", "T8 400ms"}},
		{"T2", []string{"T2 "}},
	} {
		got, err := Only(items, tc.list)
		var names []string
		for _, it := range got {
			names = append(names, it.CaseID+" "+it.Variant)
		}
		if err != nil || !slices.Equal(names, tc.want) {
			t.Errorf("Only(%q) = %q, %v; want %q", tc.list, names, err, tc.want)
		}
	}
	for _, list := range []string{"T8/2s", "M02", "", "M01,"} {
		if _, err := Only(items, list); err == nil {
			t.Errorf("Only(%q) = nil error, want one", list)
		}
	}
}
