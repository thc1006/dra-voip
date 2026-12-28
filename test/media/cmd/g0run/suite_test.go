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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/suite"
)

func TestSuiteNewThenAnalyze(t *testing.T) {
	oracleFile, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0a-podman", "-oracle", oracleFile, "-allow-unapproved", "-seed", "7"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new = %d, stderr %s", rc, &stderr)
	}
	dir := strings.TrimSpace(stdout.String())
	if filepath.Dir(dir) != suite.Scratch {
		t.Fatalf("suite new printed %q, want a directory under %s", dir, suite.Scratch)
	}
	s, err := suite.Load(dir)
	if err != nil || !s.Unapproved || s.Seed != 7 || len(s.Runs) != 84 || s.LoadGate == nil || *s.LoadGate != loadGate {
		t.Fatalf("suite.json = %+v, %v; want unapproved, seed 7, 84 runs, gate %+v", s, err, loadGate)
	}
	s.Runs[0].RunID = "r1"
	if err := os.Mkdir(filepath.Join(dir, "r1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"suite", "analyze", "-dir", dir}, &stdout, &stderr); rc != 2 {
		t.Errorf("suite analyze without -oracle = %d, want 2", rc)
	}
	b, err := os.ReadFile(oracleFile)
	if err != nil {
		t.Fatal(err)
	}
	// The same oracle with another sha256.
	other := filepath.Join(t.TempDir(), "oracle-v1.json")
	if err := os.WriteFile(other, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", other}, &stdout, &stderr); rc != 1 {
		t.Errorf("suite analyze with another oracle = %d, want 1", rc)
	}
	var analyzed []string
	old := analyzeRun
	t.Cleanup(func() { analyzeRun = old })
	analyzeRun = func(run string, p oracle.Params, _ *suite.LoadGate) (baseline.RunResult, error) {
		analyzed = append(analyzed, run)
		return baseline.RunResult{NotCounted: []string{"execution/host-state-change: changed during the capture in Netns"}}, nil
	}
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite analyze = %d, stderr %s", rc, &stderr)
	}
	s, _ = suite.Load(dir)
	res := s.Runs[0].Result
	if !slices.Equal(analyzed, []string{filepath.Join(dir, "r1")}) || res == nil || len(res.Reasons) != 1 {
		t.Errorf("analyzed %q, r1's result %+v; want r1 judged by analyzeG0a, with its reason", analyzed, res)
	}
}

func TestSuiteNewRefusesUnapproved(t *testing.T) {
	oracleFile, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	for _, args := range [][]string{
		{"suite", "new", "-env", "g0a-podman", "-oracle", oracleFile},
		{"suite", "new", "-env", "g0a-podman", "-oracle", oracleFile, "-out-root", "out", "-allow-unapproved"},
		{"suite", "new", "-env", "g0a-podman", "-purpose", "check", "-oracle", oracleFile, "-out-root", "out"},
		{"suite", "new", "-env", "g0a-docker", "-purpose", "robustness", "-oracle", oracleFile, "-out-root", "out"},
	} {
		var stdout, stderr bytes.Buffer
		if rc := run(args, &stdout, &stderr); rc != 2 {
			t.Errorf("%q = %d, want 2", args, rc)
		}
	}
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0a-podman", "-oracle", oracleFile, "-out-root", "out"}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "not approved") {
		t.Errorf("suite new of an unapproved oracle = %d, stderr %q; want 1, not approved", rc, &stderr)
	}
	if _, err := os.Stat("out"); err == nil {
		t.Errorf("the refused suite new made out")
	}
}

// A g0b robustness suite runs M20 port-block and stop-relay three times
// each, back to back.
func TestSuiteRobustness(t *testing.T) {
	oracleFile, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	args := []string{"suite", "new", "-env", "g0b", "-purpose", "robustness", "-oracle", oracleFile, "-allow-unapproved", "-seed", "7"}
	if rc := run(args, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new = %d, stderr %s", rc, &stderr)
	}
	s, err := suite.Load(strings.TrimSpace(stdout.String()))
	if err != nil || s.Purpose != "robustness" || s.Environment != "g0b" || s.LoadGate != nil {
		t.Fatalf("suite.json = %+v, %v; want a g0b robustness suite with no load gate", s, err)
	}
	var runs []string
	for _, r := range s.Runs {
		runs = append(runs, fmt.Sprintf("%s %s %d", r.CaseID, r.Variant, r.Attempt))
	}
	pb := []string{"M20 port-block 1", "M20 port-block 2", "M20 port-block 3"}
	sr := []string{"M20 stop-relay 1", "M20 stop-relay 2", "M20 stop-relay 3"}
	if !slices.Equal(runs, slices.Concat(pb, sr)) && !slices.Equal(runs, slices.Concat(sr, pb)) {
		t.Errorf("runs %q, want three of each M20 injection back to back", runs)
	}
}

// TestSuiteNewRefusesNoBatch refuses a suite whose approved oracle has no
// batch for its environment, which only its analysis would have found.
func TestSuiteNewRefusesNoBatch(t *testing.T) {
	oracleFile, err := filepath.Abs("../../oracle/approved/" + approvedSHA256 + ".json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0b", "-oracle", oracleFile, "-out-root", "out"}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), `no batch for environment "g0b"`) {
		t.Errorf("suite new -env g0b of a g0a-podman oracle = %d, stderr %q; want 1, no batch", rc, &stderr)
	}
	if _, err := os.Stat("out"); err == nil {
		t.Errorf("the refused suite new made out")
	}
}

// TestSuiteAnalyzeTone refuses to judge G0a runs by an oracle whose tone
// is not the one they play.
func TestSuiteAnalyzeTone(t *testing.T) {
	oracleFile, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(oracleFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	other := filepath.Join(t.TempDir(), "oracle-v1.json")
	if err := os.WriteFile(other, bytes.Replace(b, []byte(`"phases": 32`), []byte(`"phases": 16`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0a-podman", "-oracle", other, "-allow-unapproved", "-seed", "7"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new = %d, stderr %s", rc, &stderr)
	}
	dir := strings.TrimSpace(stdout.String())
	old := analyzeRun
	t.Cleanup(func() { analyzeRun = old })
	analyzeRun = func(string, oracle.Params, *suite.LoadGate) (baseline.RunResult, error) {
		t.Error("a run was judged by an oracle of another tone")
		return baseline.RunResult{}, nil
	}
	stderr.Reset()
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", other}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "tone") {
		t.Errorf("suite analyze = %d, stderr %q; want 1, a tone error", rc, &stderr)
	}
}

// newScratchSuite makes a suite of the unapproved test oracle under
// scratch and returns its directory and the oracle's path.
func newScratchSuite(t *testing.T) (dir, oracleFile string) {
	t.Helper()
	oracleFile, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	// A G0a suite waits for the host's load before each capture.
	old := readLoad
	t.Cleanup(func() { readLoad = old })
	readLoad = func() (runjson.Load, error) { return runjson.Load{}, nil }
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0a-podman", "-oracle", oracleFile, "-allow-unapproved"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new = %d, stderr %s", rc, &stderr)
	}
	return strings.TrimSpace(stdout.String()), oracleFile
}

func TestSuiteCaptureRunsVariant(t *testing.T) {
	dir, oracleFile := newScratchSuite(t)
	var calls [][]string
	old := runVariant
	t.Cleanup(func() { runVariant = old })
	runVariant = func(args []string, stdout, _ io.Writer) int {
		calls = append(calls, args)
		if len(calls) == 3 {
			return 1 // no run directory: the capture stops
		}
		run := filepath.Join(dir, fmt.Sprint("run", len(calls)))
		if err := os.Mkdir(run, 0o755); err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintln(stdout, run)
		return 1 // a failed check still leaves a run
	}
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "capture", "-dir", dir, "-oracle", oracleFile, "--", "-nftclock", "/x"}, &stdout, &stderr); rc != 1 {
		t.Fatalf("suite capture = %d, want 1 where a run left no directory", rc)
	}
	s, _ := suite.Load(dir)
	if s.Runs[0].RunID != "run1" || s.Runs[1].RunID != "run2" || s.Runs[2].RunID != "" {
		t.Errorf("run IDs %q %q %q, want run1 run2 and none", s.Runs[0].RunID, s.Runs[1].RunID, s.Runs[2].RunID)
	}
	want := []string{"variant", "-case", s.Runs[0].CaseID, "-variant", string(s.Runs[0].Variant), "-out-root", dir, "-oracle", oracleFile, "-nftclock", "/x"}
	if !slices.Equal(calls[0], want) {
		t.Errorf("first call %q, want %q", calls[0], want)
	}
}

func TestSuiteCaptureRefusesOtherOracle(t *testing.T) {
	dir, oracleFile := newScratchSuite(t)
	b, err := os.ReadFile(oracleFile)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "oracle-v1.json")
	if err := os.WriteFile(other, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	old := runVariant
	t.Cleanup(func() { runVariant = old })
	runVariant = func([]string, io.Writer, io.Writer) int {
		t.Fatal("g0run variant ran with another oracle")
		return 0
	}
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "capture", "-dir", dir, "-oracle", other}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "the suite's oracle") {
		t.Errorf("suite capture with another oracle = %d, stderr %q; want 1 and the two hashes", rc, &stderr)
	}
}

// TestSuiteNewSameID makes a suite whose first ID is already taken.
func TestSuiteNewSameID(t *testing.T) {
	first, oracleFile := newScratchSuite(t)
	const next = "20261207T120000Z-0001"
	ids := []string{filepath.Base(first), next}
	old := newRunID
	t.Cleanup(func() { newRunID = old })
	newRunID = func() string {
		id := ids[0]
		ids = ids[1:]
		return id
	}
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0a-podman", "-oracle", oracleFile, "-allow-unapproved"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new = %d, stderr %s", rc, &stderr)
	}
	dir := strings.TrimSpace(stdout.String())
	s, err := suite.Load(dir)
	if err != nil || filepath.Base(dir) != next || s.ID != next {
		t.Errorf("suite %s in %s, %v; want %s", s.ID, dir, err, next)
	}
}

func TestSuiteNewOnly(t *testing.T) {
	_, oracleFile := newScratchSuite(t)
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0a-podman", "-oracle", oracleFile, "-allow-unapproved", "-only", "T8/400ms,M01"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new -only = %d, stderr %s", rc, &stderr)
	}
	s, err := suite.Load(strings.TrimSpace(stdout.String()))
	var runs []string
	for _, r := range s.Runs {
		runs = append(runs, r.CaseID)
	}
	slices.Sort(runs)
	if want := []string{"M01", "M01", "M01", "T8", "T8", "T8"}; err != nil || !slices.Equal(runs, want) {
		t.Errorf("runs %q, %v; want %q", runs, err, want)
	}
	if rc := run([]string{"suite", "new", "-env", "g0a-podman", "-oracle", oracleFile, "-allow-unapproved", "-only", "M02"}, &stdout, &stderr); rc != 2 {
		t.Errorf("suite new -only M02 = %d, want 2", rc)
	}
}

func TestSuiteG0b(t *testing.T) {
	oracleFile, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	args := []string{"suite", "new", "-env", "g0b", "-purpose", "check", "-oracle", oracleFile, "-allow-unapproved", "-seed", "7", "-only", "selftest/1,T6/kill"}
	if rc := run(args, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new = %d, stderr %s", rc, &stderr)
	}
	dir := strings.TrimSpace(stdout.String())
	s, err := suite.Load(dir)
	if err != nil || s.Purpose != "check" || s.Environment != "g0b" || s.LoadGate != nil {
		t.Fatalf("suite.json = %+v, %v; want a g0b check with no load gate", s, err)
	}
	var runs []string
	for _, r := range s.Runs {
		runs = append(runs, fmt.Sprintf("%s %s %d", r.CaseID, r.Variant, r.Attempt))
	}
	grouped := [][]string{{"selftest 1 1", "selftest 1 2", "selftest 1 3", "T6 kill 1", "T6 kill 2", "T6 kill 3"},
		{"T6 kill 1", "T6 kill 2", "T6 kill 3", "selftest 1 1", "selftest 1 2", "selftest 1 3"}}
	if !slices.ContainsFunc(grouped, func(want []string) bool { return slices.Equal(runs, want) }) {
		t.Errorf("runs %q, want each item's three back to back", runs)
	}
	// The baseline: 26 items, M01 among them, three runs each.
	var out bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0b", "-oracle", oracleFile, "-allow-unapproved", "-seed", "7"}, &out, &stderr); rc != 0 {
		t.Fatalf("suite new -env g0b = %d, stderr %s", rc, &stderr)
	}
	g, err := suite.Load(strings.TrimSpace(out.String()))
	var m01 []int
	for _, r := range g.Runs {
		if r.CaseID == "M01" {
			m01 = append(m01, r.Attempt)
		}
	}
	if err != nil || len(g.Runs) != 78 || !slices.Equal(m01, []int{1, 2, 3}) {
		t.Errorf("g0b baseline: %d runs, M01 attempts %v, %v; want 78, [1 2 3]", len(g.Runs), m01, err)
	}
	stderr.Reset()
	if rc := run([]string{"suite", "capture", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "labctl suite") {
		t.Errorf("suite capture of a g0b suite = %d, stderr %q; want 1, labctl suite", rc, &stderr)
	}
	s.Runs[0].RunID = "r1"
	if err := os.Mkdir(filepath.Join(dir, "r1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"suite", "analyze", "-dir", dir}, &stdout, &stderr); rc != 2 {
		t.Errorf("suite analyze of a g0b suite without -oracle = %d, want 2", rc)
	}
	var analyzed []string
	old := analyzeG0b
	t.Cleanup(func() { analyzeG0b = old })
	analyzeG0b = func(run string, p oracle.Params) (baseline.RunResult, error) {
		analyzed = append(analyzed, run)
		return baseline.RunResult{NotCounted: []string{"execution/premise: wrapper-kill not reached"}}, nil
	}
	other := filepath.Join(t.TempDir(), "oracle.json")
	b, err := os.ReadFile(oracleFile)
	if err == nil {
		err = os.WriteFile(other, append(b, '\n'), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", other}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "sha256") || analyzed != nil {
		t.Errorf("suite analyze with another oracle = %d, stderr %q, analyzed %q; want 1, a sha256 error, none", rc, &stderr, analyzed)
	}
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite analyze = %d, stderr %s", rc, &stderr)
	}
	s, _ = suite.Load(dir)
	if !slices.Equal(analyzed, []string{filepath.Join(dir, "r1")}) || s.Runs[0].Result == nil {
		t.Errorf("analyzed %q, result %+v; want r1 judged by g0b.Analyze", analyzed, s.Runs[0].Result)
	}
}

// TestSuiteAnalyzeG0bT1 compares the r of a g0b suite's T1 runs across
// their delays, by the g0b batch of the approved oracle. The r and X are
// those of the nine T1 runs of a lab check suite of 2026-12-12.
func TestSuiteAnalyzeG0bT1(t *testing.T) {
	const sum = "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae"
	oracleFile, err := filepath.Abs("../../oracle/approved/" + sum + ".json")
	if err != nil {
		t.Fatal(err)
	}
	runs := []struct {
		id, delay string
		r, x      float64
	}{
		{"20261212T123409Z-4ace", "200ms", 37.22, 4.421},
		{"20261212T123537Z-dd7f", "200ms", 37.733, 7.652},
		{"20261212T123703Z-80cd", "200ms", 36.954, 6.888},
		{"20261212T125517Z-5ade", "0ms", 36.638, 5.357},
		{"20261212T125646Z-8f23", "0ms", 38.908, 3.241},
		{"20261212T125812Z-f23c", "0ms", 40.001, 1.133},
		{"20261212T130024Z-2d75", "2000ms", 36.438, 6.678},
		{"20261212T130153Z-c83f", "2000ms", 36.504, 5.699},
		{"20261212T130320Z-7103", "2000ms", 37.18, 8.07},
	}
	// suiteOf writes the suite with every run kept and holding; the
	// analysis of the first run gets r later by late ms.
	suiteOf := func(late float64) string {
		dir := t.TempDir()
		s := suite.Suite{ID: "20261212T122801Z-298f", Environment: "g0b", Purpose: "baseline", OracleSHA256: sum}
		for i, x := range runs {
			run := filepath.Join(dir, x.id)
			// The G0a fixture: the comparison reads only the outcome.
			r := readRun(t, g0aRunDir(t))
			r.CaseID, r.Variant, r.Outcome = "T1", runjson.Variant(x.delay), &runjson.Outcome{Declared: "condition", Holds: true}
			if err := os.MkdirAll(run, 0o755); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(r)
			if err == nil {
				err = os.WriteFile(filepath.Join(run, "run.json"), raw, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			f := &analysis.FirstSample{RMs: x.r, XMs: x.x}
			if i == 0 {
				f.RMs += late
			}
			d := analysis.Direction{Direction: judge.Direction{CallID: "c1", From: "ua-b", To: "ua-a"}, FirstSample: f}
			if err := analysis.Write(run, analysis.Analysis{RunID: x.id, Directions: []analysis.Direction{d}}); err != nil {
				t.Fatal(err)
			}
			s.Runs = append(s.Runs, suite.Run{CaseID: "T1", Variant: runjson.Variant(x.delay), Attempt: i%3 + 1, RunID: runjson.RunID(x.id),
				Result: &suite.Result{Decision: "keep", Why: "every judgment holds"}})
		}
		if err := s.Save(dir); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dir := suiteOf(0)
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 0 ||
		!strings.HasPrefix(stdout.String(), "T1 across delays holds in 27 pairs") {
		t.Fatalf("suite analyze = %d, stdout %q, stderr %q; want 0 and 27 pairs holding", rc, &stdout, &stderr)
	}
	// B is the g0b batch's w0 interval, 0.39 to 52.178 ms, and 40 ms.
	out, err := os.ReadFile(filepath.Join(dir, t1File))
	want := "20261212T125812Z-f23c 20261212T130024Z-2d75 r differs by 3.563 ms, at most 91.788; X by 5.545\n"
	if err != nil || strings.Count(string(out), "\n") != 27 || !strings.Contains(string(out), want) {
		t.Errorf("%s:\n%s(%v)\nwant 27 pairs with %q", t1File, out, err, want)
	}
	// 4ace 100 ms later is over B against every run of another delay.
	stdout.Reset()
	stderr.Reset()
	if rc := run([]string{"suite", "analyze", "-dir", suiteOf(100), "-oracle", oracleFile}, &stdout, &stderr); rc != 1 ||
		!strings.Contains(stderr.String(), "20261212T123409Z-4ace") {
		t.Errorf("suite analyze, r of 4ace 100 ms later = %d, stderr %q; want 1 naming 4ace", rc, &stderr)
	}
}

// TestSuiteCalibration plans a calibration batch, captures it with g0run
// variant -purpose calibration and measures each run against the first
// run's host state, relay-1 at the wrong address in wrong-advertised-ip.
func TestSuiteCalibration(t *testing.T) {
	_, oracleFile := newScratchSuite(t)
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0a-podman", "-purpose", "calibration", "-oracle", oracleFile, "-allow-unapproved", "-seed", "7"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new = %d, stderr %s", rc, &stderr)
	}
	dir := strings.TrimSpace(stdout.String())
	s, _ := suite.Load(dir)
	count := map[string]int{}
	for _, r := range s.Runs {
		count[r.CaseID+" "+string(r.Variant)]++
	}
	want := map[string]int{"M01 ": 20, "M20 port-block": 5, "M20 stop-relay": 5, "M20 wrong-advertised-ip": 5, "T2 ": 5}
	if s.Purpose != "calibration" || !maps.Equal(count, want) || s.LoadGate == nil || *s.LoadGate != loadGate {
		t.Fatalf("suite %s of runs %v, load gate %+v; want calibration of %v, gate %+v", s.Purpose, count, s.LoadGate, want, loadGate)
	}

	old, oldCal, oldLoad := runVariant, calibrateRun, readLoad
	t.Cleanup(func() { runVariant, calibrateRun, readLoad = old, oldCal, oldLoad })
	readLoad = func() (runjson.Load, error) { return runjson.Load{}, nil }
	var args []string
	runVariant = func(a []string, _, _ io.Writer) int {
		args = a
		return 1 // no run directory: the capture stops
	}
	run([]string{"suite", "capture", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr)
	if !slices.Contains(args, "-purpose") || args[slices.Index(args, "-purpose")+1] != "calibration" {
		t.Errorf("g0run variant %q, want -purpose calibration", args)
	}

	var seen []string
	calibrateRun = func(in offline.Input, first *calib.HostState, _ calib.Gate) (calib.Run, calib.HostState, error) {
		relay, _ := in.Topology.Relay(1)
		seen = append(seen, fmt.Sprintf("%s %s %t", filepath.Base(in.Dir), relay.IP, first != nil))
		if filepath.Base(in.Dir) == "r2" {
			return calib.Run{Reasons: []string{"precondition/host-state: differs"}}, calib.HostState{}, nil
		}
		return calib.Run{Included: true}, calib.HostState{}, nil
	}
	s.Runs[0], s.Runs[1], s.Runs[2] = suite.Run{CaseID: "M01", Attempt: 1, RunID: "r1"}, suite.Run{CaseID: "M20", Variant: "wrong-advertised-ip", Attempt: 1, RunID: "r2"}, suite.Run{CaseID: "M01", Attempt: 1}
	for _, id := range []string{"r1", "r2", "r3"} {
		if err := os.Mkdir(filepath.Join(dir, id), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite analyze = %d, stderr %s", rc, &stderr)
	}
	s, _ = suite.Load(dir)
	if r := s.Runs[1].Result; s.Runs[0].Result.Why != "included in the batch" || r.Why != "left out of the batch" || len(r.Reasons) != 1 {
		t.Errorf("results %+v and %+v, want r1 included and r2 left out", s.Runs[0].Result, r)
	}
	s.Runs[2].RunID = "r3"
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite analyze again = %d, stderr %s", rc, &stderr)
	}
	// r1 again for its host state, then r3 against it.
	if want := []string{"r1 10.77.10.11 false", "r2 192.0.2.1 true", "r1 10.77.10.11 false", "r3 10.77.10.11 true"}; !slices.Equal(seen, want) {
		t.Errorf("measured %q, want %q", seen, want)
	}
}

// TestSuiteCalibrationG0b plans a G0b calibration batch: M01 and the
// three M20 variants, no T2, and no start gate.
func TestSuiteCalibrationG0b(t *testing.T) {
	_, oracleFile := newScratchSuite(t)
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0b", "-purpose", "calibration", "-oracle", oracleFile, "-allow-unapproved", "-seed", "7"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new = %d, stderr %s", rc, &stderr)
	}
	s, err := suite.Load(strings.TrimSpace(stdout.String()))
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, r := range s.Runs {
		count[r.CaseID+" "+string(r.Variant)]++
	}
	want := map[string]int{"M01 ": 20, "M20 port-block": 5, "M20 stop-relay": 5, "M20 wrong-advertised-ip": 5}
	if s.Environment != "g0b" || s.Purpose != "calibration" || !maps.Equal(count, want) || s.LoadGate != nil {
		t.Errorf("suite %s %s of runs %v, load gate %+v; want g0b calibration of %v, no gate", s.Environment, s.Purpose, count, s.LoadGate, want)
	}

	// suite analyze measures a run on G0b's capture points.
	old := calibrateRun
	t.Cleanup(func() { calibrateRun = old })
	var points []offline.Point
	var gate calib.Gate
	calibrateRun = func(in offline.Input, _ *calib.HostState, g calib.Gate) (calib.Run, calib.HostState, error) {
		points, gate = in.Points, g
		return calib.Run{Included: true}, calib.HostState{}, nil
	}
	dir := strings.TrimSpace(stdout.String())
	s.Runs[0].RunID = "r1"
	if err := errors.Join(os.Mkdir(filepath.Join(dir, "r1"), 0o755), s.Save(dir)); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite analyze = %d, stderr %s", rc, &stderr)
	}
	s, _ = suite.Load(dir)
	if r := s.Runs[0].Result; r == nil || r.Why != "included in the batch" || len(points) < 2 || points[0].ID == "bridge" || gate != (calib.Gate{}) {
		t.Errorf("result %+v, points %v, gate %+v; want r1 measured on the VM taps with no gate", r, points, gate)
	}
}

// TestSuiteCalibrationNotStarted measures no capture of a G0b calibration
// run that did not start: it runs again once for a cause in the
// environment, and is left uncounted for a gate it failed.
func TestSuiteCalibrationNotStarted(t *testing.T) {
	b, err := os.ReadFile("../../runjson/testdata/g0b-not-started.json")
	if err != nil {
		t.Fatal(err)
	}
	_, oracleFile := newScratchSuite(t)
	_, sum, err := oracle.Load(oracleFile)
	if err != nil {
		t.Fatal(err)
	}
	const stopped, bootFiles = "execution/not-started: push-inputs: disk full", "precondition/boot-files: worker-a kernel sha256 differs from the baseline"
	for _, tc := range []struct {
		name, why        string
		reruns           []runjson.Rerun
		decision         string
		caseID, variant  string
		wantCalibVariant string
	}{
		{"stopped", stopped, nil, "rerun", "M20", "stop-relay", "stop-relay"},
		{"stopped again", stopped, []runjson.Rerun{{RunID: "r0", Category: "environment"}}, "uncounted", "M20", "stop-relay", "stop-relay"},
		{"gate", bootFiles, nil, "uncounted", "M20", "stop-relay", "stop-relay"},
		{"M01 stopped", stopped, nil, "rerun", "M01", "", "clean"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var r map[string]any
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			r["purpose"], r["notStarted"], r["caseID"] = "calibration", []string{tc.why}, tc.caseID
			if tc.variant == "" {
				delete(r, "variant")
			}
			// ua-1 converged, and, unless the case is the boot files, no
			// boot file differs.
			vm := r["clocks"].(map[string]any)["convergence"].(map[string]any)["vms"].([]any)[0].(map[string]any)
			vm["converged"], vm["waitTo"] = true, "2026-12-05T01:59:30.000125Z"
			last := vm["last"].(map[string]any)
			last["skewPpm"], last["systemTimeS"] = 0.375, 0.000125
			if tc.why != bootFiles {
				boot := r["build"].(map[string]any)["kernels"].([]any)[3].(map[string]any)["boot"].(map[string]any)
				boot["kernelSHA256"] = "42f083196bf0997a4f9c37295e311eb5012aa59e383c15b8ba466070af14cd8f"
			}
			delete(r, "outcome")
			delete(r, "oracleSHA256")
			r["calibration"] = map[string]any{"included": false, "excludedReason": "execution/not-judged: g0run suite analyze measures the run"}
			dir := t.TempDir()
			s := suite.Suite{ID: "s1", Environment: "g0b", Purpose: "calibration", OracleSHA256: runjson.SHA256(sum), Unapproved: true,
				Runs: []suite.Run{{CaseID: tc.caseID, Variant: runjson.Variant(tc.variant), Attempt: 1, RunID: runjson.RunID(r["runID"].(string)), Reruns: tc.reruns}}}
			run1 := filepath.Join(dir, r["runID"].(string))
			j, err := json.Marshal(r)
			if err == nil {
				err = errors.Join(os.Mkdir(run1, 0o755), os.WriteFile(filepath.Join(run1, "run.json"), j, 0o644), s.Save(dir))
			}
			if err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 0 {
				t.Fatalf("suite analyze = %d, stderr %s", rc, &stderr)
			}
			s, _ = suite.Load(dir)
			if res := s.Runs[0].Result; res == nil || res.Decision != tc.decision || !slices.Equal(res.Reasons, []runjson.Reason{runjson.Reason(tc.why)}) {
				t.Errorf("result %+v; want %s for %s", res, tc.decision, tc.why)
			}
			// g0run calibrate reads it as left out.
			if c, err := calib.ReadRun(run1); err != nil || c.Included || !slices.Equal(c.Reasons, []string{tc.why}) || c.Variant != tc.wantCalibVariant {
				t.Errorf("calib.json %+v, %v; want it left out for %s, variant %s", c, err, tc.why, tc.wantCalibVariant)
			}
		})
	}
}

// TestSuiteCalibrationNoTopology stops at a G0b run of g2.cfg that kept no
// topology, without measuring it.
func TestSuiteCalibrationNoTopology(t *testing.T) {
	old := calibrateRun
	t.Cleanup(func() { calibrateRun = old })
	calibrateRun = func(in offline.Input, _ *calib.HostState, _ calib.Gate) (calib.Run, calib.HostState, error) {
		t.Errorf("measured on relays %+v", in.Topology.Relays)
		return calib.Run{}, calib.HostState{}, nil
	}
	dir := t.TempDir()
	s := suite.Suite{ID: "s1", Environment: "g0b", Purpose: "calibration", Runs: []suite.Run{{CaseID: "M01", Attempt: 1, RunID: "r1"}}}
	cfg := filepath.Join(dir, "r1", g0a.G2Cfg)
	if err := errors.Join(os.MkdirAll(filepath.Dir(cfg), 0o755), os.WriteFile(cfg, nil, 0o644), s.Save(dir)); err != nil {
		t.Fatal(err)
	}
	if err := measureCalibration(dir, s, oracle.Params{}); err == nil || !strings.Contains(err.Error(), "topology.json") {
		t.Errorf("measureCalibration() = %v, want that topology.json is missing", err)
	}
}

// TestSuiteCalibrationCaptureGate captures each run of a calibration
// suite once load1 is at most the gate, or once the wait ran out, and
// records how the wait ended.
func TestSuiteCalibrationCaptureGate(t *testing.T) {
	_, oracleFile := newScratchSuite(t)
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0a-podman", "-purpose", "calibration", "-oracle", oracleFile, "-allow-unapproved"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new = %d, stderr %s", rc, &stderr)
	}
	dir := strings.TrimSpace(stdout.String())
	old, oldLoad, oldPoll := runVariant, readLoad, loadPoll
	t.Cleanup(func() { runVariant, readLoad, loadPoll = old, oldLoad, oldPoll })
	loadPoll = 0
	var loads []float64
	reads := 0
	readLoad = func() (runjson.Load, error) {
		reads++
		return runjson.Load{Load1: loads[reads-1]}, nil
	}
	var started []int
	runVariant = func(_ []string, stdout, _ io.Writer) int {
		started = append(started, reads)
		if len(started)%2 == 0 {
			return 1 // no run directory: the capture stops
		}
		run := filepath.Join(dir, fmt.Sprint("run", len(started)))
		if err := os.Mkdir(run, 0o755); err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintln(stdout, run)
		return 0
	}
	loads = []float64{40, 35, 32, 1}
	run([]string{"suite", "capture", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr)
	s, _ := suite.Load(dir)
	if w := s.Runs[0].LoadWait; !slices.Equal(started, []int{3, 4}) || w == nil || *w != (suite.LoadWait{Load1: 32}) {
		t.Errorf("g0run variant after reads %v, first wait %+v; want after reads 3 and 4, a wait that ended at load1 32", started, w)
	}
	s.LoadGate.WaitS = 0
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	loads = append(loads, 50, 1)
	run([]string{"suite", "capture", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr)
	s, _ = suite.Load(dir)
	if r := s.Runs[1]; r.RunID != "run3" || r.LoadWait == nil || *r.LoadWait != (suite.LoadWait{Load1: 50, Expired: true}) {
		t.Errorf("second run %+v, wait %+v; want run3 captured after a wait that ran out at load1 50", r, r.LoadWait)
	}
}

// TestSuiteCalibrationFrameLoss runs an item whose runs lose frames, or
// whose G0b blocks are over the width limit, again up to three times,
// also when the load gate leaves out a rerun: one clean run in four ends
// it, and four left out stop the calibration as too noisy.
func TestSuiteCalibrationFrameLoss(t *testing.T) {
	_, oracleFile := newScratchSuite(t)
	_, sum, err := oracle.Load(oracleFile)
	if err != nil {
		t.Fatal(err)
	}
	old := calibrateRun
	t.Cleanup(func() { calibrateRun = old })
	lost := judge.ExecutionUAFrameLoss.Reason("ua-b/out/pjsua.log 18:07:49.425: Frame lost, recovered!")
	over := calib.OverLoadGate(calib.Gate{Load1: 20}, calib.Load{LoadAvg1: 25})
	overrun := judge.ExecutionRecorderOverrun.Reason("ua-b/out/rec.wav runs 20 ms past its disconnect")
	wide := judge.LimitInjectionWidth.Reason("3 ms wide, at most 2 ms")
	for _, tc := range []struct {
		name  string
		left  []string // why each run is left out, "" for none
		noisy bool
	}{
		{"three lossy, then clean", []string{lost, lost, lost, ""}, false},
		{"four lossy", []string{lost, lost, lost, lost}, true},
		{"lossy, then over the load gate", []string{lost, over, over, over}, true},
		{"recorder overruns and a lossy run", []string{overrun, overrun, lost, overrun}, true},
		{"three blocks too wide, then clean", []string{wide, wide, wide, ""}, false},
		{"blocks too wide", []string{wide, wide, wide, wide}, true},
	} {
		dir := t.TempDir()
		s := suite.Suite{ID: "s1", Environment: "g0a-podman", Purpose: "calibration", OracleSHA256: runjson.SHA256(sum), Unapproved: true,
			LoadGate: &suite.LoadGate{Load1: 20, WaitS: 600}, Runs: []suite.Run{{CaseID: "M01", Attempt: 1, RunID: "r1"}}}
		if err := s.Save(dir); err != nil {
			t.Fatal(err)
		}
		calibrateRun = func(in offline.Input, _ *calib.HostState, _ calib.Gate) (calib.Run, calib.HostState, error) {
			c := calib.Run{Environment: "g0a-podman", Variant: "clean", Included: true}
			n, _ := strconv.Atoi(strings.TrimPrefix(filepath.Base(in.Dir), "r"))
			if why := tc.left[n-1]; why != "" {
				c.Included, c.Reasons = false, []string{why}
			}
			return c, calib.HostState{}, calib.WriteRun(in.Dir, c)
		}
		var stdout, stderr bytes.Buffer
		for i := 1; ; i++ {
			if err := os.Mkdir(filepath.Join(dir, fmt.Sprint("r", i)), 0o755); err != nil {
				t.Fatal(err)
			}
			if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 0 {
				t.Fatalf("suite analyze = %d, stderr %s", rc, &stderr)
			}
			s, _ = suite.Load(dir)
			last := &s.Runs[len(s.Runs)-1]
			if last.RunID != "" || i > 5 {
				break
			}
			last.RunID = runjson.RunID(fmt.Sprint("r", i+1))
			if err := s.Save(dir); err != nil {
				t.Fatal(err)
			}
		}
		if len(s.Runs) != 4 || s.Runs[3].Result.Decision != "keep" || len(s.Runs[3].Reruns) != 3 {
			t.Errorf("%s: runs %+v; want r1 run again three times, the last kept", tc.name, s.Runs)
		}
		rc := run([]string{"calibrate", "-oracle", oracleFile, "-suite", dir, "-out", t.TempDir()}, &stdout, &stderr)
		if noisy := strings.Contains(stderr.String(), "the runner is too noisy: lost frames, a recorder overrun, a block over its width limit or the load gate left out each of the 4 runs of M01 attempt 1"); rc == 0 || noisy != tc.noisy {
			t.Errorf("%s: calibrate = %d, stderr %q; want it to fail, as too noisy %v", tc.name, rc, &stderr, tc.noisy)
		}
		stderr.Reset()
	}
}

// TestSuiteCalibrationLoadGate measures each run against the suite's
// own load gate, and runs a run left out for it again, but not its rerun.
// A calibration suite with no gate is not measured.
func TestSuiteCalibrationLoadGate(t *testing.T) {
	_, oracleFile := newScratchSuite(t)
	_, sum, err := oracle.Load(oracleFile)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	s := suite.Suite{ID: "s1", Environment: "g0a-podman", Purpose: "calibration", OracleSHA256: runjson.SHA256(sum), Unapproved: true,
		Runs: []suite.Run{{CaseID: "M20", Variant: "stop-relay", Attempt: 2, RunID: "r1"}}}
	for _, id := range []string{"r1", "r2"} {
		if err := os.Mkdir(filepath.Join(dir, id), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "loadGate") {
		t.Errorf("suite analyze with no load gate = %d, stderr %q; want 1, no loadGate", rc, &stderr)
	}
	s.LoadGate = &suite.LoadGate{Load1: 20, WaitS: 600}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	old := calibrateRun
	t.Cleanup(func() { calibrateRun = old })
	var gates []calib.Gate
	calibrateRun = func(_ offline.Input, _ *calib.HostState, g calib.Gate) (calib.Run, calib.HostState, error) {
		gates = append(gates, g)
		return calib.Run{Reasons: []string{calib.OverLoadGate(g, calib.Load{LoadAvg1: 25})}}, calib.HostState{}, nil
	}
	for range 2 {
		if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 0 {
			t.Fatalf("suite analyze = %d, stderr %s", rc, &stderr)
		}
		s, _ = suite.Load(dir)
		s.Runs[len(s.Runs)-1].RunID = "r2"
		s.Runs[len(s.Runs)-1].LoadWait = &suite.LoadWait{Load1: 21, WaitedS: 600, Expired: true}
		if err := s.Save(dir); err != nil {
			t.Fatal(err)
		}
	}
	s, _ = suite.Load(dir)
	if len(s.Runs) != 2 || s.Runs[0].Result.Decision != "rerun" || s.Runs[1].Result.Decision != "keep" {
		t.Fatalf("runs %+v; want r1 run again once, as r2", s.Runs)
	}
	if again := s.Runs[1]; again.CaseID != "M20" || again.Variant != "stop-relay" || again.Attempt != 2 || len(again.Reruns) != 1 || again.Reruns[0].RunID != "r1" || again.Reruns[0].Category != "environment" {
		t.Errorf("rerun %+v; want stop-relay attempt 2 in place of r1, for the environment", again)
	}
	// r1 is measured again as the suite's first run.
	if want := []calib.Gate{{Load1: 20}, {Load1: 20}, {Load1: 20, Expired: true}}; !slices.Equal(gates, want) {
		t.Errorf("gates %+v, want %+v", gates, want)
	}
}

// TestSuiteAnalyzeDirty refuses to analyze an approved G0a suite from a
// worktree with uncommitted changes, which run.json would not show.
func TestSuiteAnalyzeDirty(t *testing.T) {
	oracleFile, err := filepath.Abs("../../oracle/approved/" + approvedSHA256 + ".json")
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := newScratchSuite(t)
	s, err := suite.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Unapproved, s.OracleSHA256 = false, approvedSHA256
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	oldCommits, oldRun := analyzerCommits, analyzeRun
	t.Cleanup(func() { analyzerCommits, analyzeRun = oldCommits, oldRun })
	analyzeRun = func(string, oracle.Params, *suite.LoadGate) (baseline.RunResult, error) {
		return baseline.RunResult{}, nil
	}
	for _, dirty := range []bool{true, false} {
		analyzerCommits = func() (runjson.Commits, error) { return runjson.Commits{Analyzer: analyzer, TestDirty: dirty}, nil }
		var stdout, stderr bytes.Buffer
		rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr)
		if dirty != (rc == 1 && strings.Contains(stderr.String(), "uncommitted changes")) || !dirty && rc != 0 {
			t.Errorf("dirty %v: suite analyze = %d, stderr %q", dirty, rc, &stderr)
		}
	}
}

// TestSuiteAnalyzeRunOracle refuses to judge a run by another oracle than
// the one its run.json says it ran with.
func TestSuiteAnalyzeRunOracle(t *testing.T) {
	b, err := os.ReadFile("../../runjson/testdata/g0a-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	dir, oracleFile := newScratchSuite(t)
	s, err := suite.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Runs[0].RunID = "r1"
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "r1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "r1", "run.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	var analyzed []string
	old := analyzeRun
	t.Cleanup(func() { analyzeRun = old })
	analyzeRun = func(run string, _ oracle.Params, _ *suite.LoadGate) (baseline.RunResult, error) {
		analyzed = append(analyzed, run)
		return baseline.RunResult{}, nil
	}
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "ran with oracle") || analyzed != nil {
		t.Errorf("suite analyze = %d, analyzed %q, stderr %q; want 1, ran with another oracle", rc, analyzed, &stderr)
	}
}

// approvedSHA256 is the oracle in oracle/approved.
const approvedSHA256 = "d9677a3cbd56120733414244d6fcde8e0c5250aec07529ba60ff8fa22ee2ff6d"

// TestSuiteAnalyzeRefusesUnapproved refuses to judge a suite that
// suite.json marks approved by an oracle that is not.
func TestSuiteAnalyzeRefusesUnapproved(t *testing.T) {
	dir, oracleFile := newScratchSuite(t)
	s, err := suite.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Unapproved = false
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	old := analyzerCommits
	t.Cleanup(func() { analyzerCommits = old })
	analyzerCommits = func() (runjson.Commits, error) { return runjson.Commits{Analyzer: analyzer}, nil }
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "not approved") {
		t.Errorf("suite analyze = %d, stderr %q; want 1, not approved", rc, &stderr)
	}
}

// A robustness suite sums up each item's runs once all have a result.
func TestSuiteRobustnessSummary(t *testing.T) {
	old := readRobustnessRun
	t.Cleanup(func() { readRobustnessRun = old })
	fail := []runjson.Judgment{{Kind: "negative-audio", Result: "fail"}}
	runs := map[string]runjson.Run{
		"p1": {Outcome: &runjson.Outcome{Declared: "negative", Holds: true}},
		"p2": {Outcome: &runjson.Outcome{Declared: "void", DeclaredReasons: []runjson.Reason{"sample-tolerance/anchor-gap: 400 ms"}, Holds: true}},
		"p3": {Outcome: &runjson.Outcome{Declared: "negative", Holds: true}},
		"s1": {Outcome: &runjson.Outcome{Declared: "injection-invalid", DeclaredReasons: []runjson.Reason{"observation-requirement/nft-counter: 0"}, Holds: true}},
		"s3": {Outcome: &runjson.Outcome{Declared: "negative", NotCounted: []runjson.Reason{"execution/netem: the calibration did not hold"}}},
		"s4": {Outcome: &runjson.Outcome{Declared: "negative", Reasons: []runjson.Reason{"acceptance-limit/q-percent: 40%"}}, Judgments: fail},
		"s5": {Outcome: &runjson.Outcome{Declared: "negative", Reasons: []runjson.Reason{"derivation/declared-result: no negative-arrival judgment"}}},
	}
	readRobustnessRun = func(dir string) (runjson.Run, error) { return runs[filepath.Base(dir)], nil }
	dir := t.TempDir()
	s := suite.Suite{ID: "s", Environment: "g0b", Purpose: "robustness"}
	for _, id := range []string{"p1", "p2", "p3", "s1", "s2", "s3", "s4", "s5"} {
		v, decision := runjson.Variant("port-block"), "keep"
		if id[0] == 's' {
			v = "stop-relay"
		}
		if id == "s2" {
			decision = "rerun"
		}
		s.Runs = append(s.Runs, suite.Run{CaseID: "M20", Variant: v, RunID: runjson.RunID(id), Result: &suite.Result{Decision: decision}})
	}
	s.Runs = append(s.Runs, suite.Run{CaseID: "M20", Variant: "stop-relay"})
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := robustnessSummary(dir, &out); err != nil || out.Len() > 0 {
		t.Fatalf("summary of a suite with a run to capture: %q, %v", &out, err)
	}
	s.Runs = s.Runs[:len(s.Runs)-1]
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	want := `stress run: jitter over 70 ms, where a call invalid for its pre-injection placement is expected, not a failure
M20 port-block: the negative condition held in 2 of 3 runs
  negative 2, injection-invalid 0, void 1, FAIL 0, not counted 0, none of these 0
  p1 negative
  p2 void: ["sample-tolerance/anchor-gap: 400 ms"]
  p3 negative
M20 stop-relay: cannot be evaluated, the negative condition held in none of 4 runs
  negative 0, injection-invalid 1, void 0, FAIL 1, not counted 1, none of these 1
  FAIL in s4: look into these first
  s1 injection-invalid: ["observation-requirement/nft-counter: 0"]
  s3 not counted: ["execution/netem: the calibration did not hold"]
  s4 FAIL: ["acceptance-limit/q-percent: 40%"]
  s5 none of these: ["derivation/declared-result: no negative-arrival judgment"]
`
	for range 2 {
		out.Reset()
		err := robustnessSummary(dir, &out)
		b, rerr := os.ReadFile(filepath.Join(dir, robustnessFile))
		sums, _ := os.ReadFile(filepath.Join(dir, suite.SumsFile))
		if err != nil || rerr != nil || out.String() != want || string(b) != want || strings.Count(string(sums), robustnessFile) != 1 {
			t.Errorf("summary %v, %v:\n%s\nwant\n%s\nSHA256SUMS %s", err, rerr, &out, want, sums)
		}
	}
}

// suite analyze sums up a robustness suite once its runs have results.
func TestSuiteAnalyzeRobustness(t *testing.T) {
	oracleFile, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	oldAnalyze, oldRead := analyzeG0b, readRobustnessRun
	t.Cleanup(func() { analyzeG0b, readRobustnessRun = oldAnalyze, oldRead })
	why := "sample-tolerance/anchor-gap: 400 ms"
	analyzeG0b = func(string, oracle.Params) (baseline.RunResult, error) {
		return baseline.RunResult{Judgments: []judge.Judgment{{Kind: judge.NegativeAudio, Result: judge.Void, Reasons: []string{why}}}}, nil
	}
	readRobustnessRun = func(string) (runjson.Run, error) {
		return runjson.Run{Outcome: &runjson.Outcome{Declared: "void", DeclaredReasons: []runjson.Reason{runjson.Reason(why)}, Holds: true}}, nil
	}
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0b", "-purpose", "robustness", "-oracle", oracleFile, "-allow-unapproved"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new = %d, stderr %s", rc, &stderr)
	}
	dir := strings.TrimSpace(stdout.String())
	s, _ := suite.Load(dir)
	for i := range s.Runs {
		s.Runs[i].RunID = runjson.RunID(fmt.Sprintf("r%d", i))
		rd := filepath.Join(dir, string(s.Runs[i].RunID))
		if err := errors.Join(os.Mkdir(rd, 0o700), os.WriteFile(filepath.Join(rd, "checks.txt"), nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite analyze = %d, stderr %s", rc, &stderr)
	}
	if b, err := os.ReadFile(filepath.Join(dir, robustnessFile)); err != nil || strings.Count(string(b), "cannot be evaluated") != 2 || stdout.String() != string(b) {
		t.Errorf("robustness.txt %q, %v; stdout %q", b, err, &stdout)
	}
}
