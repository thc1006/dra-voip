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

package g3

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Three attempts of an arm make two pairs, one of each order: the third
// has a run that is INVALID. A step that one run did not see is in no
// difference.
func TestReadPairs(t *testing.T) {
	// expansion is a run whose relay was Ready ready seconds after the
	// request, or never if 0, and whose call had a gap of gap seconds: a
	// sum of powers of 2, which at does not round.
	expansion := func(ready, gap float64) string {
		stamp := func(s float64) string { return at(s).Format(time.RFC3339Nano) }
		s := fmt.Sprintf(`{"accepted": %q, "gaps": [{"start": %q, "end": %q}, {"start": %q, "end": %q}]`, stamp(1), stamp(1), stamp(1.0078125), stamp(2), stamp(2+gap))
		if ready > 0 {
			s += fmt.Sprintf(`, "ready": %q`, stamp(1+ready))
		}
		return s + "}"
	}
	run := func(purpose, verdict string) string {
		return fmt.Sprintf(`{"purpose": %q, "verdict": {"value": %q}}`, purpose, verdict)
	}
	root := t.TempDir()
	for f, s := range map[string]string{
		"1/plan.json": `{"attempt": 1, "variants": ["dra", "baseline"]}`, "2/plan.json": `{"attempt": 2, "variants": ["baseline", "dra"]}`, "3/plan.json": `{"attempt": 3, "variants": ["dra", "baseline"]}`,
		"1/dra/run.json": run("formal", "PASS"), "1/dra/expansion.json": expansion(3, 0.046875),
		"1/baseline/run.json": run("formal", "PASS"), "1/baseline/expansion.json": expansion(2, 0.03125),
		"2/dra/run.json": run("formal", "PASS"), "2/dra/expansion.json": expansion(5, 0.0625),
		"2/baseline/run.json": run("formal", "FAIL"), "2/baseline/expansion.json": expansion(0, 0.5), "2/baseline/gave-up": "x",
		"3/dra/run.json": run("formal", "PASS"), "3/dra/expansion.json": expansion(50, 0.046875),
		"3/baseline/run.json": run("formal", "INVALID"), "3/baseline/expansion.json": expansion(2, 0.03125),
	} {
		writeFile(t, filepath.Join(root, f), s)
	}
	dirs := []string{filepath.Join(root, "1"), filepath.Join(root, "2"), filepath.Join(root, "3")}
	got, err := ReadPairs(dirs, true)
	if err != nil || len(got) != 1 {
		t.Fatalf("ReadPairs = %+v, %v, want one arm", got, err)
	}
	if l := got[0].Left; len(l) != 1 || !strings.Contains(l[0], filepath.Join("3", "baseline")) {
		t.Errorf("Left = %q, want the third attempt's baseline", l)
	}
	got[0].Left = nil
	want := Pairs{Arm: "baseline", Pairs: 2, First: map[string]int{"dra": 1, "baseline": 1}, GaveUp: map[string]int{"baseline": 1}, Failed: map[string]int{"baseline": 1},
		Steps: []Step{
			{Name: "ready", DRA: spread([]float64{3000, 5000}), Arm: spread([]float64{2000}), Diff: spread([]float64{-1000}), DiffDRAFirst: spread([]float64{-1000})},
			{Name: "gap", DRA: spread([]float64{46.875, 62.5}), Arm: spread([]float64{31.25, 500}), Diff: spread([]float64{-15.625, 437.5}),
				DiffDRAFirst: spread([]float64{-15.625}), DiffArmFirst: spread([]float64{437.5}), DropOne: &[2]float64{-15.625, 437.5}},
		}}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("ReadPairs = %+v, want %+v", got[0], want)
	}

	writeFile(t, filepath.Join(root, "1", "dra", "run.json"), run("check", "PASS"))
	if got, err := ReadPairs(dirs[:1], true); err != nil || got[0].Pairs != 0 || len(got[0].Left) != 1 {
		t.Errorf("ReadPairs of formal runs with a check = %+v, %v, want no pair", got, err)
	}
	if got, err := ReadPairs(dirs[:1], false); err != nil || got[0].Pairs != 1 {
		t.Errorf("ReadPairs with a check = %+v, %v, want a pair", got, err)
	}
	writeFile(t, filepath.Join(root, "1", "plan.json"), `{"variants": ["baseline"]}`)
	if got, err := ReadPairs(dirs[:1], false); err == nil {
		t.Errorf("ReadPairs of an attempt without dra = %+v, want an error", got)
	}
}

func TestSpread(t *testing.T) {
	for _, tc := range []struct {
		v    []float64
		want *Spread
	}{
		{nil, nil},
		{[]float64{7}, &Spread{N: 1, Median: 7, Q1: 7, Q3: 7, Min: 7, Max: 7}},
		{[]float64{16, 0, 8, 4}, &Spread{N: 4, Median: 6, Q1: 3, Q3: 10, Min: 0, Max: 16}},
		{[]float64{9, 1, 5, 2, 7}, &Spread{N: 5, Median: 5, Q1: 2, Q3: 7, Min: 1, Max: 9}},
		{[]float64{8, 0, 1, 2, 4, 16}, &Spread{N: 6, Median: 3, Q1: 1.25, Q3: 7, Min: 0, Max: 16}},
	} {
		if got := spread(tc.v); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("spread(%v) = %+v, want %+v", tc.v, got, tc.want)
		}
	}
}

// dropOne gives the ends of the medians that are left when each number in
// turn is left out.
func TestDropOne(t *testing.T) {
	for _, tc := range []struct {
		v    []float64
		want *[2]float64
	}{
		{nil, nil},
		{[]float64{7}, nil},
		{[]float64{9, 1, 4}, &[2]float64{2.5, 6.5}},
		{[]float64{4, 100, 2, 6}, &[2]float64{4, 6}},
	} {
		if got := dropOne(tc.v); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("dropOne(%v) = %v, want %v", tc.v, got, tc.want)
		}
	}
}

// Formal pairs are of different attempts at one commit. Checks may share
// both.
func TestReadPairsOfOneSeries(t *testing.T) {
	for _, tc := range []struct{ name, plan, commit, want string }{
		{"the next attempt", `{"series": 1, "attempt": 2, "variants": ["dra", "baseline"]}`, "a", ""},
		{"the next series", `{"series": 2, "attempt": 1, "variants": ["dra", "baseline"]}`, "a", ""},
		{"the same attempt", `{"series": 1, "attempt": 1, "variants": ["baseline", "dra"]}`, "a", "both have series 1 attempt 1"},
		{"another commit", `{"series": 1, "attempt": 2, "variants": ["dra", "baseline"]}`, "b", "more than one commit"},
	} {
		first, second := t.TempDir(), t.TempDir()
		writeFile(t, filepath.Join(first, "plan.json"), `{"series": 1, "attempt": 1, "variants": ["dra", "baseline"]}`)
		writeFile(t, filepath.Join(second, "plan.json"), tc.plan)
		for dir, commit := range map[string]string{first: "a", second: tc.commit} {
			for _, arm := range []string{"dra", "baseline"} {
				writeFile(t, filepath.Join(dir, arm, "run.json"), fmt.Sprintf(`{"purpose": "formal", "commits": {"test": %q}, "verdict": {"value": "PASS"}}`, commit))
				writeFile(t, filepath.Join(dir, arm, "expansion.json"), `{"accepted": "2026-01-01T00:00:00Z"}`)
			}
		}
		got, err := ReadPairs([]string{first, second}, true)
		if tc.want == "" && (err != nil || got[0].Pairs != 2) || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: ReadPairs = %+v, %v, want the error %q", tc.name, got, err, tc.want)
		}
		if got, err := ReadPairs([]string{first, second}, false); err != nil || got[0].Pairs != 2 {
			t.Errorf("%s: ReadPairs of checks = %+v, %v, want two pairs", tc.name, got, err)
		}
	}
}

// An attempt of three arms makes a pair of each other arm with dra, whose
// first is the one of the two that ran first. A step that dra did not see
// is in no difference either.
func TestReadPairsOfThree(t *testing.T) {
	dir := t.TempDir()
	stamp := func(s float64) string { return at(s).Format(time.RFC3339Nano) }
	accepted := fmt.Sprintf(`{"accepted": %q`, stamp(1))
	for f, s := range map[string]string{
		"plan.json":                        `{"variants": ["kubevoip-widen", "kubevoip-replicas", "dra"]}`,
		"dra/expansion.json":               accepted + "}",
		"kubevoip-widen/expansion.json":    accepted + fmt.Sprintf(`, "ready": %q}`, stamp(3)),
		"kubevoip-replicas/expansion.json": accepted + "}",
	} {
		writeFile(t, filepath.Join(dir, f), s)
	}
	for _, arm := range []string{"dra", "kubevoip-widen", "kubevoip-replicas"} {
		writeFile(t, filepath.Join(dir, arm, "run.json"), `{"purpose": "check", "verdict": {"value": "PASS"}}`)
	}
	got, err := ReadPairs([]string{dir}, false)
	none := map[string]int{}
	want := []Pairs{
		{Arm: "kubevoip-replicas", Pairs: 1, First: map[string]int{"kubevoip-replicas": 1}, GaveUp: none, Failed: none},
		{Arm: "kubevoip-widen", Pairs: 1, First: map[string]int{"kubevoip-widen": 1}, GaveUp: none, Failed: none,
			Steps: []Step{{Name: "ready", Arm: spread([]float64{2000})}}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ReadPairs = %+v, %v, want %+v", got, err, want)
	}
}

// A stop of ua-a is taken off a gap, but not the media that the network
// lost meanwhile.
func TestReadPairsStops(t *testing.T) {
	for _, tc := range []struct {
		name             string
		stopFrom, stopTo int
		lostFrom, lostTo int
		gap              float64
	}{
		{"a stop of 200 ms", 100, 110, 0, 0, 20},
		{"100 ms lost", 0, 0, 100, 105, 120},
		{"280 ms lost, a stop for 200 ms of it", 102, 112, 100, 114, 280},
		{"320 ms lost of a stop of 2 s", 100, 200, 100, 116, 320},
		{"280 ms lost, 100 ms of it before the request", 0, 0, 45, 59, 180},
	} {
		dir, files := t.TempDir(), b02Run()
		if tc.stopTo > 0 {
			stopUA("call", tc.stopFrom, tc.stopTo)(files)
		}
		in := strings.SplitAfter(files["call/ua-b/out/rtp-in.tsv"], "\n")
		files["call/ua-b/out/rtp-in.tsv"] = strings.Join(slices.Delete(in, tc.lostFrom, tc.lostTo), "")
		files["run.json"] = `{"verdict": {"value": "PASS"}}`
		files["expansion.json"] = fmt.Sprintf(`{"accepted": %q}`, at(1).Format(time.RFC3339Nano))
		for f, s := range files {
			writeFile(t, filepath.Join(dir, f), s)
		}
		if r, err := readPairRun(dir, false); err != nil || r.steps["gapLessStops"] != tc.gap {
			t.Errorf("%s: steps = %v, %v, want gapLessStops %v", tc.name, r.steps, err, tc.gap)
		}
	}
}
