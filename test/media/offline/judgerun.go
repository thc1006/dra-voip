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

package offline

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Unhold writes to dir's run.json that the run r of it, which held or
// passed, has not been judged: a judgment that ends in an error must not
// leave the result of an earlier one.
func Unhold(dir string, r runjson.Run) error {
	why := []runjson.Reason{runjson.Reason(judge.ExecutionNotJudged.Reason("the run was to be judged again"))}
	switch {
	case r.Outcome != nil && r.Outcome.Holds:
		o := *r.Outcome
		// The judgments stay, and so do their reasons, which run.json needs.
		o.Holds, o.Reasons, o.NotCounted = false, slices.Concat(why, o.Reasons), why
		r.Outcome = &o
	case r.Verdict != nil && r.Verdict.Value == "PASS":
		r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: why}
	default:
		return nil
	}
	return g0a.WriteRunJSON(dir, r)
}

// JudgeRun judges the baseline run in dir with analyze, given the run's
// item, and writes to its run.json the judgments, the analysis file and
// the outcome. amend, if set, gives the outcome in place of the
// analyzer's and may change the run's record. After an error the run does
// not hold. A run that did not start is not judged.
func JudgeRun(dir string, analyze func(baseline.Item) (Result, error), amend func(*runjson.Run, Result) (runjson.Outcome, error)) (baseline.RunResult, error) {
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		return baseline.RunResult{}, err
	}
	r, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		return baseline.RunResult{}, err
	}
	it, ok := baseline.Find(r.Environment, r.CaseID, string(r.Variant))
	switch {
	case r.Outcome == nil || !ok:
		return baseline.RunResult{}, fmt.Errorf("run %s is not of a baseline item of %s", r.RunID, r.Environment)
	case len(r.NotStarted) > 0:
		return baseline.RunResult{NotCounted: reasonStrings(r.Outcome.NotCounted)}, nil
	}
	if err := Unhold(dir, r); err != nil {
		return baseline.RunResult{}, err
	}
	res, err := analyze(it)
	if err != nil {
		return baseline.RunResult{}, err
	}
	r.Judgments = nil
	for _, j := range res.Seen.Judgments {
		r.Judgments = append(r.Judgments, g0a.Judgment(j))
	}
	// The outcome reads which windows the judgments lie in.
	runjson.SetWindows(&r)
	out := res.Outcome
	if amend != nil {
		if out, err = amend(&r, res); err != nil {
			return baseline.RunResult{}, err
		}
	}
	r.Outcome = &out
	sum, n, err := g0a.HashFile(filepath.Join(dir, analysis.File))
	if err != nil {
		return baseline.RunResult{}, err
	}
	r.Files = append(slices.DeleteFunc(r.Files, func(f runjson.File) bool { return f.ID == "analysis" }),
		runjson.File{ID: "analysis", Kind: "analysis", Path: analysis.File, SHA256: runjson.SHA256(sum), Bytes: n})
	if err := g0a.WriteRunJSON(dir, r); err != nil {
		return baseline.RunResult{}, err
	}
	return baseline.RunResult{Judgments: res.Seen.Judgments, NotCounted: reasonStrings(out.NotCounted), Mix: res.Seen.Mix,
		PauseMissed: res.Seen.PauseMissed(it)}, nil
}

// reasonStrings returns rs as strings.
func reasonStrings(rs []runjson.Reason) []string {
	var out []string
	for _, r := range rs {
		out = append(out, string(r))
	}
	return out
}
