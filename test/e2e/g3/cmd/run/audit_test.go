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
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

// recordLab is a Look that records all a summary asks of a run on the lab.
func recordLab(_ context.Context, r *g1.VariantRun, _ string) error {
	r.Build.Images = []runjson.Image{{Name: "dra-voip-node", ID: "sha256:1"}, {Name: "voip-controller", ID: "sha256:2"}}
	r.DRAVoIP.WitnessSource = map[string][]string{"dra-voip-node": {"none"}, "voip-controller": {"none"}}
	r.Cluster = json.RawMessage(`{"nodeImage": {"notApplicable": "lab"}, "nodes": [{"name": "cp", "controlPlane": true}]}`)
	return nil
}

// formalM17 has the runner run attempts 1 to 3 of M17 at commits, with a
// driver that does nothing and judges that give M17 and NG04 the results
// m17 and ng04, one for each attempt. It returns their evidence directories.
func formalM17(t *testing.T, commits [3]string, m17, ng04 [3]runjson.JudgmentResult) []string {
	t.Helper()
	return labM17(t, 2, "formal", commits, m17, ng04)
}

// labM17 is formalM17 for the runs of a series with the purpose given.
func labM17(t *testing.T, series int, purpose runjson.Purpose, commits [3]string, m17, ng04 [3]runjson.JudgmentResult) []string {
	t.Helper()
	c := cases[slices.IndexFunc(cases, func(c g3.Case) bool { return c.ID == "M17" })].OnLab()
	root, n := t.TempDir(), 0
	if err := os.WriteFile(filepath.Join(root, "driver.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.Variants = slices.Clone(c.Variants)
	for i := range c.Variants {
		c.Variants[i].Driver, c.Variants[i].OracleCall = "driver.sh", ""
	}
	for id, results := range map[string][3]runjson.JudgmentResult{"M17": m17, "NG04": ng04} {
		judge := g3.Judges[id]
		t.Cleanup(func() { g3.Judges[id] = judge })
		g3.Judges[id] = func(string) ([]g1.Observation, error) {
			return []g1.Observation{{Kind: "test", Result: results[n]}}, nil
		}
	}
	labfake.WriteFiles(t, map[string]string{filepath.Join(root, "bin", "current", "labctl"): "#!/bin/sh\n[ \"$1\" = revert ] || printf 'ok a\\nok b\\n'\n"})
	rn := &g3.Runner{Root: root, Look: recordLab}
	var dirs []string
	for ; n < 3; n++ {
		a, err := newAttempt(c, nil, series, n+1, purpose, "lab")
		if err != nil {
			t.Fatal(err)
		}
		rn.Head = commits[n]
		dirs = append(dirs, filepath.Join(root, strconv.Itoa(n+1)))
		// Seeds 3 to 5 draw both orders of listen and bound.
		if _, err := rn.Run(t.Context(), c, a, uint64(n+3), filepath.Join(dirs[n], "M17")); err != nil {
			t.Fatal(err)
		}
		if err := (&labRun{state: root}).end(t.Context(), filepath.Join(dirs[n], "M17")); err != nil {
			t.Fatal(err)
		}
	}
	return dirs
}

var (
	hold    = [3]runjson.JudgmentResult{"holds", "holds", "holds"}
	oneHead = [3]string{"c0ffee", "c0ffee", "c0ffee"}
)

func TestAuditSeries(t *testing.T) {
	for _, tc := range []struct {
		name      string
		m17, ng04 [3]runjson.JudgmentResult
		code      int
		want      string
	}{
		{"all pass", hold, hold, 0, "M17 series 2: PASS [\"PASS\" \"PASS\" \"PASS\"]\nNG04 series 2: PASS [\"PASS\" \"PASS\" \"PASS\"]\n"},
		{"an Also case fails once", hold, [3]runjson.JudgmentResult{"holds", "fail", "holds"}, 1,
			"M17 series 2: PASS [\"PASS\" \"PASS\" \"PASS\"]\nNG04 series 2: FLAKY [\"PASS\" \"FAIL\" \"PASS\"]\n"},
		{"an Also case is void once", hold, [3]runjson.JudgmentResult{"fail", "fail", "void"}, 1,
			"M17 series 2: PASS [\"PASS\" \"PASS\" \"PASS\"]\nNG04 series 2: INVALID [\"FAIL\" \"FAIL\" \"INVALID\"]\n"},
		{"the case fails", [3]runjson.JudgmentResult{"fail", "fail", "fail"}, hold, 1,
			"M17 series 2: FAIL [\"FAIL\" \"FAIL\" \"FAIL\"]\nNG04 series 2: PASS [\"PASS\" \"PASS\" \"PASS\"]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			args := append([]string{"audit-series", "-series=2", "M17"}, formalM17(t, oneHead, tc.m17, tc.ng04)...)
			if code := run(t.Context(), args, &out, t.Output()); code != tc.code || out.String() != tc.want {
				t.Errorf("run(%q) = %d and prints %q, want %d and %q", args, code, out.String(), tc.code, tc.want)
			}
		})
	}
}

// wantRefused wants no verdict from args while file has from replaced by to,
// nor while it is gone, and then puts it back.
func wantRefused(t *testing.T, args []string, file, from, to string) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(b), from, to, 1)
	if changed == string(b) {
		t.Fatalf("%s has no %q to change", file, from)
	}
	for how, edit := range map[string]func() error{
		"changed": func() error { return os.WriteFile(file, []byte(changed), 0o644) },
		"gone":    func() error { return os.Remove(file) },
	} {
		if err := edit(); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		if code := run(t.Context(), args, &out, io.Discard); code != 1 || out.Len() > 0 {
			t.Errorf("with %s %s: exit status %d and %q, want 1 and nothing", file, how, code, out.String())
		}
		if err := os.WriteFile(file, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Evidence that is not whole has no verdict.
func TestAuditSeriesRefuses(t *testing.T) {
	dirs := formalM17(t, oneHead, hold, hold)
	args := []string{"audit-series", "-series=2", "M17"}
	if code := run(t.Context(), append(args, dirs[0], dirs[2], dirs[1]), io.Discard, io.Discard); code != 1 {
		t.Errorf("attempts 1, 3 and 2 in place of 1 to 3: exit status %d, want 1", code)
	}
	for _, name := range []string{"plan.json", "series-2-attempt-2.json", "listen/run.json", "listen/driver.log", "bound/driver.log",
		"also/NG04/series-2-attempt-2.json", "also/NG04/listen/run.json"} {
		wantRefused(t, append(args, dirs...), filepath.Join(dirs[1], "M17", name), "", " ")
	}
	sums, err := os.ReadFile(filepath.Join(dirs[1], "M17", "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	check := strings.SplitAfter(string(sums), "\n")[1]
	for _, tc := range []struct{ name, from, to string }{
		{"end-revert.txt", "", "labctl: x\n"},
		{"end-check.txt", "ok a", "FAIL a: x"},
		{"end-check.txt", "ok b", "FAIL b: x"},
		{"end-check.txt", "ok b\n", ""},
		{"SHA256SUMS", "end-check.txt", "end-revert.txt"},
		{"SHA256SUMS", check, ""},
		{"also/NG04/SHA256SUMS", "", check},
		{"SHA256SUMS", "attempt-2", "attempt-1"},
		{"SHA256SUMS", "", "x"},
		{"SHA256SUMS", "", string(sums)},
		{"SHA256SUMS", "", strings.Repeat("0", 64) + string(sums[64:])},
		{"listen/verdict.json", `"PASS"`, `"FAIL"`},
		{"listen/verdict.json", `"M17"`, `"M16"`},
		{"listen/verdict.json", `"holds"`, `"fail"`},
		{"also/NG04/SHA256SUMS", "attempt-2", "attempt-1"},
		{"also/NG04/listen/verdict.json", `"PASS"`, `"FAIL"`},
		{"also/NG04/listen/verdict.json", `"holds"`, `"fail"`},
	} {
		wantRefused(t, append(args, dirs...), filepath.Join(dirs[1], "M17", tc.name), tc.from, tc.to)
	}
	if code := run(t.Context(), append(args, dirs...), io.Discard, t.Output()); code != 0 {
		t.Errorf("with the files back: exit status %d, want 0", code)
	}
}

// Only a summary without a format may lack end-check.txt in SHA256SUMS.
func TestAuditSeriesFormat(t *testing.T) {
	const name, format = "series-2-attempt-1.json", "\"format\": 1,\n  "
	dirs := formalM17(t, oneHead, hold, hold)
	dir := filepath.Join(dirs[0], "M17")
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	check := strings.SplitAfter(string(sums), "\n")[1]
	args := append([]string{"audit-series", "-series=2", "M17"}, dirs...)
	wantPass := func(what string, notes int) {
		t.Helper()
		var diag strings.Builder
		if code := run(t.Context(), args, io.Discard, &diag); code != 0 || strings.Count(diag.String(), "no line of end-check.txt") != notes {
			t.Errorf("%s: exit status %d and %q, want 0 and %d notes", what, code, diag.String(), notes)
		}
	}
	wantPass("format 1", 0)
	wantRefused(t, args, filepath.Join(dir, "SHA256SUMS"), check, "")
	for _, f := range []string{"\"format\": 2,\n  ", "\"format\": 0,\n  "} {
		rewrite(t, dir, format, f, name, "SHA256SUMS")
		wantNone(t, dirs, "is not the summary of its runs")
		rewrite(t, dir, f, format, name, "SHA256SUMS")
	}

	rewrite(t, dir, format, "", name, "SHA256SUMS")
	rewrite(t, filepath.Join(dir, "also", "NG04"), format, "", name, "SHA256SUMS")
	wantPass("no format", 0)
	wantRefused(t, args, filepath.Join(dir, "SHA256SUMS"), check, strings.Repeat("0", 64)+check[64:])
	rewrite(t, dir, check, "", "SHA256SUMS")
	wantPass("no format and no end-check.txt in SHA256SUMS", 1)
	wantRefused(t, args, filepath.Join(dir, "end-check.txt"), "ok b", "FAIL b: x")
	wantRefused(t, args, filepath.Join(dir, "SHA256SUMS"), "", "x")
}

// wantNone wants no verdict from attempts 1 to 3 of M17 in dirs, and why
// on stderr.
func wantNone(t *testing.T, dirs []string, why string) {
	t.Helper()
	var out, diag strings.Builder
	code := run(t.Context(), append([]string{"audit-series", "-series=2", "M17"}, dirs...), &out, &diag)
	if code != 1 || out.Len() > 0 || !strings.Contains(diag.String(), why) {
		t.Errorf("exit status %d, %q and %q, want 1, nothing and %q", code, out.String(), diag.String(), why)
	}
}

// rewrite replaces from by to in the first of files in dir, and in each one
// after it the hashes of those before, so that all the hashes are right.
func rewrite(t *testing.T, dir, from, to string, files ...string) {
	t.Helper()
	pairs := []string{from, to}
	for i, file := range files {
		name := filepath.Join(dir, file)
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		changed := strings.NewReplacer(pairs...).Replace(string(b))
		if changed == string(b) {
			t.Fatalf("%s has none of %q to change", name, pairs)
		}
		if err := os.WriteFile(name, []byte(changed), 0o644); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			pairs = nil
		}
		pairs = append(pairs, fmt.Sprintf("%x", sha256.Sum256(b)), fmt.Sprintf("%x", sha256.Sum256([]byte(changed))))
	}
}

// A verdict has to be that of verdict.json and of the observations, also
// when all the hashes are right.
func TestAuditSeriesJudges(t *testing.T) {
	dirs := formalM17(t, oneHead, hold, hold)
	dir := filepath.Join(dirs[0], "M17")
	rewrite(t, dir, `"holds"`, `"fail"`, "listen/verdict.json")
	rewrite(t, dir, `"holds"`, `"fail"`, "listen/run.json", "series-2-attempt-1.json", "SHA256SUMS")
	wantNone(t, dirs, "does not follow")

	dirs = formalM17(t, oneHead, hold, hold)
	rewrite(t, filepath.Join(dirs[0], "M17"), `"value": "PASS"`, `"value": "PASS", "reasons": ["x"]`, "bound/run.json", "series-2-attempt-1.json", "SHA256SUMS")
	wantNone(t, dirs, "verdict than run.json")
}

// Attempt 2 of listen has another image or one without an ID, which only a run
// that is INVALID for M17 and NG04 may have.
func TestAuditSeriesImages(t *testing.T) {
	once := [3]runjson.JudgmentResult{"holds", "void", "holds"}
	for _, tc := range []struct {
		name      string
		m17, ng04 [3]runjson.JudgmentResult
		id        string
		out, err  string
	}{
		{"valid for both", hold, hold, "sha256:other", "", "has the images"},
		{"valid for NG04", once, hold, "sha256:other", "", "has the images"},
		{"valid for M17", hold, once, "sha256:other", "", "has the images"},
		{"valid for NG04, without an ID", once, hold, "", "", "without an ID"},
		{"valid for neither", once, once, "", "M17 series 2: INVALID [\"PASS\" \"INVALID\" \"PASS\"]\nNG04 series 2: INVALID [\"PASS\" \"INVALID\" \"PASS\"]\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dirs := formalM17(t, oneHead, tc.m17, tc.ng04)
			dir := filepath.Join(dirs[1], "M17")
			for _, d := range []string{dir, filepath.Join(dir, "also", "NG04")} {
				rewrite(t, d, `"id": "sha256:1"`, `"id": "`+tc.id+`"`, "listen/run.json", "series-2-attempt-2.json", "SHA256SUMS")
			}
			var out, diag strings.Builder
			code := run(t.Context(), append([]string{"audit-series", "-series=2", "M17"}, dirs...), &out, &diag)
			if code != 1 || out.String() != tc.out || !strings.Contains(diag.String(), tc.err) {
				t.Errorf("exit status %d, %q and %q, want 1, %q and %q", code, out.String(), diag.String(), tc.out, tc.err)
			}
		})
	}
}

// An image may have no ID only if the summary has no format.
func TestAuditSeriesImageIDs(t *testing.T) {
	var dirs []string
	edit := func(from, to string, files ...string) {
		for i, dir := range dirs {
			for _, d := range []string{"M17", "M17/also/NG04"} {
				rewrite(t, filepath.Join(dir, d), from, to, append(files, fmt.Sprintf("series-2-attempt-%d.json", i+1), "SHA256SUMS")...)
			}
		}
	}
	void := [3]runjson.JudgmentResult{"void", "void", "void"}
	// Only NG04 is valid in the first series, and only M17 in the second.
	for _, s := range [][2][3]runjson.JudgmentResult{{void, hold}, {hold, void}, {hold, hold}} {
		dirs = formalM17(t, oneHead, s[0], s[1])
		edit(`"id": "sha256:1"`, `"id": ""`, "listen/run.json")
		wantNone(t, dirs, "without an ID")
	}
	edit("\"format\": 1,\n  ", "")
	var diag strings.Builder
	code := run(t.Context(), append([]string{"audit-series", "-series=2", "M17"}, dirs...), io.Discard, &diag)
	if code != 0 || strings.Count(diag.String(), "without an ID") != 6 {
		t.Errorf("no format: exit status %d and %q, want 0 and a note for each of 6 summaries", code, diag.String())
	}
}

// Two attempts with the same seed have the same plan, but the runs in also
// have to be those of the attempt.
func TestAuditSeriesOtherAlso(t *testing.T) {
	dirs, others := formalM17(t, oneHead, hold, hold), formalM17(t, oneHead, hold, hold)
	also := filepath.Join(dirs[0], "M17", "also")
	if err := errors.Join(os.Rename(also, also+"-own"), os.Rename(filepath.Join(others[0], "M17", "also"), also)); err != nil {
		t.Fatal(err)
	}
	wantNone(t, dirs, "has another run than")
}

// What the runner observed is the same for each case.
func TestAuditSeriesRunnerObservations(t *testing.T) {
	for _, kind := range []string{"g3-driver", "g3-record"} {
		dirs := formalM17(t, oneHead, [3]runjson.JudgmentResult{"fail", "holds", "holds"}, hold)
		dir := filepath.Join(dirs[0], "M17")
		holds := fmt.Sprintf("%q,\n      \"result\": \"holds\"", kind)
		void := strings.Replace(holds, "holds", "void", 1)
		rewrite(t, dir, holds, void, "listen/verdict.json")
		rewrite(t, dir, holds, void, "listen/run.json", "series-2-attempt-1.json", "SHA256SUMS")
		wantNone(t, dirs, "has another run than")
	}
}

// A run of one attempt is not a run of another, also under its plan and when
// it is INVALID.
func TestAuditSeriesRunTwice(t *testing.T) {
	for _, m17 := range [][3]runjson.JudgmentResult{hold, {"holds", "void", "holds"}} {
		dirs := formalM17(t, oneHead, m17, hold)
		var ids [2]struct{ RunID string }
		for i := range ids {
			if err := g2.ReadJSON(filepath.Join(dirs[i], "M17", "replaced"), "run.json", &ids[i]); err != nil {
				t.Fatal(err)
			}
		}
		dir, sums := filepath.Join(dirs[1], "M17"), []string{"series-2-attempt-2.json", "SHA256SUMS"}
		rewrite(t, dir, ids[1].RunID, ids[0].RunID, append([]string{"replaced/run.json"}, sums...)...)
		rewrite(t, dir, ids[1].RunID, ids[0].RunID, sums...)
		wantNone(t, dirs, "both have the run ID")
	}
}

// A run without the driver's log is not whole.
func TestAuditSeriesDriverLog(t *testing.T) {
	dirs := formalM17(t, oneHead, hold, hold)
	rewrite(t, filepath.Join(dirs[0], "M17"), `"id": "driver-log"`, `"id": "driver"`, "replaced/run.json", "series-2-attempt-1.json", "SHA256SUMS")
	wantNone(t, dirs, "lists no driver.log")

	// The driver of formalM17 prints nothing.
	entry := func(path, text string) string {
		return fmt.Sprintf("\"path\": %q,\n      \"sha256\": \"%x\",\n      \"bytes\": %d", path, sha256.Sum256([]byte(text)), len(text))
	}
	dirs = formalM17(t, oneHead, hold, hold)
	dir := filepath.Join(dirs[0], "M17")
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, "replaced", "other.log"): "x\n"})
	rewrite(t, dir, entry("driver.log", ""), entry("other.log", "x\n"), "replaced/run.json", "series-2-attempt-1.json", "SHA256SUMS")
	wantNone(t, dirs, "lists no driver.log")
}

// A summary without a format may lack the missing list, but not have another
// one, and all else in it has to be right.
func TestAuditSeriesMissing(t *testing.T) {
	const name = "series-2-attempt-1.json"
	dirs := formalM17(t, oneHead, hold, hold)
	dir := filepath.Join(dirs[0], "M17")
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	whole := string(b)
	list := regexp.MustCompile(`(?s),\n  "missing": \[\n.*?\n  \]`).FindString(whole)
	lines := strings.SplitAfter(list, "\n")
	if len(lines) < 5 {
		t.Fatalf("%s has no missing list of two runs or more: %q", name, list)
	}
	old := strings.Replace(whole, "\"format\": 1,\n  ", "", 1)
	bare, last := strings.Replace(old, list, "", 1), whole
	for _, tc := range []struct {
		name, text string
		ok         bool
	}{
		{"format 1 and no list", strings.Replace(whole, list, "", 1), false},
		{"no list", bare, true},
		{"the list", old, true},
		{"one run less", strings.Replace(old, lines[2], "", 1), false},
		{"another text", strings.Replace(old, "CPU model", "kernel", 1), false},
		{"an empty list", strings.Replace(old, list, ",\n  \"missing\": []", 1), false},
		{"null", strings.Replace(old, list, ",\n  \"missing\": null", 1), false},
		{"no list and another environment", strings.Replace(bare, `"lab"`, `"kind"`, 1), false},
		{"no list and timings", strings.Replace(old, list, ",\n  \"timings\": []", 1), false},
	} {
		t.Log(tc.name)
		rewrite(t, dir, last, tc.text, name, "SHA256SUMS")
		last = tc.text
		if !tc.ok {
			wantNone(t, dirs, "is not the summary of its runs")
			continue
		}
		var out strings.Builder
		if code := run(t.Context(), append([]string{"audit-series", "-series=2", "M17"}, dirs...), &out, t.Output()); code != 0 {
			t.Errorf("%s: exit status %d and %q, want 0", tc.name, code, out.String())
		}
	}
}

// The plan has to be that of the attempt and its runs, also when all the
// hashes are right.
func TestAuditSeriesPlan(t *testing.T) {
	sums := []string{"series-2-attempt-1.json", "SHA256SUMS"}
	plan := append([]string{"plan.json", "listen/run.json", "bound/run.json", "replaced/run.json", "before-child/run.json",
		"also/NG04/listen/run.json", "also/NG04/bound/run.json", "also/NG04/series-2-attempt-1.json", "also/NG04/SHA256SUMS"}, sums...)
	for _, tc := range []struct {
		from, to, why string
		files         []string
	}{
		{`"caseID": "M17"`, `"caseID": "M16"`, "is not the plan", plan},
		{`"series": 2`, `"series": 3`, "is not the plan", plan},
		{`"attempt": 1`, `"attempt": 2`, "is not the plan", plan},
		{`"bound"`, `"unbound"`, "is not the plan", plan},
		{`"value": 3`, `"value": 4`, "has another seed", append([]string{"replaced/run.json"}, sums...)},
	} {
		dirs := formalM17(t, oneHead, hold, hold)
		rewrite(t, filepath.Join(dirs[0], "M17"), tc.from, tc.to, tc.files...)
		wantNone(t, dirs, tc.why)
	}
}

func TestAuditSeriesOneCommit(t *testing.T) {
	for _, commits := range [][3]string{{"c0ffee", "c0ffee", "decade"}, {"", "", ""}} {
		args := append([]string{"audit-series", "-series=2", "M17"}, formalM17(t, commits, hold, hold)...)
		var out, diag strings.Builder
		if code := run(t.Context(), args, &out, &diag); code != 1 || out.Len() > 0 || !strings.Contains(diag.String(), "is of commit") {
			t.Errorf("runs of commits %q: exit status %d, %q and %q, want 1, nothing and the commits", commits, code, out.String(), diag.String())
		}
	}
}

// Another commit in any one run is found, and a run ID that is there twice.
func TestCheckRuns(t *testing.T) {
	c := g3.Case{ID: "T00", Variants: []g3.Variant{{Name: "one"}, {Name: "two"}}}
	for other := range 12 { // run 7 to 11 has the ID of the one before, none differs at 6
		root := t.TempDir()
		var evidence []string
		files := map[string]string{}
		for i := range 6 {
			dir := filepath.Join(root, strconv.Itoa(i/2))
			commit := "c0ffee"
			if i == other {
				commit = "decade"
			}
			id := i
			if i == other-6 {
				id--
			}
			files[filepath.Join(dir, "T00", c.Variants[i%2].Name, "run.json")] = fmt.Sprintf(`{"runID": "run-%d", "commits": {"test": %q}, "build": {"images": [{"name": "a", "id": "sha256:1"}]}}`, id, commit)
			if i%2 == 0 {
				evidence = append(evidence, dir)
			}
		}
		labfake.WriteFiles(t, files)
		if err := checkRuns(c, "", evidence); (err == nil) != (other == 6) {
			t.Errorf("case %d: %v", other, err)
		}
	}
}

// Each variant has the same images in every attempt.
func TestSameImages(t *testing.T) {
	const (
		a    = `{"name": "a", "ref": "r1", "id": "sha256:1"}`
		a2   = `{"name": "a", "ref": "r1", "id": "sha256:2"}`
		ref2 = `{"name": "a", "ref": "r2", "id": "sha256:1"}`
		b    = `{"name": "b", "ref": "r3", "id": "sha256:3"}`
		noID = `{"name": "a", "ref": "r1"}`
	)
	c := g3.Case{ID: "T00", Variants: []g3.Variant{{Name: "one"}, {Name: "two"}}}
	for _, tc := range []struct {
		name string
		two  [3]string // the images of variant two in each attempt; one has a
		ok   bool
	}{
		{"the same", [3]string{a, a, a}, true},
		{"others than variant one", [3]string{a2, a2, a2}, true},
		{"in another order", [3]string{a + "," + b, b + "," + a, a + "," + b}, true},
		{"another ID in attempt 2", [3]string{a, a2, a}, false},
		{"another ID in attempt 1", [3]string{a2, a, a}, false},
		{"one more in attempt 3", [3]string{a, a, a + "," + b}, false},
		{"none in attempt 3", [3]string{a, a, ""}, false},
		{"another ref in attempt 2", [3]string{a, ref2, a}, false},
		{"none in any attempt", [3]string{}, false},
		{"without an ID in any attempt", [3]string{noID, noID, noID}, true},
		{"without an ID in attempt 2", [3]string{a, noID, a}, false},
	} {
		root := t.TempDir()
		var evidence []string
		files := map[string]string{}
		for i, two := range tc.two {
			dir := filepath.Join(root, strconv.Itoa(i))
			evidence = append(evidence, dir)
			for name, images := range map[string]string{"one": a, "two": two} {
				files[filepath.Join(dir, "T00", name, "run.json")] = fmt.Sprintf(`{"runID": "%s-%d", "commits": {"test": "c0ffee"}, "build": {"images": [%s]}, "verdict": {"value": "PASS"}}`, name, i, images)
			}
		}
		labfake.WriteFiles(t, files)
		if err := checkRuns(c, "", evidence); (err == nil) != tc.ok {
			t.Errorf("%s: checkRuns() = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

func TestAuditCheck(t *testing.T) {
	ng04 := [3]runjson.JudgmentResult{"fail", "holds", "holds"}
	checks := labM17(t, 1, "check", oneHead, hold, hold)
	pass, second, fail := checks[0], checks[1], labM17(t, 1, "check", oneHead, hold, ng04)[0]
	series2 := labM17(t, 2, "check", oneHead, hold, hold)[0]
	formal := labM17(t, 1, "formal", oneHead, hold, hold)[0]
	for _, tc := range []struct {
		name, commit, id, dir string
		code                  int
		out, diag             string
		flags                 []string
	}{
		{"pass", "c0ffee", "M17", pass, 0, "M17 series 1 attempt 1: PASS []\nNG04 series 1 attempt 1: PASS []\n", "", nil},
		{"attempt 2", "c0ffee", "M17", second, 0, "M17 series 1 attempt 2: PASS []\n", "", []string{"-attempt=2"}},
		{"series 2", "c0ffee", "M17", series2, 0, "M17 series 2 attempt 1: PASS []\n", "", []string{"-series=2"}},
		{"an Also case fails", "c0ffee", "M17", fail, 1, "M17 series 1 attempt 1: PASS []\nNG04 series 1 attempt 1: FAIL [", "", nil},
		{"another commit", "decade", "M17", pass, 1, "", `is of commit "c0ffee", not "decade"`, nil},
		{"a formal attempt", "c0ffee", "M17", formal, 1, "", "is not the summary of its runs", nil},
		{"only one core case", "c0ffee", "core", pass, 1, "M17 series 1 attempt 1: PASS []\n", "K05: ", nil},
		{"no commit", "", "M17", pass, 2, "", "usage: ", nil},
		{"a case of Also", "c0ffee", "NG04", pass, 2, "", "usage: ", nil},
	} {
		var out, diag strings.Builder
		code := run(t.Context(), append(append([]string{"audit-check", "-commit=" + tc.commit}, tc.flags...), tc.id, tc.dir), &out, &diag)
		if code != tc.code || !strings.HasPrefix(out.String(), tc.out) || tc.out == "" && out.Len() > 0 || !strings.Contains(diag.String(), tc.diag) {
			t.Errorf("%s: exit status %d, %q and %q, want %d, %q and %q", tc.name, code, out.String(), diag.String(), tc.code, tc.out, tc.diag)
		}
	}
}

// coreCases are those of docs/lab.md's table. With the cases judged from
// their runs and those that the guide runs in other ways, they are all core
// cases that docs/acceptance.md has on the lab.
func TestCoreCases(t *testing.T) {
	docs := filepath.Join("..", "..", "..", "..", "..", "docs")
	guide, err := os.ReadFile(filepath.Join(docs, "lab.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(guide), "| Cases to name | What they need besides the stage |\n|---|---|\n")
	table, _, _ = strings.Cut(table, "\n\n")
	var named []string
	for row := range strings.Lines(table) {
		named = append(named, strings.Split(strings.Split(row, "|")[1], ",")...)
	}
	for i := range named {
		named[i] = strings.TrimSpace(named[i])
	}
	if !slices.Equal(named, coreCases) {
		t.Errorf("docs/lab.md names %q, coreCases has %q", named, coreCases)
	}

	got := []string{"D11-G1", "D11", "M01", "M02", "M04", "M20", "M21", "NG01"}
	for _, c := range cases {
		if slices.Contains(coreCases, c.ID) {
			got = append(got, c.ID)
			for _, v := range c.OnLab().Variants {
				got = append(got, v.Also...)
			}
		}
	}
	acceptance, err := os.ReadFile(filepath.Join(docs, "acceptance.md"))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, m := range regexp.MustCompile(`(?m)^\| \[([^]]+)\]\([^)]+\) \| G\d \| Yes \| lab \|`).FindAllSubmatch(acceptance, -1) {
		want = append(want, string(m[1]))
	}
	slices.Sort(got)
	slices.Sort(want)
	if got = slices.Compact(got); !slices.Equal(got, want) {
		t.Errorf("the guide runs the core cases %q, docs/acceptance.md has %q on the lab", got, want)
	}
}
