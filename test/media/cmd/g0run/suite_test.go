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
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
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
	if err != nil || !s.Unapproved || s.Seed != 7 || len(s.Runs) != 84 {
		t.Fatalf("suite.json = %+v, %v; want unapproved, seed 7, 84 runs", s, err)
	}
	s.Runs[0].RunID = "r1"
	if err := os.Mkdir(filepath.Join(dir, "r1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"suite", "analyze", "-dir", dir}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite analyze = %d, stderr %s", rc, &stderr)
	}
	s, _ = suite.Load(dir)
	res := s.Runs[0].Result
	if res == nil || res.Decision != "uncounted" || len(res.Reasons) != 1 || judge.KeyOf(string(res.Reasons[0])) != judge.ExecutionNotJudged {
		t.Errorf("r1's result = %+v, want uncounted as not judged", res)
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
		{"suite", "new", "-env", "g0b", "-purpose", "calibration", "-oracle", oracleFile, "-out-root", "out"},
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

// newScratchSuite makes a suite of the unapproved test oracle under
// scratch and returns its directory and the oracle's path.
func newScratchSuite(t *testing.T) (dir, oracleFile string) {
	t.Helper()
	oracleFile, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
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
	if err != nil || s.Purpose != "check" || s.Environment != "g0b" {
		t.Fatalf("suite.json = %+v, %v; want a g0b check", s, err)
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
	if rc := run([]string{"suite", "new", "-env", "g0b", "-oracle", oracleFile, "-allow-unapproved", "-only", "M01"}, &stdout, &stderr); rc != 2 {
		t.Errorf("suite new -env g0b -only M01 = %d, want 2: G0b runs M01 apart", rc)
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
	if rc := run([]string{"suite", "analyze", "-dir", dir}, &stdout, &stderr); rc != 1 {
		t.Errorf("suite analyze of a g0b suite without -oracle = %d, want 1", rc)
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
	if s.Purpose != "calibration" || !maps.Equal(count, want) {
		t.Fatalf("suite %s of runs %v, want calibration of %v", s.Purpose, count, want)
	}

	old, oldCal := runVariant, calibrateRun
	t.Cleanup(func() { runVariant, calibrateRun = old, oldCal })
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
	calibrateRun = func(in offline.Input, first *calib.HostState) (calib.Run, calib.HostState, error) {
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
