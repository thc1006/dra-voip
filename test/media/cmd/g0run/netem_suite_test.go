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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/suite"
)

// TestSuiteNewNetem records in suite.json a netem that is not the
// design's, and refuses one no run can measure under.
func TestSuiteNewNetem(t *testing.T) {
	oracleFile, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		name  string
		flags []string
		rc    int
		want  *lab.Netem
	}{
		{"the design's", nil, 0, nil},
		{"the design's, given", []string{"-netem-delay-ms", "150", "-netem-jitter-ms", "140"}, 0, nil},
		{"another", []string{"-netem-delay-ms", "60", "-netem-jitter-ms", "20"}, 0, &lab.Netem{DelayMs: 60, JitterMs: 20}},
		{"a delay alone", []string{"-netem-delay-ms", "200"}, 0, &lab.Netem{DelayMs: 200, JitterMs: 140}},
		{"jitter over the delay", []string{"-netem-delay-ms", "100"}, 2, nil},
		{"too long", []string{"-netem-delay-ms", "400", "-netem-jitter-ms", "101"}, 2, nil},
		{"a baseline suite", []string{"-purpose", "baseline", "-netem-delay-ms", "60", "-netem-jitter-ms", "20"}, 2, nil},
	} {
		args := append([]string{"suite", "new", "-env", "g0b", "-oracle", oracleFile, "-allow-unapproved", "-purpose", "robustness"}, tc.flags...)
		var stdout, stderr bytes.Buffer
		if rc := run(args, &stdout, &stderr); rc != tc.rc {
			t.Errorf("%s: suite new = %d, stderr %q; want %d", tc.name, rc, &stderr, tc.rc)
			continue
		}
		if tc.rc != 0 {
			continue
		}
		dir := strings.TrimSpace(stdout.String())
		s, err := suite.Load(dir)
		raw, _ := os.ReadFile(filepath.Join(dir, suite.File))
		switch {
		case err != nil || len(s.Runs) != 6:
			t.Errorf("%s: suite %+v, %v; want six runs", tc.name, s, err)
		case tc.want == nil && strings.Contains(string(raw), "netem"):
			t.Errorf("%s: suite.json names a netem:\n%s", tc.name, raw)
		case tc.want != nil && (s.Netem == nil || *s.Netem != *tc.want):
			t.Errorf("%s: suite.json has netem %+v, want %+v", tc.name, s.Netem, *tc.want)
		}
	}
}

// TestCheckNetem stops the analysis of a run that was put under another
// netem than its suite's.
func TestCheckNetem(t *testing.T) {
	run := filepath.Join(t.TempDir(), "r1")
	if err := checkNetem(run, suite.Suite{}); err != nil {
		t.Errorf("a run without a calibration record: %v, want nil", err)
	}
	if err := os.MkdirAll(filepath.Join(run, "lab", "netem"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, "lab", "netem", "calibration.json"), []byte(`{"delayMs":60,"jitterMs":20}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkNetem(run, suite.Suite{Netem: &lab.Netem{DelayMs: 60, JitterMs: 20}}); err != nil {
		t.Errorf("a run under its suite's netem: %v, want nil", err)
	}
	want := "run r1 ran under netem {DelayMs:60 JitterMs:20}, but the suite's is {DelayMs:150 JitterMs:140}"
	if err := checkNetem(run, suite.Suite{}); err == nil || err.Error() != want {
		t.Errorf("a run under 60 and 20 ms in a suite of the design's netem: %v, want %q", err, want)
	}
}

// TestRobustnessSummaryNetem names a netem that is not the design's in
// the first line of robustness.txt, and marks a stress run, over 70 ms of
// jitter, after it.
func TestRobustnessSummaryNetem(t *testing.T) {
	const stress = "stress run: jitter over 70 ms, where a call invalid for its pre-injection placement is expected, not a failure\n"
	for _, tc := range []struct {
		nm   *lab.Netem
		want string
	}{
		{&lab.Netem{DelayMs: 60, JitterMs: 20}, "netem delay 60 ms, jitter 20 ms: not the design's series of 150 and 140 ms\n"},
		{&lab.Netem{DelayMs: 150, JitterMs: 70}, "netem delay 150 ms, jitter 70 ms: not the design's series of 150 and 140 ms\n"},
		{&lab.Netem{DelayMs: 150, JitterMs: 71}, "netem delay 150 ms, jitter 71 ms: not the design's series of 150 and 140 ms\n" + stress},
		{&lab.Netem{DelayMs: 150, JitterMs: 99}, "netem delay 150 ms, jitter 99 ms: not the design's series of 150 and 140 ms\n" + stress},
		{&lab.Netem{DelayMs: 150, JitterMs: 100}, "netem delay 150 ms, jitter 100 ms: not the design's series of 150 and 140 ms\n" + stress},
		{nil, stress},
	} {
		dir := t.TempDir()
		s := suite.Suite{ID: "s", Environment: "g0b", Purpose: "robustness", Netem: tc.nm}
		if err := s.Save(dir); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := robustnessSummary(dir, &out); err != nil || out.String() != tc.want {
			t.Errorf("%+v: robustnessSummary = %q, %v; want %q", tc.nm, &out, err, tc.want)
		}
	}
}

// TestSuiteAnalyzeNetem stops suite analyze at a run whose calibration
// records another netem than the suite's, before the run is judged.
func TestSuiteAnalyzeNetem(t *testing.T) {
	oracleFile, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	old := analyzeG0b
	t.Cleanup(func() { analyzeG0b = old })
	analyzeG0b = func(run string, _ oracle.Params) (baseline.RunResult, error) {
		t.Errorf("run %s was judged", run)
		return baseline.RunResult{}, nil
	}
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0b", "-purpose", "robustness", "-oracle", oracleFile, "-allow-unapproved"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new = %d, stderr %s", rc, &stderr)
	}
	dir := strings.TrimSpace(stdout.String())
	s, _ := suite.Load(dir)
	s.Runs[0].RunID = "r1"
	rec := filepath.Join(dir, "r1", "lab", "netem")
	if err := os.MkdirAll(rec, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rec, "calibration.json"), []byte(`{"delayMs":100,"jitterMs":40}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	want := "r1 ran under netem {DelayMs:100 JitterMs:40}, but the suite's is {DelayMs:150 JitterMs:140}"
	if rc := run([]string{"suite", "analyze", "-dir", dir, "-oracle", oracleFile}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), want) {
		t.Errorf("suite analyze = %d, stderr %q; want 1 and %q", rc, &stderr, want)
	}
}
