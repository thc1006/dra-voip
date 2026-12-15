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

package labctl

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/suite"
)

// SuiteOptions are a G0b suite to run: its directory, which g0run suite
// new made, its oracle file, the g0run to run and the lab lock to pass on.
type SuiteOptions struct {
	Dir, Oracle, G0run string
	Lock               *os.File
}

// suiteRunID, suiteG0run and suiteRevert are seams for tests.
var suiteRunID, suiteG0run, suiteRevert = lab.NewRunID, runG0run, Revert

// RunSuite runs each run of the G0b suite in o.Dir on lab build buildID
// with g0run lab variant, under the lab lock, and analyzes it with g0run
// suite analyze, which adds the reruns the baseline's policy asks for.
// Before a run it reverts the lab to its base snapshot when the run
// starts an item's group, when the run before it was not kept, and when
// the lab is marked to revert, as after a stop of relay-1.
func RunSuite(ctx context.Context, e Env, buildID string, o SuiteOptions) error {
	s, err := suite.Load(o.Dir)
	if err != nil {
		return err
	}
	if s.Environment != "g0b" {
		return fmt.Errorf("suite %s is of %s, not g0b", s.ID, s.Environment)
	}
	sum, _, err := suite.OracleSHA256(o.Oracle, s.Environment, s.Unapproved)
	if err != nil {
		return err
	}
	if sum != s.OracleSHA256 {
		return fmt.Errorf("%s has sha256 %s, but the suite's oracle has %s", o.Oracle, sum, s.OracleSHA256)
	}
	analyze := func(ctx context.Context) error {
		code, err := suiteG0run(ctx, []string{o.G0run, "suite", "analyze", "-dir", o.Dir, "-oracle", o.Oracle}, nil)
		if err == nil && code != 0 {
			err = fmt.Errorf("g0run suite analyze exited %d", code)
		}
		return err
	}
	capture := func(ctx context.Context, dir string, r suite.Run) (runjson.RunID, error) {
		// Whether the run before counts decides the revert.
		if err := analyze(ctx); err != nil {
			return "", err
		}
		s, err := suite.Load(dir)
		if err != nil {
			return "", err
		}
		// The revert after the first did not mend the lab.
		if why := heldTwice(s.Runs); len(why) > 0 {
			return "", fmt.Errorf("the lab's pre-check held back two runs in a row, the last for %s; mend the lab, then run the suite again",
				strings.Join(why, "; "))
		}
		mark, err := ReadNeedsRevert(e.StateDir, buildID)
		if err != nil {
			return "", err
		}
		i := slices.IndexFunc(s.Runs, func(r suite.Run) bool { return r.RunID == "" })
		if i == 0 || mark != nil || !continues(s.Runs[i-1], r) {
			if err := suiteRevert(ctx, e, buildID, lab.SnapshotName); err != nil {
				return "", err
			}
		}
		id := suiteRunID()
		out := filepath.Join(dir, id)
		args := []string{o.G0run, "lab", "variant", "-case", r.CaseID, "-variant", string(r.Variant),
			"-purpose", string(s.Purpose), "-oracle", o.Oracle, "-state", e.StateDir, "-out", out, "-run-id", id, "-lock-fd", "3"}
		if n := s.Netem; n != nil {
			args = append(args, "-netem-delay-ms", fmt.Sprint(n.DelayMs), "-netem-jitter-ms", fmt.Sprint(n.JitterMs))
		}
		code, err := suiteG0run(ctx, args, []*os.File{o.Lock})
		if err != nil {
			return "", err
		}
		// A run whose checks failed still has a run.json to analyze.
		if _, err := os.Stat(filepath.Join(out, "run.json")); err != nil {
			return "", fmt.Errorf("g0run lab variant exited %d with no run.json: %w", code, err)
		}
		return runjson.RunID(id), nil
	}
	for {
		if err := suite.Capture(ctx, o.Dir, capture); err != nil {
			return err
		}
		if err := analyze(ctx); err != nil {
			return err
		}
		if s, err = suite.Load(o.Dir); err != nil {
			return err
		}
		if !slices.ContainsFunc(s.Runs, func(r suite.Run) bool { return r.RunID == "" }) {
			return nil
		}
	}
}

// heldTwice returns why the last of the captured runs was held back when
// it and the run before it were both held at the pre-check, the first
// gates of a G0b run.
func heldTwice(runs []suite.Run) []string {
	i := slices.IndexFunc(runs, func(r suite.Run) bool { return r.RunID == "" })
	if i < 0 {
		i = len(runs)
	}
	if i < 2 {
		return nil
	}
	held := func(r suite.Run) []string {
		var why []string
		for _, x := range r.Result.Reasons {
			_, rest, _ := strings.Cut(string(x), "/")
			if g, _, _ := strings.Cut(rest, ":"); slices.Contains(lab.GateNames[:4], g) {
				why = append(why, string(x))
			}
		}
		return why
	}
	if runs[i-2].Result == nil || runs[i-1].Result == nil || len(held(runs[i-2])) == 0 {
		return nil
	}
	return held(runs[i-1])
}

// continues reports whether r goes on from prev, the run before it,
// without a revert: prev is of r's item and was kept.
func continues(prev, r suite.Run) bool {
	return prev.CaseID == r.CaseID && prev.Variant == r.Variant && prev.Result != nil && prev.Result.Decision == "keep"
}
