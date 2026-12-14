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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// captured saves a suite whose runs of M01 have the run IDs ids, each
// with a run.json.
func captured(t *testing.T, ids ...runjson.RunID) string {
	t.Helper()
	dir := t.TempDir()
	s := Suite{ID: "s1", Environment: "g0a-podman", Purpose: "baseline"}
	for i, id := range ids {
		s.Runs = append(s.Runs, Run{CaseID: "M01", Attempt: i + 1, RunID: id})
		if id != "" {
			writeFile(t, dir, string(id)+"/run.json", string(id))
		}
	}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

// m01Kinds are the kinds a G0a M01 run is judged on.
var m01Kinds = []judge.Kind{judge.SDP, judge.Packets, judge.RTCP, judge.RecordingLength, judge.WAVAnchors,
	judge.Pass, judge.OwnFrequency, judge.Crosstalk, judge.NoTranscoding}

// m01Run holds a judgment of each of m01Kinds, all holding but void.
func m01Run(void *judge.Judgment) baseline.RunResult {
	var r baseline.RunResult
	for _, k := range m01Kinds {
		j := judge.Judgment{Kind: k, Result: judge.Holds}
		if void != nil && void.Kind == k {
			j = *void
		}
		r.Judgments = append(r.Judgments, j)
	}
	return r
}

func void(string) (baseline.RunResult, error) {
	why := judge.ToleranceRecordingLength.Reason("short")
	return m01Run(&judge.Judgment{Kind: judge.RecordingLength, Result: judge.Void, Reasons: []string{why}}), nil
}

func TestAnalyzeKeepsAHoldingRun(t *testing.T) {
	dir := captured(t, "r1", "")
	holds := func(string) (baseline.RunResult, error) { return m01Run(nil), nil }
	if err := Analyze(dir, holds); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(dir)
	if len(s.Runs) != 2 || s.Runs[0].Result == nil || s.Runs[0].Result.Decision != "keep" || s.Runs[1].Result != nil {
		t.Fatalf("runs = %+v, want r1 kept and the second not analyzed", s.Runs)
	}
	sums, _ := os.ReadFile(filepath.Join(dir, SumsFile))
	if !strings.HasSuffix(string(sums), "  r1/run.json\n") || strings.Count(string(sums), "\n") != 1 {
		t.Errorf("SHA256SUMS = %q, want r1/run.json only", sums)
	}
}

func TestAnalyzeAddsARerunOnce(t *testing.T) {
	dir := captured(t, "r1")
	if err := Analyze(dir, void); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(dir)
	if len(s.Runs) != 2 || s.Runs[0].Result.Decision != "rerun" {
		t.Fatalf("runs = %+v, want r1 run again", s.Runs)
	}
	again := s.Runs[1]
	if again.RunID != "" || again.Attempt != 1 || len(again.Reruns) != 1 || again.Reruns[0].RunID != "r1" || again.Reruns[0].Category != "void-or-invalid" {
		t.Fatalf("rerun = %+v, want attempt 1 replacing r1 as void-or-invalid", again)
	}
	s.Runs[1].RunID = "r2"
	writeFile(t, dir, "r2/run.json", "r2")
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := Analyze(dir, void); err != nil {
		t.Fatal(err)
	}
	s, _ = Load(dir)
	if len(s.Runs) != 2 || s.Runs[1].Result.Decision != "uncounted" {
		t.Errorf("runs = %+v, want r2 uncounted and no third run", s.Runs)
	}
}

func TestAnalyzeRunsOncePerRun(t *testing.T) {
	dir := captured(t, "r1")
	n := 0
	count := func(d string) (baseline.RunResult, error) {
		n++
		return void(d)
	}
	for range 2 {
		if err := Analyze(dir, count); err != nil {
			t.Fatal(err)
		}
	}
	if n != 1 {
		t.Errorf("the analyzer ran %d times on r1, want 1", n)
	}
}

// TestMeasure records what the measurer returns of each captured run,
// with the run it is given, and lists the run's files.
func TestMeasure(t *testing.T) {
	dir := captured(t, "r1", "")
	var seen []string
	left := Result{Decision: "keep", Reasons: []runjson.Reason{"precondition/host-state: differs"}, Why: "left out"}
	err := Measure(dir, func(run string, r Run) (Result, error) {
		seen = append(seen, filepath.Base(run)+" "+r.CaseID)
		return left, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := Load(dir)
	if len(seen) != 1 || seen[0] != "r1 M01" || s.Runs[0].Result == nil || s.Runs[0].Result.Why != "left out" || len(s.Runs) != 2 || s.Runs[1].Result != nil {
		t.Fatalf("measured %q, runs %+v; want r1 alone, recorded as left out", seen, s.Runs)
	}
	if sums, _ := os.ReadFile(filepath.Join(dir, SumsFile)); !strings.HasSuffix(string(sums), "  r1/run.json\n") {
		t.Errorf("SHA256SUMS = %q, want r1/run.json", sums)
	}
}

// A robustness run's void is its result, but a run held back by a netem
// calibration that did not hold runs again, once, as for any cause in the
// environment.
func TestAnalyzeRobustness(t *testing.T) {
	dir := t.TempDir()
	s := Suite{ID: "s1", Environment: "g0b", Purpose: "robustness"}
	for i, id := range []runjson.RunID{"r1", "r2"} {
		s.Runs = append(s.Runs, Run{CaseID: "M20", Variant: "port-block", Attempt: i + 1, RunID: id})
		writeFile(t, dir, string(id)+"/run.json", string(id))
	}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	err := Analyze(dir, func(run string) (baseline.RunResult, error) {
		if filepath.Base(run) == "r2" {
			return baseline.RunResult{NotCounted: []string{"precondition/netem: lm-ua-2 10.77.0.22:4000: 249 of 250 datagrams seen on both taps"}}, nil
		}
		return baseline.RunResult{Judgments: []judge.Judgment{{Kind: judge.NegativeArrival, Result: judge.Holds},
			{Kind: judge.NegativeAudio, Result: judge.Void, Reasons: []string{judge.ToleranceAnchorGap.Reason("400 ms")}}}}, nil
	})
	s, _ = Load(dir)
	if err != nil || len(s.Runs) != 3 || s.Runs[0].Result.Decision != "keep" || s.Runs[1].Result.Decision != "rerun" || s.Runs[1].Result.Category != "environment" {
		t.Fatalf("runs = %+v, %v; want r1 kept and r2 run again for its environment", s.Runs, err)
	}
	// The rerun's void, which baseline.Next leaves out after a rerun, is
	// kept too.
	s.Runs[2].RunID = "r3"
	writeFile(t, dir, "r3/run.json", "r3")
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	err = Analyze(dir, func(string) (baseline.RunResult, error) {
		var r baseline.RunResult
		for _, k := range []judge.Kind{judge.SDP, judge.Packets, judge.RTCP, judge.RecordingLength, judge.WAVAnchors,
			judge.NegativeArrival, judge.SenderEvidence, judge.NoTranscoding} {
			r.Judgments = append(r.Judgments, judge.Judgment{Kind: k, Result: judge.Holds})
		}
		r.Judgments = append(r.Judgments, judge.Judgment{Kind: judge.NegativeAudio, Result: judge.Void, Reasons: []string{judge.ToleranceAnchorGap.Reason("400 ms")}})
		return r, nil
	})
	if s, _ = Load(dir); err != nil || len(s.Runs) != 3 || s.Runs[2].Result.Decision != "keep" {
		t.Errorf("runs = %+v, %v; want r3, the rerun, kept", s.Runs, err)
	}
}
