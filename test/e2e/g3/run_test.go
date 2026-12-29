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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/proc/proctest"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// fakeCase is a case whose driver, run with status STATUS, writes the
// value of its variant's SEEN to seen, and whose judge holds when seen
// names the run's directory.
func fakeCase(t *testing.T, root string) Case {
	t.Helper()
	driver := "#!/bin/sh\nprintf %s \"$SEEN\" >\"$1/seen\"\npwd >\"$1/pwd\"\n[ -z \"$WRITE_RUN\" ] || echo x >\"$1/run.json\"\n" +
		"echo driven\nexit \"${STATUS:-0}\"\n"
	if err := os.WriteFile(filepath.Join(root, "driver.sh"), []byte(driver), 0o755); err != nil {
		t.Fatal(err)
	}
	Judges["T00"] = func(dir string) ([]g1.Observation, error) {
		b, err := os.ReadFile(filepath.Join(dir, "seen"))
		if err != nil {
			return nil, err
		}
		o := g1.Observation{Kind: "t00-seen", Result: "holds"}
		if string(b) != filepath.Base(dir) {
			o.Result, o.Reasons = "fail", []runjson.Reason{runjson.Reason("acceptance-limit/t00-seen: " + string(b))}
		}
		return []g1.Observation{o}, nil
	}
	t.Cleanup(func() { delete(Judges, "T00") })
	return Case{ID: "T00", Driver: "driver.sh", Variants: []Variant{{Name: "one", Env: []string{"SEEN=one"}}, {Name: "two", Env: []string{"SEEN=two"}}}}
}

func readRun(t *testing.T, file string) g1.VariantRun {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var r g1.VariantRun
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// recordAll is a Look that records all G1's summary asks of a run on a
// cluster of one worker, w.
func recordAll(_ context.Context, r *g1.VariantRun, _ string) error {
	r.Build.Images = []runjson.Image{{Name: "dra-voip-node"}, {Name: "voip-controller"}}
	r.DRAVoIP.WitnessSource = map[string][]string{"dra-voip-node": {"none"}, "voip-controller": {"none"}}
	r.Cluster = json.RawMessage(`{"nodeImage": {"imageID": "ab"}, "nodes": [{"name": "w"}]}`)
	r.CDI.Containerd = map[string]string{"w": "v1.1.0"}
	r.DRAVoIP.SelfChecks = []g1.SelfCheck{{Node: "w", Process: "P1"}}
	return nil
}

func TestRunnerRun(t *testing.T) {
	root, dir := t.TempDir(), filepath.Join(t.TempDir(), "T00")
	c := fakeCase(t, root)
	rn := &Runner{Root: root, Head: "c0ffee", Look: recordAll}
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 2, Variants: []string{"one", "two"}, Purpose: "check", Environment: "kind"}
	sum, err := rn.Run(t.Context(), c, a, 5, dir)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Verdict != "PASS" {
		t.Errorf("summary %s %q, want PASS", sum.Verdict, sum.Reasons)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "one", "pwd")); err != nil || strings.TrimSpace(string(b)) != root {
		t.Errorf("the driver ran in %q (%v), want the root %s", b, err, root)
	}
	if _, err := os.Stat(filepath.Join(dir, "plan.json")); err != nil {
		t.Error(err)
	}
	if len(sum.Variants) != 2 {
		t.Fatalf("summary has variants %+v, want one and two", sum.Variants)
	}
	for _, v := range []string{"one", "two"} {
		r := readRun(t, filepath.Join(dir, v, "run.json"))
		kinds := []string{}
		for _, o := range r.Observations {
			kinds = append(kinds, o.Kind)
		}
		if r.Verdict.Value != "PASS" || string(r.Variant) != v || r.Attempt != 2 || r.Commits.Test != "c0ffee" ||
			r.End.Before(r.Start) || !slices.Equal(kinds, []string{"g3-driver", "g3-record", "t00-seen"}) {
			t.Errorf("%s/run.json = %+v, want a PASS of variant %s, attempt 2, commit c0ffee, g3-driver, g3-record and t00-seen", v, r.Run, v)
		}
		if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == "driver-log" && f.Path == "driver.log" && f.Bytes == 7 }) {
			t.Errorf("%s/run.json lists files %+v, want driver.log", v, r.Files)
		}
		if _, err := os.Stat(filepath.Join(dir, v, "verdict.json")); err != nil {
			t.Error(err)
		}
	}
}

// run.json has the plan.json that the driver left, unless it is cut.
func TestRunnerDriverPlan(t *testing.T) {
	root, dir := t.TempDir(), filepath.Join(t.TempDir(), "T00")
	c := fakeCase(t, root)
	driver := "#!/bin/sh\necho \"$PLAN\" >\"$1/plan.json\"\n"
	if err := os.WriteFile(filepath.Join(root, "driver.sh"), []byte(driver), 0o755); err != nil {
		t.Fatal(err)
	}
	c.Variants = []Variant{{Name: "whole", Env: []string{`PLAN={"before": 30}`}}, {Name: "cut", Env: []string{`PLAN={"before":`}}}
	rn := &Runner{Root: root, Head: "c0ffee", Look: recordAll}
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"whole", "cut"}, Purpose: "check", Environment: "kind"}
	if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	var plan struct{ Before int }
	r := readRun(t, filepath.Join(dir, "whole", "run.json"))
	if err := json.Unmarshal(r.DriverPlan, &plan); err != nil || plan.Before != 30 {
		t.Errorf("whole/run.json has the driver's plan %q, %v, want before 30", r.DriverPlan, err)
	}
	if r := readRun(t, filepath.Join(dir, "cut", "run.json")); r.DriverPlan != nil {
		t.Errorf("cut/run.json has the driver's plan %q, want none", r.DriverPlan)
	}
}

// With StopFailed the variants after a failed one do not run, and a case
// that only those list in Also has a summary without runs.
func TestRunnerStopFailed(t *testing.T) {
	Judges["T98"] = func(string) ([]g1.Observation, error) { return []g1.Observation{{Kind: "t98", Result: "holds"}}, nil }
	t.Cleanup(func() { delete(Judges, "T98") })
	for _, stop := range []bool{false, true} {
		// The seed runs one of the two last.
		for also := range 2 {
			root, dir := t.TempDir(), filepath.Join(t.TempDir(), "T00")
			c := fakeCase(t, root)
			c.Variants[0].Env, c.Variants[1].Env = []string{"SEEN=x"}, []string{"SEEN=x"}
			c.Variants[also].Also = []string{"T98"}
			rn := &Runner{Root: root, Head: "c0ffee", Look: recordAll, StopFailed: stop}
			a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one", "two"}, Purpose: "check", Environment: "lab"}
			sum, err := rn.Run(t.Context(), c, a, 5, dir)
			if err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{false: 2, true: 1}[stop]; sum.Verdict != "FAIL" || len(sum.Variants) != want {
				t.Errorf("StopFailed %v: %s with variants %+v, want FAIL with %d", stop, sum.Verdict, sum.Variants, want)
			}
			var other g1.Summary
			b, err := os.ReadFile(filepath.Join(dir, "also", "T98", "series-1-attempt-1.json"))
			if err == nil {
				err = json.Unmarshal(b, &other)
			}
			want := runjson.VerdictValue("PASS")
			if _, err := os.Stat(filepath.Join(dir, c.Variants[also].Name)); err != nil {
				want = "INVALID"
			}
			if err != nil || other.CaseID != "T98" || other.Verdict != want {
				t.Errorf("StopFailed %v: T98's summary %+v (%v), want %s", stop, other, err, want)
			}
		}
	}
}

// With StopFailed no variant runs after one whose run cannot be written.
func TestRunnerStopFailedWrite(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	c := fakeCase(t, root)
	for i := range c.Variants {
		c.Variants[i].Env = append(c.Variants[i].Env, "WRITE_RUN=1")
	}
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one", "two"}, Purpose: "check", Environment: "lab"}
	_, err := (&Runner{Root: root, Head: "c0ffee", Look: recordAll, StopFailed: true}).Run(t.Context(), c, a, 5, dir)
	if err == nil {
		t.Error("Run() wrote a run.json over the driver's")
	}
	if ran, _ := filepath.Glob(filepath.Join(dir, "*", "seen")); len(ran) != 1 {
		t.Errorf("drivers ran in %q, want one", ran)
	}
}

// A variant with its own driver runs that one in place of the case's.
func TestRunnerVariantDriver(t *testing.T) {
	root, dir := t.TempDir(), filepath.Join(t.TempDir(), "T00")
	c := fakeCase(t, root)
	if err := os.WriteFile(filepath.Join(root, "other.sh"), []byte("#!/bin/sh\nprintf %s \"$SEEN\" >\"$1/seen\"\ntouch \"$1/other\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.Variants[1].Driver = "other.sh"
	rn := &Runner{Root: root, Head: "c0ffee", Look: recordAll}
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one", "two"}, Purpose: "check", Environment: "kind"}
	if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	for v, want := range map[string]bool{"one": false, "two": true} {
		if _, err := os.Stat(filepath.Join(dir, v, "other")); (err == nil) != want {
			t.Errorf("variant %s ran other.sh: %v, want %v", v, err == nil, want)
		}
	}
}

// A variant with Also is judged again, by each listed case's judge, into
// that case's own runs and summary.
func TestRunnerAlso(t *testing.T) {
	root, dir := t.TempDir(), filepath.Join(t.TempDir(), "T00")
	c := fakeCase(t, root)
	c.Variants[0].Also = []string{"T98"}
	Judges["T98"] = func(d string) ([]g1.Observation, error) {
		b, err := os.ReadFile(filepath.Join(d, "seen"))
		return []g1.Observation{{Kind: "t98-" + string(b), Result: "holds"}}, err
	}
	t.Cleanup(func() { delete(Judges, "T98") })
	rn := &Runner{Root: root, Head: "c0ffee", Look: recordAll}
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one", "two"}, Purpose: "check", Environment: "kind"}
	if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	r := readRun(t, filepath.Join(dir, "also", "T98", "one", "run.json"))
	var kinds []string
	for _, o := range r.Observations {
		kinds = append(kinds, o.Kind)
	}
	if r.CaseID != "T98" || r.Verdict.Value != "PASS" || !slices.Equal(kinds, []string{"g3-driver", "g3-record", "t98-one"}) {
		t.Errorf("also/T98/one/run.json: case %s, %s, observations %q; want T98 PASS with g3-driver, g3-record and t98-one", r.CaseID, r.Verdict.Value, kinds)
	}
	if own := readRun(t, filepath.Join(dir, "one", "run.json")); !r.End.Equal(own.End) || r.RunID != own.RunID {
		t.Errorf("also/T98/one/run.json: run %s ending %v, want the variant's, %s ending %v", r.RunID, r.End, own.RunID, own.End)
	}
	if _, err := os.Stat(filepath.Join(dir, "also", "T98", "one", "verdict.json")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "also", "T98", "two")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("variant two, which lists no case, was judged for T98: %v", err)
	}
	var sum g1.Summary
	b, err := os.ReadFile(filepath.Join(dir, "also", "T98", "series-1-attempt-1.json"))
	if err == nil {
		err = json.Unmarshal(b, &sum)
	}
	if err != nil || sum.CaseID != "T98" || sum.Verdict != "PASS" || len(sum.Variants) != 1 {
		t.Errorf("T98's summary: %+v (%v), want a PASS of T98 with variant one", sum, err)
	}
}

// The guard lines and 403 replies of a run with a G2 record are judged for
// its case and for each in Also. One above 0 fails the run also when the
// precondition does not hold, and without a count the run is void.
func TestRunnerGuards(t *testing.T) {
	counts := func(line string, n, replies int64) *runjson.G2 {
		g := &runjson.G2{GuardLines: map[string]int64{}, Replies403: &replies}
		for _, k := range runjson.G2Guards {
			g.GuardLines[k] = 0
		}
		if line != "" {
			g.GuardLines[line] = n
		}
		return g
	}
	noReplies := counts("", 0, 0)
	noReplies.Replies403 = nil
	for _, tc := range []struct {
		name         string
		g2           *runjson.G2
		precondition runjson.JudgmentResult
		want, reason string
	}{
		{"no G2 record", nil, "holds", "PASS", ""},
		{"none", counts("", 0, 0), "holds", "PASS", ""},
		{"a guard line", counts("G2-SHARED-ADDRESS", 2, 0), "holds", "FAIL", "the log has 2 G2-SHARED-ADDRESS lines"},
		{"a 403 reply", counts("", 0, 1), "holds", "FAIL", "the log has 1 G2-FORBIDDEN lines"},
		{"not counted", &runjson.G2{}, "holds", "INVALID", "were not counted"},
		{"403 replies not counted", noReplies, "holds", "INVALID", "were not counted"},
		{"a guard line, the precondition void", counts("G2-SHARED-ADDRESS", 1, 0), "void", "FAIL", "the log has 1 G2-SHARED-ADDRESS lines"},
		{"none, the precondition void", counts("", 0, 0), "void", "INVALID", "setup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, dir := t.TempDir(), filepath.Join(t.TempDir(), "T00")
			c := fakeCase(t, root)
			c.Variants[0].Also = []string{"T98"}
			judge := func(string) ([]g1.Observation, error) {
				if tc.precondition == "holds" {
					return []g1.Observation{{Kind: "t-precondition", Result: "holds"}}, nil
				}
				return []g1.Observation{{Kind: "t-precondition", Result: tc.precondition, Reasons: []runjson.Reason{"observation-requirement/t-precondition: setup"}},
					{Kind: "t-other", Result: "fail", Reasons: []runjson.Reason{"content/t-other: unlike the plan"}}}, nil
			}
			Judges["T00"], Judges["T98"] = judge, judge
			t.Cleanup(func() { delete(Judges, "T98") })
			rn := &Runner{Root: root, Head: "c0ffee", Look: func(ctx context.Context, r *g1.VariantRun, dir string) error {
				r.G2 = tc.g2
				return recordAll(ctx, r, dir)
			}}
			a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one"}, Purpose: "check", Environment: "kind"}
			if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{"one", filepath.Join("also", "T98", "one")} {
				r := readRun(t, filepath.Join(dir, d, "run.json"))
				if r.Verdict.Value != runjson.VerdictValue(tc.want) || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), tc.reason) {
					t.Errorf("%s: verdict %s %q, want %s with %q", d, r.Verdict.Value, r.Verdict.Reasons, tc.want, tc.reason)
				}
			}
			for _, id := range []string{"T00", "T98"} {
				r, err := Rejudge(id, filepath.Join(dir, "one"))
				if err != nil || r.Verdict.Value != runjson.VerdictValue(tc.want) || !strings.Contains(fmt.Sprint(r.Verdict.Reasons), tc.reason) {
					t.Errorf("%s judged again: verdict %+v, %v; want %s with %q", id, r.Verdict, err, tc.want, tc.reason)
				}
			}
		})
	}
}

// A driver knows which run it makes.
func TestRunnerDriverEnv(t *testing.T) {
	root, dir := t.TempDir(), filepath.Join(t.TempDir(), "T00")
	c := fakeCase(t, root)
	driver := "#!/bin/sh\nprintf one >\"$1/seen\"\necho \"$G3_PURPOSE $G3_SERIES $G3_ATTEMPT $G3_SEED\" >\"$1/args\"\n"
	if err := os.WriteFile(filepath.Join(root, "driver.sh"), []byte(driver), 0o755); err != nil {
		t.Fatal(err)
	}
	rn := &Runner{Root: root, Head: "c0ffee", Look: recordAll}
	a := g1.Attempt{CaseID: "T00", Series: 2, Attempt: 3, Variants: []string{"one"}, Purpose: "formal", Role: "formal", Environment: "lab"}
	if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "one", "args")); err != nil || string(b) != "formal 2 3 5\n" {
		t.Errorf("the driver got %q, %v; want formal, series 2, attempt 3 and seed 5", b, err)
	}
}

// G0's oracle judges the call that a variant names: in a formal run always,
// in a check when its driver placed it with g0run. Its verdict counts for
// the cases in Also too, and when the run is judged again.
func TestRunnerOracleCall(t *testing.T) {
	for _, tc := range []struct {
		name    string
		purpose runjson.Purpose
		placed  bool
		result  runjson.JudgmentResult
		want    string
	}{
		{"formal", "formal", true, "holds", "PASS"},
		{"formal, the call failed", "formal", true, "fail", "FAIL"},
		{"formal, no call", "formal", false, "void", "INVALID"},
		{"check with the call", "check", true, "fail", "FAIL"},
		{"check without it", "check", false, "fail", "PASS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, dir := t.TempDir(), filepath.Join(t.TempDir(), "T00")
			c := fakeCase(t, root)
			driver := "#!/bin/sh\nprintf %s \"$SEEN\" >\"$1/seen\"\n" +
				"[ -z \"$PLACE\" ] || { mkdir \"$1/x-1\" && echo '{}' >\"$1/x-1/run.json\"; }\n"
			if err := os.WriteFile(filepath.Join(root, "driver.sh"), []byte(driver), 0o755); err != nil {
				t.Fatal(err)
			}
			c.Variants = []Variant{{Name: "one", Env: []string{"SEEN=one"}, Also: []string{"T98"}, OracleCall: "x-1"}}
			if tc.placed {
				c.Variants[0].Env = append(c.Variants[0].Env, "PLACE=1")
			}
			Judges["T98"] = Judges["T00"]
			g2 := &runjson.G2{GuardLines: map[string]int64{}, Replies403: new(int64)}
			for _, k := range runjson.G2Guards {
				g2.GuardLines[k] = 0
			}
			old := placedCall
			t.Cleanup(func() { placedCall = old; delete(Judges, "T98") })
			placedCall = func(kind, raw, name string, rec *runjson.G2, _ error) g1.Observation {
				if raw != filepath.Join(dir, "one") || name != "x-1" || rec != g2 {
					t.Errorf("judged %s in %s with %+v, want x-1 of the run with its G2 record", name, raw, rec)
				}
				o := g1.Observation{Kind: kind, Result: tc.result}
				if tc.result != "holds" {
					o.Reasons = []runjson.Reason{"observation-requirement/g3-oracle: x-1"}
				}
				return o
			}
			rn := &Runner{Root: root, Head: "c0ffee", Look: func(ctx context.Context, r *g1.VariantRun, dir string) error {
				r.G2 = g2
				return recordAll(ctx, r, dir)
			}}
			a := g1.Attempt{CaseID: "T00", Series: 2, Attempt: 3, Variants: []string{"one"}, Purpose: tc.purpose, Environment: "lab"}
			if tc.purpose == "formal" {
				a.Role = "formal"
			}
			if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{"one", filepath.Join("also", "T98", "one")} {
				if r := readRun(t, filepath.Join(dir, d, "run.json")); string(r.Verdict.Value) != tc.want {
					t.Errorf("%s: verdict %s %q, want %s", d, r.Verdict.Value, r.Verdict.Reasons, tc.want)
				}
			}
			if r, err := Rejudge("T00", filepath.Join(dir, "one")); err != nil || string(r.Verdict.Value) != tc.want {
				t.Errorf("judged again: %+v, %v; want %s", r.Verdict, err, tc.want)
			}
		})
	}
}

// A run that cannot be written for a case in Also is an error, and the
// variant's own run still counts in its case's summary.
func TestRunnerAlsoFails(t *testing.T) {
	root, dir := t.TempDir(), filepath.Join(t.TempDir(), "T00")
	c := fakeCase(t, root)
	c.Variants[0].Also = []string{"T98"}
	Judges["T98"] = func(string) ([]g1.Observation, error) { return nil, nil }
	t.Cleanup(func() { delete(Judges, "T98") })
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A file where also/ would go.
	if err := os.WriteFile(filepath.Join(dir, "also"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	rn := &Runner{Root: root, Head: "c0ffee", Look: recordAll}
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one", "two"}, Purpose: "check", Environment: "kind"}
	sum, err := rn.Run(t.Context(), c, a, 5, dir)
	if err == nil || !strings.Contains(err.Error(), `variant "one" for T98`) {
		t.Errorf("Run() = %v, want the error of variant one for T98", err)
	}
	if sum.Verdict != "PASS" || len(sum.Variants) != 2 {
		t.Errorf("T00's summary %s with variants %+v, want PASS with one and two", sum.Verdict, sum.Variants)
	}
}

// A driver that fails voids its run, though the judge found its files.
func TestRunnerDriverFails(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	c := fakeCase(t, root)
	rn := &Runner{Root: root, Head: "c0ffee", Env: []string{"STATUS=3"}}
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one"}, Purpose: "check", Environment: "kind"}
	if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	r := readRun(t, filepath.Join(dir, "one", "run.json"))
	if r.Verdict.Value != "INVALID" || len(r.Verdict.Reasons) != 1 || !strings.Contains(string(r.Verdict.Reasons[0]), "g3-driver: the driver ended: exit status 3") {
		t.Errorf("verdict = %s %q, want INVALID for the driver's exit status 3", r.Verdict.Value, r.Verdict.Reasons)
	}
}

func TestRunnerUnknownVariant(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	c := fakeCase(t, root)
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"three"}, Purpose: "check", Environment: "kind"}
	_, err := (&Runner{Root: root}).Run(t.Context(), c, a, 5, dir)
	if err == nil || !strings.Contains(err.Error(), `T00 has no variant "three"`) {
		t.Errorf("Run() = %v, want T00 has no variant \"three\"", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "plan.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("plan.json of a refused attempt: %v, want none", err)
	}
}

// Look runs after the driver, records into the run.json, and voids the
// run when it fails.
func TestRunnerLook(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	c := fakeCase(t, root)
	rn := &Runner{Root: root, Head: "c0ffee", Look: func(_ context.Context, r *g1.VariantRun, dir string) error {
		if _, err := os.Stat(filepath.Join(dir, "seen")); err != nil {
			return err
		}
		r.DRAVoIP.TestBuilds = []string{"looked"}
		if r.Variant == "two" {
			return errors.New("no cluster")
		}
		return nil
	}}
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one", "two"}, Purpose: "check", Environment: "kind"}
	if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	for v, want := range map[string]string{"one": "PASS", "two": "INVALID"} {
		r := readRun(t, filepath.Join(dir, v, "run.json"))
		if r.Verdict.Value != runjson.VerdictValue(want) || !slices.Equal(r.DRAVoIP.TestBuilds, []string{"looked"}) {
			t.Errorf("%s: verdict %s %q, test builds %q; want %s, looked", v, r.Verdict.Value, r.Verdict.Reasons, r.DRAVoIP.TestBuilds, want)
		}
	}
	r := readRun(t, filepath.Join(dir, "two", "run.json"))
	if want := runjson.Reason("execution/g3-record: no cluster"); !slices.Equal(r.Verdict.Reasons, []runjson.Reason{want}) {
		t.Errorf("two: reasons %q, want %q", r.Verdict.Reasons, want)
	}
}

// A canceled run stops its driver's process group with TERM, so that the
// driver's own cleanup runs and the step it runs stops too.
func TestRunnerStopsDriver(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	c := fakeCase(t, root)
	driver := "#!/bin/bash\ntrap 'touch \"$1/stopped\"; exit 1' TERM\nsleep 60 &\necho $! >\"$1/step\"\ntouch \"$1/started\"\nwait\n"
	if err := os.WriteFile(filepath.Join(root, "driver.sh"), []byte(driver), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		defer cancel()
		// The trap is set before the driver says it started.
		kind.WaitFor(30*time.Second, func() bool {
			_, err := os.Stat(filepath.Join(dir, "one", "started"))
			return err == nil
		})
	}()
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one"}, Purpose: "check", Environment: "kind"}
	if _, err := (&Runner{Root: root, Head: "c0ffee"}).Run(ctx, c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "one", "stopped")); err != nil {
		t.Errorf("the driver's TERM trap did not run: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "one", "step"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if _, gone := kind.WaitFor(10*time.Second, func() bool { return syscall.Kill(pid, 0) != nil }); !gone {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("the driver's step, pid %d, outlived the canceled run", pid)
	}
}

// A canceled run ends after the step of a driver that TERM ended first,
// and kills a step that ignores TERM.
func TestRunnerWaitsForStep(t *testing.T) {
	for _, tc := range []struct {
		name, trap string
		wait       time.Duration
		ended      bool
		says       string
	}{
		{"ends late", `sleep 1; touch "$0/ended"; exit`, time.Minute, true, "signal: terminated"},
		{"ignores TERM", "", time.Second, false, "killed after the canceled driver"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, dir := t.TempDir(), t.TempDir()
			c := fakeCase(t, root)
			step := "trap '" + tc.trap + "' TERM\necho $PPID >\"$0/driver\"\ntouch \"$0/started\"\nfor i in {1..600}; do sleep 0.1; done\n"
			for name, b := range map[string]string{"step.sh": step, "driver.sh": "#!/bin/bash\nbash -c \"$(<step.sh)\" \"$1\"\nexit 0\n"} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(b), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go func() {
				defer cancel()
				kind.WaitFor(30*time.Second, func() bool {
					_, err := os.Stat(filepath.Join(dir, "one", "started"))
					return err == nil
				})
			}()
			a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one"}, Purpose: "check", Environment: "kind"}
			if _, err := (&Runner{Root: root, Head: "c0ffee", StopWait: tc.wait}).Run(ctx, c, a, 5, dir); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, "one", "ended")); (err == nil) != tc.ended {
				t.Errorf("the step's own end when Run() returned: %v, want it %t", err, tc.ended)
			}
			b, err := os.ReadFile(filepath.Join(dir, "one", "driver"))
			if err != nil {
				t.Fatal(err)
			}
			pgid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatal(err)
			}
			if left, err := proctest.Running(pgid); err != nil || len(left) > 0 {
				t.Errorf("left when Run() returned: %q, %v", left, err)
			}
			if r := readRun(t, filepath.Join(dir, "one", "run.json")); r.Verdict.Value != "INVALID" || !strings.Contains(fmt.Sprint(r.Observations[0].Reasons), tc.says) {
				t.Errorf("verdict %s, %+v, want INVALID for %q", r.Verdict.Value, r.Observations, tc.says)
			}
		})
	}
}

// Signal 0 only asks, should the guard be gone.
func TestSignalGroupRefuses(t *testing.T) {
	for _, pgid := range []int{1, 0, -1} {
		if err := signalGroup(pgid, 0); err == nil || !strings.Contains(err.Error(), "not a driver's process group") {
			t.Errorf("signalGroup(%d) = %v, want it refused", pgid, err)
		}
	}
}

// A driver that ignores TERM is killed StopWait after it.
func TestRunnerStopWait(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	c := fakeCase(t, root)
	driver := "#!/bin/bash\ntrap '' TERM\ntouch \"$1/started\"\nwhile :; do sleep 0.1; done\n"
	if err := os.WriteFile(filepath.Join(root, "driver.sh"), []byte(driver), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		defer cancel()
		kind.WaitFor(30*time.Second, func() bool {
			_, err := os.Stat(filepath.Join(dir, "one", "started"))
			return err == nil
		})
	}()
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one"}, Purpose: "check", Environment: "kind"}
	start := time.Now()
	if _, err := (&Runner{Root: root, Head: "c0ffee", StopWait: time.Second}).Run(ctx, c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("Run() took %v with a driver that ignores TERM, want about its StopWait of 1 s", took)
	}
	r := readRun(t, filepath.Join(dir, "one", "run.json"))
	if r.Verdict.Value != "INVALID" {
		t.Errorf("verdict %s %q, want INVALID for the killed driver", r.Verdict.Value, r.Verdict.Reasons)
	}
}

// An attempt that a summary would refuse runs no driver and writes no plan.
func TestRunnerRefusesAttempt(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    g1.Attempt
	}{
		{"twice", g1.Attempt{Attempt: 1, Variants: []string{"one", "one"}, Purpose: "check"}},
		{"attempt 4", g1.Attempt{Attempt: 4, Variants: []string{"one"}, Purpose: "check"}},
		{"formal without role", g1.Attempt{Attempt: 1, Variants: []string{"one"}, Purpose: "formal"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, dir := t.TempDir(), t.TempDir()
			c := fakeCase(t, root)
			tc.a.CaseID, tc.a.Series, tc.a.Environment = "T00", 1, "kind"
			if _, err := (&Runner{Root: root}).Run(t.Context(), c, tc.a, 5, dir); err == nil {
				t.Error("Run() = nil error, want the attempt refused")
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("a refused attempt left %d entries, want none", len(entries))
			}
		})
	}
}

// A run that cannot be written is named in the error and missing from the
// summary.
func TestRunnerWriteFails(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	c := fakeCase(t, root)
	c.Variants[1].Env = append(c.Variants[1].Env, "WRITE_RUN=1")
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one", "two"}, Purpose: "check", Environment: "kind"}
	sum, err := (&Runner{Root: root, Head: "c0ffee", Look: recordAll}).Run(t.Context(), c, a, 5, dir)
	if err == nil || !strings.Contains(err.Error(), `T00 variant "two"`) {
		t.Errorf("Run() = %v, want an error naming variant two", err)
	}
	if want := runjson.Reason(`execution/missing-variant: "two" has no run`); sum.Verdict != "INVALID" || !slices.Equal(sum.Reasons, []runjson.Reason{want}) {
		t.Errorf("summary %s %q, want INVALID for %q only", sum.Verdict, sum.Reasons, want)
	}
}

// Setup runs before the driver with its run, under the plan's seed; when
// it fails, the driver does not run, Look still does, and the run is void.
func TestRunnerSetup(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	c := fakeCase(t, root)
	var looked []string
	var seeds []uint64
	rn := &Runner{Root: root, Head: "c0ffee",
		Setup: func(_ context.Context, r *g1.VariantRun, dir string) error {
			seeds = append(seeds, r.Seed.Value)
			r.Seed.Controls = append(r.Seed.Controls, "inventory")
			if filepath.Base(dir) == "two" {
				return errors.New("no lab")
			}
			return nil
		},
		Look: func(_ context.Context, r *g1.VariantRun, _ string) error {
			looked = append(looked, string(r.Variant))
			return nil
		}}
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one", "two"}, Purpose: "check", Environment: "lab"}
	if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	if slices.Sort(looked); !slices.Equal(looked, []string{"one", "two"}) {
		t.Errorf("Look ran for %q, want one and two", looked)
	}
	if !slices.Equal(seeds, []uint64{5, 5}) {
		t.Errorf("Setup got seeds %v, want the plan's 5 for each variant", seeds)
	}
	one := readRun(t, filepath.Join(dir, "one", "run.json"))
	if one.Verdict.Value != "PASS" || one.Observations[0].Kind != "g3-setup" {
		t.Errorf("one: %s %q with %+v, want PASS after g3-setup", one.Verdict.Value, one.Verdict.Reasons, one.Observations)
	}
	if want := []runjson.SeedControl{"test-order", "inventory"}; !slices.Equal(one.Seed.Controls, want) {
		t.Errorf("one's seed controls %q, want Setup's %q", one.Seed.Controls, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "two", "seen")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("two's driver ran after Setup failed: %v", err)
	}
	two := readRun(t, filepath.Join(dir, "two", "run.json"))
	if want := runjson.Reason("execution/g3-setup: no lab"); two.Verdict.Value != "INVALID" || !slices.Contains(two.Verdict.Reasons, want) {
		t.Errorf("two: %s %q, want INVALID with %q", two.Verdict.Value, two.Verdict.Reasons, want)
	}
}

// A driver gets Files from fd 3 on.
func TestRunnerFiles(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	c := fakeCase(t, root)
	if err := os.WriteFile(filepath.Join(root, "driver.sh"), []byte("#!/bin/sh\necho held >&3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	rn := &Runner{Root: root, Head: "c0ffee", Files: func() []*os.File { return []*os.File{f} }}
	a := g1.Attempt{CaseID: "T00", Series: 1, Attempt: 1, Variants: []string{"one"}, Purpose: "check", Environment: "lab"}
	if _, err := rn.Run(t.Context(), c, a, 5, dir); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(f.Name()); err != nil || string(b) != "held\n" {
		t.Errorf("fd 3 got %q (%v), want held", b, err)
	}
}

// On the lab a case runs its lab driver, and with Lab set, Lab's variants
// and install.
func TestCaseOnLab(t *testing.T) {
	kindVariants, labVariants := []Variant{{Name: "before-grant"}}, []Variant{{Name: "disk"}, {Name: "memory-after-cas"}}
	same := Case{ID: "D12", Driver: "d12.sh", LabDriver: "d12lab.sh", Variants: kindVariants, HoldsRelay: true}
	differs := Case{ID: "D14", Driver: "d14.sh", LabDriver: "d14lab.sh", Variants: kindVariants,
		Lab: &Case{Variants: labVariants, HoldsRelay: true, Faults: true, RelayFaults: true, Blocks: 2, G2: true, Relays: true,
			BlocksOn: "worker-a", MediaPorts: 4}}
	for _, tc := range []struct {
		c                Case
		want             []Variant
		hold, faults, g2 bool
		blocks           int
	}{{same, kindVariants, true, false, false, 0}, {differs, labVariants, true, true, true, 2}} {
		got := tc.c.OnLab()
		on, ports := "", 0
		if tc.g2 {
			on, ports = "worker-a", 4
		}
		if got.Driver != tc.c.LabDriver || !slices.EqualFunc(got.Variants, tc.want, func(a, b Variant) bool { return a.Name == b.Name }) ||
			got.HoldsRelay != tc.hold || got.Faults != tc.faults || got.RelayFaults != tc.faults || got.Blocks != tc.blocks || got.G2 != tc.g2 ||
			got.Relays != tc.g2 || got.BlocksOn != on || got.MediaPorts != ports || got.Lab != nil {
			t.Errorf("%s on the lab: %+v, want driver %s, variants %+v, HoldsRelay %v, Faults and RelayFaults %v, Blocks %d, G2 and Relays %v, BlocksOn %q, MediaPorts %d",
				tc.c.ID, got, tc.c.LabDriver, tc.want, tc.hold, tc.faults, tc.blocks, tc.g2, on, ports)
		}
	}
}
