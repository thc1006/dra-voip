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

package g1

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// writeRun writes r the way encoding/json does, with every field of
// run.json, and returns the bytes.
func writeRun(t *testing.T, root, rel string, r runjson.Run) []byte {
	t.Helper()
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return b
}

func hexSum(b []byte) runjson.SHA256 { return runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(b))) }

// writeAttempt writes testAttempt's runs: main voided once, then passed.
func writeAttempt(t *testing.T, root string) [][]byte {
	void := []runjson.Reason{"precondition/k04-setup: void"}
	base := runjson.Run{CaseID: "K04", Attempt: 2, Series: 1, PlanSHA256: testPlan, Role: "formal", Purpose: "formal", Environment: "kind"}
	first, second, third := base, base, base
	first.Variant, first.RunID = "main", "20261208T100000Z-0a1b"
	first.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: void}
	second.Variant, second.RunID = "two-containers", "20261208T100100Z-0a1b"
	second.Verdict = &runjson.Verdict{Value: "PASS"}
	third.Variant, third.RunID = "main", "20261208T100200Z-0a1b"
	third.Verdict = &runjson.Verdict{Value: "PASS"}
	third.Reruns = []runjson.Rerun{{RunID: first.RunID, Category: "void-or-invalid", Reasons: void}}
	return [][]byte{
		writeRun(t, root, "main-1/run.json", first),
		writeRun(t, root, "two-containers/run.json", second),
		writeRun(t, root, "main-2/run.json", third),
	}
}

var testFiles = []string{"main-1/run.json", "two-containers/run.json", "main-2/run.json"}

func TestWriteSummary(t *testing.T) {
	root := t.TempDir()
	runs := writeAttempt(t, root)
	old := "0000000000000000000000000000000000000000000000000000000000000000  main-1/run.json\n"
	if err := os.WriteFile(filepath.Join(root, "SHA256SUMS"), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := WriteSummary(root, testAttempt, testFiles)
	if err != nil {
		t.Fatal(err)
	}
	if s.Verdict != "PASS" || s.Format != 1 {
		t.Errorf("format %d and verdict %s %q, want 1 and PASS", s.Format, s.Verdict, s.Reasons)
	}
	b, err := os.ReadFile(filepath.Join(root, "series-1-attempt-2.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got Summary
	if err := json.Unmarshal(b, &got); err != nil || !reflect.DeepEqual(got, s) {
		t.Errorf("file holds %+v (%v), want %+v", got, err, s)
	}
	if !strings.HasSuffix(string(b), "}\n") {
		t.Errorf("file does not end in a newline")
	}
	for _, c := range []struct {
		v, r int
		run  []byte
	}{{0, 0, runs[0]}, {0, 1, runs[2]}, {1, 0, runs[1]}} {
		if e := s.Variants[c.v].Runs[c.r]; e.SHA256 != hexSum(c.run) {
			t.Errorf("%s has sha256 %s, want %s", e.File, e.SHA256, hexSum(c.run))
		}
	}
	sums, err := os.ReadFile(filepath.Join(root, "SHA256SUMS"))
	if want := old + string(hexSum(b)) + "  series-1-attempt-2.json\n"; err != nil || string(sums) != want {
		t.Errorf("SHA256SUMS = %q (%v), want %q", sums, err, want)
	}
}

// The summary reads the CPU model and the boot IDs from the keys that
// VariantRun writes them to.
func TestWriteSummaryReadsVariantRun(t *testing.T) {
	root := t.TempDir()
	run := func(variant runjson.Variant, id runjson.RunID) VariantRun {
		return VariantRun{Run: runjson.Run{SchemaVersion: runSchema, CaseID: "K04", Variant: variant, RunID: id, Attempt: 2, Series: 1,
			PlanSHA256: testPlan, Role: "formal", Purpose: "formal", Environment: "kind",
			Injections: []runjson.Injection{{Kind: "vm-reset", Host: "worker-a"}}}}
	}
	full, empty := run("main", "20261208T100000Z-0a1b"), run("two-containers", "20261208T100100Z-0a1b")
	full.CPUModel, full.BootIDs = "AMD EPYC 7763", map[string][2]string{"worker-a": {"b1", "b2"}}
	var files []string
	for _, r := range []VariantRun{full, empty} {
		dir := filepath.Join(root, string(r.Variant))
		if err := errors.Join(os.Mkdir(dir, 0o755), r.Write(dir)); err != nil {
			t.Fatal(err)
		}
		files = append(files, filepath.Join(string(r.Variant), "run.json"))
	}
	if _, err := WriteSummary(root, testAttempt, files); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "series-1-attempt-2.json"))
	var got struct{ Missing []string }
	if err == nil {
		err = json.Unmarshal(b, &got)
	}
	want := []string{"20261208T100100Z-0a1b lacks the host's CPU model, worker-a's boot IDs around the reset"}
	if err != nil || !slices.Equal(got.Missing, want) {
		t.Errorf("missing in the summary = %q (%v), want %q", got.Missing, err, want)
	}
}

func TestWriteSummaryTimings(t *testing.T) {
	root := t.TempDir()
	writeAttempt(t, root)
	a := testAttempt
	a.Timings = []Timing{{Variant: "main", SetupSeconds: 61.5, RunSeconds: 300, JudgeSeconds: 2, CleanupSeconds: 20}}
	if _, err := WriteSummary(root, a, testFiles); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "series-1-attempt-2.json"))
	var got struct{ Timings []map[string]any }
	if err == nil {
		err = json.Unmarshal(b, &got)
	}
	want := []map[string]any{{"variant": "main", "setupSeconds": 61.5, "runSeconds": 300.0, "judgeSeconds": 2.0, "cleanupSeconds": 20.0}}
	if err != nil || !reflect.DeepEqual(got.Timings, want) {
		t.Errorf("timings in the summary = %v (%v), want %v", got.Timings, err, want)
	}
}

func TestAppendTimings(t *testing.T) {
	f := filepath.Join(t.TempDir(), "step-summary.md")
	for _, s := range []Summary{
		{CaseID: "K01", Timings: []Timing{{Variant: "fwd-add", SetupSeconds: 95.4, RunSeconds: 210.6, JudgeSeconds: 0.2, CleanupSeconds: 25}}},
		{CaseID: "K02", Timings: []Timing{{SetupSeconds: 90, RunSeconds: 400}}},
	} {
		if err := appendTimings(f, s); err != nil {
			t.Fatal(err)
		}
	}
	const head = "\n| Variant | Setup (s) | Run (s) | Judge (s) | Cleanup (s) |\n| --- | ---: | ---: | ---: | ---: |\n"
	want := head + "| K01/fwd-add | 95 | 211 | 0 | 25 |\n" + head + "| K02 | 90 | 400 | 0 | 0 |\n"
	if got, err := os.ReadFile(f); err != nil || string(got) != want {
		t.Errorf("step summary = %q (%v), want %q", got, err, want)
	}
}

func TestNoteTimings(t *testing.T) {
	s := Summary{CaseID: "K02", Timings: []Timing{{SetupSeconds: 90}}}
	for _, tc := range []struct {
		name, file string
		logged     bool
	}{
		{"no step summary", "", false},
		{"unwritable step summary", filepath.Join(t.TempDir(), "missing", "step-summary.md"), true},
		{"step summary", filepath.Join(t.TempDir(), "step-summary.md"), false},
	} {
		var logs []string
		noteTimings(func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }, tc.file, s)
		if got := len(logs) > 0; got != tc.logged {
			t.Errorf("%s: logged %q, want a log %v", tc.name, logs, tc.logged)
		}
		if _, err := os.Stat(tc.file); (err == nil) != (tc.file != "" && !tc.logged) {
			t.Errorf("%s: stat of the step summary: %v", tc.name, err)
		}
	}
}

func TestWriteSummaryNoSchemaVersion(t *testing.T) {
	root := t.TempDir()
	writeAttempt(t, root)
	p := filepath.Join(root, "two-containers/run.json")
	b, err := os.ReadFile(p)
	var r map[string]any
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err != nil {
		t.Fatal(err)
	}
	delete(r, "schemaVersion")
	if b, err = json.Marshal(r); err == nil {
		err = os.WriteFile(p, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	s, err := WriteSummary(root, testAttempt, testFiles)
	if err != nil || s.Verdict != "INVALID" || !slices.ContainsFunc(s.Reasons, func(r runjson.Reason) bool { return strings.Contains(string(r), "has no schema version") }) {
		t.Errorf("WriteSummary = %s %q (%v), want INVALID with no schema version", s.Verdict, s.Reasons, err)
	}
}

func TestWriteSummaryNeverRewrites(t *testing.T) {
	root := t.TempDir()
	writeAttempt(t, root)
	if _, err := WriteSummary(root, testAttempt, testFiles); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(root, "series-1-attempt-2.json"))
	sums, _ := os.ReadFile(filepath.Join(root, "SHA256SUMS"))
	if _, err := WriteSummary(root, testAttempt, testFiles[:1]); !errors.Is(err, fs.ErrExist) {
		t.Errorf("second WriteSummary = %v, want fs.ErrExist", err)
	}
	after, _ := os.ReadFile(filepath.Join(root, "series-1-attempt-2.json"))
	sumsAfter, _ := os.ReadFile(filepath.Join(root, "SHA256SUMS"))
	if string(after) != string(before) || string(sumsAfter) != string(sums) {
		t.Errorf("second WriteSummary changed the summary or SHA256SUMS")
	}
}

func TestWriteSummaryRefuses(t *testing.T) {
	with := func(f func(*Attempt)) Attempt {
		a := testAttempt
		f(&a)
		return a
	}
	for _, tc := range []struct {
		name  string
		a     Attempt
		files []string
	}{
		{"no case", with(func(a *Attempt) { a.CaseID = "" }), testFiles},
		{"series 0", with(func(a *Attempt) { a.Series = 0 }), testFiles},
		{"attempt 0", with(func(a *Attempt) { a.Attempt = 0 }), testFiles},
		{"attempt 4", with(func(a *Attempt) { a.Attempt = 4 }), testFiles},
		{"short plan", with(func(a *Attempt) { a.PlanSHA256 = testPlan[1:] }), testFiles},
		{"upper-case plan", with(func(a *Attempt) { a.PlanSHA256 = "9F" + testPlan[2:] }), testFiles},
		{"no variants", with(func(a *Attempt) { a.Variants = nil }), testFiles},
		{"variant twice", with(func(a *Attempt) { a.Variants = []string{"main", "two-containers", "main"} }), testFiles},
		{"no purpose", with(func(a *Attempt) { a.Purpose = "" }), testFiles},
		{"no environment", with(func(a *Attempt) { a.Environment = "" }), testFiles},
		{"formal without role", with(func(a *Attempt) { a.Role = "" }), testFiles},
		{"outside the evidence", testAttempt, []string{"../run.json"}},
		{"absolute", testAttempt, []string{"ABS"}},
		{"missing run.json", testAttempt, []string{"main-3/run.json"}},
		{"not JSON", testAttempt, []string{"bad/run.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			root := filepath.Join(parent, "evidence")
			writeAttempt(t, root)
			// A run.json outside the evidence that would be read if allowed.
			outside := runjson.Run{CaseID: "K04", Variant: "main", RunID: "20261208T100000Z-0a1b", Attempt: 2, Verdict: &runjson.Verdict{Value: "PASS"}}
			writeRun(t, parent, "run.json", outside)
			if err := os.Mkdir(filepath.Join(root, "bad"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "bad/run.json"), []byte(`{"caseID": `), 0o644); err != nil {
				t.Fatal(err)
			}
			files := slices.Clone(tc.files)
			if files[0] == "ABS" {
				files[0] = filepath.Join(parent, "run.json")
			}
			if _, err := WriteSummary(root, tc.a, files); err == nil {
				t.Error("WriteSummary succeeded")
			}
			for _, name := range []string{"SHA256SUMS", fmt.Sprintf("series-%d-attempt-%d.json", tc.a.Series, tc.a.Attempt)} {
				if _, err := os.Stat(filepath.Join(root, name)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s: %v, want it not written", name, err)
				}
			}
		})
	}
}
