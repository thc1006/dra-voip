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

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestJudge(t *testing.T) {
	file, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	_, sum, err := oracle.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	dir := g0aRunDir(t)
	r := readRun(t, dir)
	r.OracleSHA256 = runjson.SHA256(sum)
	if err := g0a.WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	old := analyzeOffline
	t.Cleanup(func() { analyzeOffline = old })
	holds := true
	analyzeOffline = func(in offline.Input) (offline.Result, error) {
		o := runjson.Outcome{Declared: "negative", Holds: holds}
		if !holds {
			o.Reasons = []runjson.Reason{"content/negative-audio: the peer's tone"}
		}
		return offline.Result{Outcome: o}, analysis.Write(in.Dir, analysis.Analysis{})
	}
	for _, tc := range []struct {
		name  string
		args  []string
		holds bool
		rc    int
		out   string
	}{
		{"holds", []string{"-dir", dir, "-oracle", file}, true, 0, "M20 port-block: holds true"},
		{"fails", []string{"-dir", dir, "-oracle", file}, false, 1, "M20 port-block: holds false"},
		{"other oracle", []string{"-dir", dir, "-oracle", "../../oracle-v1.json"}, true, 1, "but run.json names " + sum},
		{"no dir", []string{"-oracle", file}, true, 2, judgeUsage},
	} {
		holds = tc.holds
		var stdout, stderr bytes.Buffer
		rc := run(append([]string{"judge"}, tc.args...), &stdout, &stderr)
		if rc != tc.rc || !strings.Contains(stdout.String()+stderr.String(), tc.out) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want %d and %q", tc.name, rc, stdout.String(), stderr.String(), tc.rc, tc.out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, analysis.File)); err != nil {
		t.Error(err)
	}
}

// A G0b run, such as a lab variant's check run, is judged by g0b.Analyze.
func TestJudgeG0b(t *testing.T) {
	file, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	_, sum, err := oracle.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../../runjson/testdata/g0b-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "run.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	r := readRun(t, dir)
	r.OracleSHA256 = runjson.SHA256(sum)
	if err := g0a.WriteRunJSON(dir, r); err != nil {
		t.Fatal(err)
	}
	oldG0a, oldG0b := analyzeOffline, analyzeG0b
	t.Cleanup(func() { analyzeOffline, analyzeG0b = oldG0a, oldG0b })
	analyzeOffline = func(offline.Input) (offline.Result, error) {
		t.Error("judged a G0b run as a G0a run")
		return offline.Result{}, nil
	}
	analyzeG0b = func(run string, _ oracle.Params) (baseline.RunResult, error) {
		r := readRun(t, run)
		r.Outcome = &runjson.Outcome{Declared: "negative", Reasons: []runjson.Reason{"content/negative-audio: the peer's tone"}}
		return baseline.RunResult{}, g0a.WriteRunJSON(run, r)
	}
	var stdout, stderr bytes.Buffer
	rc := run([]string{"judge", "-dir", dir, "-oracle", file}, &stdout, &stderr)
	if want := "M20 stop-relay: holds false"; rc != 1 || !strings.Contains(stdout.String(), want) {
		t.Errorf("exit %d, stdout %q, stderr %q; want 1 and %q", rc, stdout.String(), stderr.String(), want)
	}
}
