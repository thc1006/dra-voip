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

package main

import (
	"cmp"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestUsage(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		nil,
		{"-env=kind", "-evidence=" + dir},
		{"-env=kind", "D03"},
		{"-env=lab", "-evidence=" + dir, "D03"},
		{"-env=kind", "-evidence=" + dir, "D99"},
		{"-env=kind", "-evidence=" + dir, "-purpose=demo", "D03"},
		{"-env=kind", "-evidence=" + dir, "-purpose=formal", "D03", "prepare"},
		{"-env=kind", "-evidence=" + dir, "-purpose=formal", "D03"},
		{"-env=lab", "-evidence=" + dir, "T01"},
		{"-env=kind", "-evidence=" + dir, "T01"},
		{"-env=kind", "-evidence=" + dir, "M13"},
		{"audit-series", "M17", "1", "2"},
		{"audit-series", "NG04", "1", "2", "3"},
		{"audit-series", "B02", "1", "2", "3"},
		{"plan-pairs"},
		{"plan-pairs", "M17"},
		{"plan-pairs", "-seed=0", "B02"},
		{"plan-pairs", "-series=0", "B02"},
		{"audit-pairs"},
		{"audit-pairs", "B02"},
		{"audit-pairs", "M17", "1"},
		{"audit-series", "-attempt=1", "M17", "1", "2", "3"},
	} {
		if got := run(t.Context(), args, io.Discard, io.Discard); got != 2 {
			t.Errorf("run(%q) = %d, want 2", args, got)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("usage errors left %d entries in the evidence directory, want none", len(entries))
	}
}

// Each case has a judge, an executable driver and variants of their own.
func TestCases(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "..")
	for _, c := range cases {
		if g3.Judges[c.ID] == nil {
			t.Errorf("%s has no judge", c.ID)
		}
		drivers := []string{c.Driver, c.LabDriver}
		for _, v := range c.Variants {
			drivers = append(drivers, v.Driver)
		}
		for _, d := range drivers {
			if fi, err := os.Stat(filepath.Join(root, d)); d != "" && (err != nil || fi.Mode()&0o100 == 0 || !fi.Mode().IsRegular()) {
				t.Errorf("%s's driver %s is not an executable file: %v", c.ID, d, err)
			}
		}
		if c.Driver == "" && c.LabDriver == "" {
			t.Errorf("%s has no driver", c.ID)
		}
		// D12 judges the abort of its bound relay; D03 keeps relay-1 bound
		// and M17 relay-m17 Pending on purpose.
		if holds := c.ID == "D03" || c.ID == "M17"; c.HoldsRelay != holds {
			t.Errorf("%s holds a relay: %v, want %v", c.ID, c.HoldsRelay, holds)
		}
		forms := []g3.Case{c}
		if c.Lab != nil {
			forms = append(forms, c.OnLab())
		}
		for _, f := range forms {
			var names []string
			for _, v := range f.Variants {
				names = append(names, v.Name)
				for _, x := range v.Also {
					if g3.Judges[x] == nil {
						t.Errorf("%s %s is judged for %s too, which has no judge", c.ID, v.Name, x)
					}
				}
			}
			if len(names) == 0 || len(slices.Compact(slices.Sorted(slices.Values(names)))) != len(names) {
				t.Errorf("%s has variants %q, want at least one, none twice", c.ID, names)
			}
		}
	}
}

// G0's oracle judges the calls of the rows whose driver places them with
// g0run. Of gatefault-lab.sh's, only the variants that place none under
// netem name none.
func TestOracleCalls(t *testing.T) {
	var got, without []string
	for _, c := range cases {
		c = c.OnLab()
		for _, v := range c.Variants {
			if v.OracleCall == "" && cmp.Or(v.Driver, c.Driver) == "test/e2e/g2/gatefault-lab.sh" {
				without = append(without, c.ID+" "+v.Name)
			}
			if v.OracleCall == "x-1" || v.OracleCall == "call-a" {
				got = append(got, c.ID+" "+v.Name+" "+v.OracleCall)
			}
		}
	}
	want := []string{"M10 planned call-a", "M10 sigterm call-a", "M11 run x-1", "M16 run x-1", "M17 replaced x-1", "NG05 run x-1", "NG11 delete-delay x-1", "NG11 tombstone x-1"}
	if !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		t.Errorf("the oracle judges %q, want %q", got, want)
	}
	want = []string{"M17 before-child", "NG11 early"}
	if !slices.Equal(slices.Sorted(slices.Values(without)), want) {
		t.Errorf("gatefault-lab.sh's variants without an OracleCall are %q, want %q", without, want)
	}
}

// The rows of L5's cases are judged by L5's judges, and the cases whose
// text says "As" one of them by theirs, from its variants' runs.
func TestL5Judges(t *testing.T) {
	for id, judge := range map[string]func(string) ([]g1.Observation, error){"K05": g2.K05, "K06": g2.K06, "NG08": g2.NG08,
		"NG04": g2.NG04, "NG06": g2.NG06, "F06": g2.F06, "NG07": g2.NG07, "M18": g2.M18, "NG03": g2.NG03, "M03": g2.M03} {
		if reflect.ValueOf(g3.Judges[id]).Pointer() != reflect.ValueOf(judge).Pointer() {
			t.Errorf("g3.Judges[%q] is not g2.%s", id, id)
		}
	}
	// A case's lab form, if it has one, is keyed "lab CASE VARIANT".
	also := map[string][]string{}
	for _, c := range cases {
		forms := map[string]g3.Case{"": c}
		if c.Lab != nil {
			forms["lab "] = c.OnLab()
		}
		for env, f := range forms {
			for _, v := range f.Variants {
				if len(v.Also) > 0 {
					also[env+c.ID+" "+v.Name] = v.Also
				}
			}
		}
	}
	if want := map[string][]string{"M17 listen": {"NG04"}, "M17 bound": {"NG04"}, "K06 second-start": {"NG06"}, "M16 run": {"NG10"},
		"M10 sigterm": {"NG09"}, "M10 planned": {"NG09"}, "lab M17 listen": {"NG04"}, "lab M17 bound": {"NG04"},
		"M14 retransmit": {"NG12"}, "M14 cancel-in-offer": {"NG12"}, "M14 crossing-cancel-first": {"NG12"}, "M14 crossing-200-first": {"NG12"}}; !maps.EqualFunc(also, want, slices.Equal) {
		t.Errorf("variants judged for other cases too: %q, want %q", also, want)
	}
	// L5's drivers run on kind as on the lab.
	for _, id := range []string{"K05", "K06", "NG08", "M17", "F06", "NG07", "M18", "NG03", "M03"} {
		c := cases[slices.IndexFunc(cases, func(c g3.Case) bool { return c.ID == id })]
		if c.Driver == "" || c.Driver != c.LabDriver {
			t.Errorf("%s runs %q on kind and %q on the lab, want one driver", id, c.Driver, c.LabDriver)
		}
	}
}

func TestNewAttempt(t *testing.T) {
	c := g3.Case{ID: "X03", Variants: []g3.Variant{{Name: "sigterm"}, {Name: "sigkill"}}}
	a, err := newAttempt(c, nil, 2, 3, "formal", "lab")
	if err != nil || !slices.Equal(a.Variants, []string{"sigterm", "sigkill"}) || a.Role != "formal" || a.Series != 2 || a.Attempt != 3 {
		t.Errorf("newAttempt(formal) = %+v, %v, want both variants, role formal, series 2, attempt 3", a, err)
	}
	if a, err := newAttempt(c, []string{"sigkill"}, 1, 1, "check", "kind"); err != nil || !slices.Equal(a.Variants, []string{"sigkill"}) || a.Role != "" {
		t.Errorf("newAttempt(check sigkill) = %+v, %v, want sigkill alone, no role", a, err)
	}
	if _, err := newAttempt(c, []string{"sigkill"}, 1, 1, "formal", "lab"); err == nil {
		t.Error("newAttempt(formal sigkill) = nil error, want a formal attempt of one variant refused")
	}
	// Only the lab's attempts set a G3 case's verdict; kind runs checks.
	if _, err := newAttempt(c, nil, 1, 1, "formal", "kind"); err == nil {
		t.Error("newAttempt(formal on kind) = nil error, want it refused")
	}
}

func TestStatus(t *testing.T) {
	for _, tc := range []struct {
		verdict string
		err     error
		want    int
	}{{"PASS", nil, 0}, {"FAIL", nil, 1}, {"INVALID", nil, 1}, {"PASS", errors.New("x"), 1}} {
		if got := status(g1.Summary{Verdict: runjson.VerdictValue(tc.verdict)}, tc.err); got != tc.want {
			t.Errorf("status(%s, %v) = %d, want %d", tc.verdict, tc.err, got, tc.want)
		}
	}
}

// The exit status is 0 only if the case and those in Also are PASS.
// finish is told only of a failure of the case itself.
func TestRunAttempt(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "driver.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := g3.Case{ID: "T00", Driver: "driver.sh", Variants: []g3.Variant{{Name: "one", Also: []string{"T98", "T99"}}}}
	a, err := newAttempt(c, nil, 1, 2, "check", "lab")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, id := range []string{"T00", "T98", "T99"} {
			delete(g3.Judges, id)
		}
	})
	for i, tc := range []struct {
		results []runjson.JudgmentResult // of T00, T98 and T99
		end     error
		code    int
		want    []string // the verdicts printed, T00's last
	}{
		{[]runjson.JudgmentResult{"holds", "holds", "holds"}, nil, 0, []string{"T98 PASS", "T99 PASS", "T00 PASS"}},
		{[]runjson.JudgmentResult{"holds", "fail", "holds"}, nil, 1, []string{"T98 FAIL", "T99 PASS", "T00 PASS"}},
		{[]runjson.JudgmentResult{"holds", "holds", "void"}, nil, 1, []string{"T98 PASS", "T99 INVALID", "T00 PASS"}},
		{[]runjson.JudgmentResult{"fail", "holds", "holds"}, nil, 1, []string{"T98 PASS", "T99 PASS", "T00 FAIL"}},
		{[]runjson.JudgmentResult{"holds", "holds", "holds"}, errors.New("x"), 1, []string{"T98 PASS", "T99 PASS", "T00 PASS"}},
	} {
		for j, id := range []string{"T00", "T98", "T99"} {
			g3.Judges[id] = func(string) ([]g1.Observation, error) {
				return []g1.Observation{{Kind: "test", Result: tc.results[j]}}, nil
			}
		}
		var out strings.Builder
		var failed bool
		rn := &g3.Runner{Root: root, Head: "c0ffee", Look: recordLab}
		code := runAttempt(t.Context(), rn, c, a, 1, filepath.Join(root, strconv.Itoa(i)), &out, io.Discard, func(f bool) error {
			failed = f
			return tc.end
		})
		var got []string
		for _, m := range regexp.MustCompile(`(?m)^(T\d\d) series 1 attempt 2: ([A-Z]+) `).FindAllStringSubmatch(out.String(), -1) {
			got = append(got, m[1]+" "+m[2])
		}
		if code != tc.code || !slices.Equal(got, tc.want) || failed != (tc.results[0] != "holds") {
			t.Errorf("results %q, end %v: exit status %d, %q, failed %t; want %d, %q", tc.results, tc.end, code, out.String(), failed, tc.code, tc.want)
		}
	}
	// The summary of T98 that is there is not written over.
	labfake.WriteFiles(t, map[string]string{filepath.Join(root, "also", "T98", "series-1-attempt-2.json"): ""})
	var out strings.Builder
	code := runAttempt(t.Context(), &g3.Runner{Root: root, Head: "c0ffee", Look: recordLab}, c, a, 1, root, &out, io.Discard, func(bool) error { return nil })
	if code != 1 || !strings.HasPrefix(out.String(), "T99 series 1 attempt 2: PASS ") {
		t.Errorf("without a summary of T98: exit status %d, %q; want 1 and no line of T98", code, out.String())
	}
	// A refused attempt ran nothing.
	a.Variants = []string{"two"}
	out.Reset()
	code = runAttempt(t.Context(), &g3.Runner{Root: root}, c, a, 1, filepath.Join(root, "refused"), &out, io.Discard, func(failed bool) error {
		if failed {
			t.Error("finish was told that a refused attempt failed")
		}
		return nil
	})
	if code != 1 || !strings.HasPrefix(out.String(), "T00 series 0 attempt 0: ") {
		t.Errorf("a refused attempt: exit status %d, %q; want 1 and a line of T00", code, out.String())
	}
}

// D03's groups are those docs/cases/g3.md lists, and X03's driver gets
// the name of its variant.
func TestCasesAsDocumented(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "docs", "cases", "g3.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	doc = strings.Join(strings.Fields(doc[strings.Index(doc, "## D03"):strings.Index(doc, "## D08")]), " ")
	want := map[string]string{}
	for _, m := range regexp.MustCompile("- `([a-z]+)`: ([^.]+)\\.").FindAllStringSubmatch(doc, -1) {
		want[m[1]] = "D03_POINTS=" + strings.Join(strings.Fields(strings.NewReplacer("`", "", ",", "").Replace(m[2])), " ")
	}
	for _, c := range cases {
		for _, v := range c.Variants {
			switch c.ID {
			case "D03":
				if w := want[v.Name]; !slices.Equal(v.Env, []string{w}) {
					t.Errorf("D03 %s has %q, want %q", v.Name, v.Env, w)
				}
				delete(want, v.Name)
			case "M07", "X03":
				// M07's new-sigterm differs from sigterm in the call, as
				// do the others with a prefix.
				call, signal, ok := strings.Cut(v.Name, "-")
				w := []string{c.ID + "_VARIANT=" + v.Name}
				if ok {
					w = []string{c.ID + "_VARIANT=" + signal, "M07_CALL=" + call}
				}
				if !slices.Equal(v.Env, w) {
					t.Errorf("%s %s has %q, want %q", c.ID, v.Name, v.Env, w)
				}
				if c.ID == "M07" && !slices.Equal(v.Install, []string{"media-ports=256", "load-uas"}) {
					t.Errorf("M07 %s installs %q, and its driver has SIPp place calls", v.Name, v.Install)
				}
			}
		}
	}
	m07 := cases[slices.IndexFunc(cases, func(c g3.Case) bool { return c.ID == "M07" })]
	for _, name := range []string{"sigterm", "new-sigterm", "ringing-sigterm", "bye-sigterm", "ack-sigterm"} {
		for _, name := range []string{name, strings.Replace(name, "sigterm", "sigkill", 1)} {
			if !slices.ContainsFunc(m07.Variants, func(v g3.Variant) bool { return v.Name == name }) {
				t.Errorf("M07 has no variant %s", name)
			}
		}
	}
	if len(want) != 0 {
		t.Errorf("docs/cases/g3.md's D03 groups %q are not in the table", want)
	}
	// The lab runs the groups, then each point the section lists as run alone.
	_, alone, _ := strings.Cut(doc, "also run alone")
	alone, _, _ = strings.Cut(alone, ". ")
	var points []string
	for _, m := range regexp.MustCompile("`([a-z0-9-]+/[a-z0-9-]+)`").FindAllStringSubmatch(alone, -1) {
		points = append(points, "D03_POINTS="+m[1])
	}
	lab := cases[slices.IndexFunc(cases, func(c g3.Case) bool { return c.ID == "D03" })].OnLab()
	// Then come two that need another point first, or relays of protocol 2,
	// and the groups whose block has to end Quarantined.
	last := []g3.Variant{
		{Name: "reconcile-row5-files", Env: []string{"D03_POINTS=prepare/after-cas reconcile/row5-files"}},
		{Name: "confirm-before-write", Env: []string{"D03_POINTS=confirm/before-write"}, Install: []string{"g2"}},
		{Name: "create", Driver: "test/e2e/g3/d03keptlab.sh", Env: []string{"D03_GROUP=create"}},
		{Name: "corrupt", Driver: "test/e2e/g3/d03keptlab.sh", Env: []string{"D03_GROUP=corrupt"}},
		{Name: "journal", Driver: "test/e2e/g3/d03keptlab.sh", Env: []string{"D03_GROUP=journal"}, Install: []string{"g2", "relay-faults"}},
	}
	n := len(lab.Variants) - len(last)
	if !reflect.DeepEqual(lab.Variants[n:], last) || slices.ContainsFunc(last, func(v g3.Variant) bool { return !strings.Contains(doc, "`"+v.Name+"`") }) {
		t.Errorf("D03 on the lab ends with %v, want %v, each in docs/cases/g3.md", lab.Variants[n:], last)
	}
	var got []string
	for _, v := range lab.Variants[len(d03Groups):n] {
		got = append(got, v.Env...)
	}
	if !lab.HoldsRelay || !lab.Faults || !reflect.DeepEqual(lab.Variants[:len(d03Groups)], d03Groups) || len(points) == 0 || !slices.Equal(got, points) {
		t.Errorf("D03 on the lab holds a relay %v, runs the faults build %v and runs %q after the groups, want true, true and %q", lab.HoldsRelay, lab.Faults, got, points)
	}
}

// F02 and F03 run each variant that test/e2e/g3/f02.sh takes, F03 the
// two that delete relay-a's Pod or claim, through F02_VARIANT.
func TestF02Variants(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "test", "e2e", "g3", "f02.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^case \$variant in\n  (\S+)\)[^\n]*\n  ([^)]+)\)`).FindSubmatch(b)
	if m == nil {
		t.Fatal("f02.sh has no case of its variants")
	}
	want := map[string]string{string(m[1]): "F02"}
	for _, v := range strings.Split(string(m[2]), " | ") {
		want[v] = "F02"
	}
	want["pod"], want["claim"] = "F03", "F03"
	for _, c := range cases {
		if c.Driver != "test/e2e/g3/f02.sh" {
			continue
		}
		for _, v := range c.Variants {
			if want[v.Name] != c.ID || !slices.Equal(v.Env, []string{"F02_VARIANT=" + v.Name}) {
				t.Errorf("%s %s has %q, want it in %s with F02_VARIANT=%[2]s", c.ID, v.Name, v.Env, want[v.Name])
			}
			delete(want, v.Name)
		}
	}
	if len(want) != 0 {
		t.Errorf("f02.sh's variants %q are not in the table", want)
	}
}
