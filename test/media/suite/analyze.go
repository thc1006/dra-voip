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
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Analyzer returns what the run in directory dir came to.
type Analyzer func(dir string) (baseline.RunResult, error)

// Result is what follows a run, as baseline.Next decided it.
type Result struct {
	Decision string                `json:"decision"`
	Category runjson.RerunCategory `json:"category,omitempty"`
	Reasons  []runjson.Reason      `json:"reasons,omitempty"`
	Why      string                `json:"why"`
}

var decisions = map[baseline.Decision]string{
	baseline.Keep:        "keep",
	baseline.Rerun:       "rerun",
	baseline.Uncounted:   "uncounted",
	baseline.OracleError: "oracle-error",
}

// Analyze analyzes each captured run of the suite in dir that has no
// result yet, records what follows it and lists its files in
// SHA256SUMS. A rerun is added to the end of the suite, for the next
// Capture. It saves suite.json after each run.
func Analyze(dir string, analyze Analyzer) error {
	s, err := Load(dir)
	if err != nil {
		return err
	}
	items := baseline.Items(s.Environment)
	for i := 0; i < len(s.Runs); i++ {
		r := s.Runs[i]
		if r.RunID == "" || r.Result != nil {
			continue
		}
		j := slices.IndexFunc(items, func(it baseline.Item) bool {
			return it.CaseID == r.CaseID && runjson.Variant(it.Variant) == r.Variant
		})
		if j < 0 {
			return fmt.Errorf("%s has no item %s %s", s.Environment, r.CaseID, r.Variant)
		}
		res, err := analyze(filepath.Join(dir, string(r.RunID)))
		if err != nil {
			return fmt.Errorf("%s: %w", r.RunID, err)
		}
		var done []runjson.RerunCategory
		for _, rr := range r.Reruns {
			done = append(done, rr.Category)
		}
		a := baseline.Next(items[j], res, done)
		s.Runs[i].Result = &Result{Decision: decisions[a.Decision], Category: a.Category, Why: a.Why}
		for _, reason := range a.Reasons {
			s.Runs[i].Result.Reasons = append(s.Runs[i].Result.Reasons, runjson.Reason(reason))
		}
		if a.Decision == baseline.Rerun {
			again := Run{CaseID: r.CaseID, Variant: r.Variant, Attempt: r.Attempt}
			again.Reruns = append(slices.Clone(r.Reruns), runjson.Rerun{RunID: r.RunID, Category: a.Category, Reasons: s.Runs[i].Result.Reasons})
			s.Runs = append(s.Runs, again)
		}
		if err := appendRunSums(dir, string(r.RunID)); err != nil {
			return err
		}
		if err := s.Save(dir); err != nil {
			return err
		}
	}
	return nil
}

// appendRunSums lists in SHA256SUMS every file of the run directory
// dir/run.
func appendRunSums(dir, run string) error {
	var names []string
	err := filepath.WalkDir(filepath.Join(dir, run), func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		n, err := filepath.Rel(dir, p)
		names = append(names, n)
		return err
	})
	if err != nil {
		return err
	}
	return AppendSums(dir, names...)
}
