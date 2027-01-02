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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// auditSeries prints the verdicts of a formal series on the lab, from the
// evidence directories of its attempts 1 to 3: those of the case named and
// of each case in Also. It writes nothing there.
func auditSeries(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("audit-series", flag.ContinueOnError)
	fs.SetOutput(stderr)
	series := fs.Int("series", 1, "the series of three attempts")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	i := slices.IndexFunc(cases, func(c g3.Case) bool { return c.ID == fs.Arg(0) && c.LabDriver != "" })
	// B01 and B02 are judged from pairs of runs.
	if i < 0 || fs.NArg() != 4 || fs.Arg(0) == "B01" || fs.Arg(0) == "B02" {
		_, _ = fmt.Fprintln(stderr, "usage: run audit-series [-series=S] CASE EVIDENCE1 EVIDENCE2 EVIDENCE3")
		return 2
	}
	c := cases[i].OnLab()
	var ids []string
	verdicts := map[string][]runjson.VerdictValue{}
	for n, evidence := range fs.Args()[1:] {
		sums, err := auditAttempt(c, *series, n+1, filepath.Join(evidence, c.ID))
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "%s series %d attempt %d: %v\n", c.ID, *series, n+1, err)
			return 1
		}
		for _, s := range sums {
			if n == 0 {
				ids = append(ids, s.CaseID)
			}
			verdicts[s.CaseID] = append(verdicts[s.CaseID], s.Verdict)
		}
	}
	if err := oneCommit(c, fs.Args()[1:]); err != nil {
		_, _ = fmt.Fprintf(stderr, "%s series %d: %v\n", c.ID, *series, err)
		return 1
	}
	code := 0
	for _, id := range ids {
		v := ofThree(verdicts[id])
		if v != "PASS" {
			code = 1
		}
		_, _ = fmt.Fprintf(stdout, "%s series %d: %s %q\n", id, *series, v, verdicts[id])
	}
	return code
}

// allOK matches what labctl check prints when no check fails.
var allOK = regexp.MustCompile(`^(ok .*\n)+$`)

// labAtEnd fails unless, after the attempt in dir, labctl revert printed
// nothing and labctl check found no failure.
func labAtEnd(dir string) error {
	revert, err := os.ReadFile(filepath.Join(dir, "end-revert.txt"))
	if err == nil && len(revert) > 0 {
		err = fmt.Errorf("end-revert.txt is not empty, but %q", revert)
	}
	check, cerr := os.ReadFile(filepath.Join(dir, "end-check.txt"))
	if cerr == nil && !allOK.Match(check) {
		cerr = errors.New("end-check.txt has a check that is not ok")
	}
	return errors.Join(err, cerr)
}

// auditAttempt composes the summaries of attempt n of c in dir again, c's
// first. Each has to be the one that is there, the files that the runs
// list have to be as they were, and labAtEnd has to pass.
func auditAttempt(c g3.Case, series, n int, dir string) ([]g1.Summary, error) {
	a, err := newAttempt(c, nil, series, n, "formal", "lab")
	if err != nil {
		return nil, err
	}
	if err := labAtEnd(dir); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "plan.json"))
	if err != nil {
		return nil, err
	}
	var plan struct {
		CaseID          string
		Series, Attempt int
		Seed            runjson.Seed
		Variants        []string
	}
	if err := json.Unmarshal(b, &plan); err != nil {
		return nil, fmt.Errorf("plan.json: %w", err)
	}
	a.PlanSHA256 = runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(b)))
	a.Variants = g1.Order(a.Variants, plan.Seed.Value)
	if plan.CaseID != c.ID || plan.Series != series || plan.Attempt != n || !slices.Equal(plan.Variants, a.Variants) {
		return nil, fmt.Errorf("plan.json in %s is not the plan of this attempt", dir)
	}
	var errs []error
	attempts, dirs := []g1.Attempt{a}, []string{dir}
	for _, name := range a.Variants {
		// A run judged for a case in Also has the files of this one.
		var r g1.VariantRun
		vdir := filepath.Join(dir, name)
		errs = append(errs, g2.ReadJSON(vdir, "run.json", &r))
		errs = append(errs, g3.ChangedFiles(vdir, r.Files))
		if r.Seed == nil || r.Seed.Value != plan.Seed.Value {
			errs = append(errs, fmt.Errorf("%s has another seed than plan.json", vdir))
		}
		v := c.Variants[slices.IndexFunc(c.Variants, func(v g3.Variant) bool { return v.Name == name })]
		for _, x := range v.Also {
			var other g1.VariantRun
			xdir := filepath.Join(dir, "also", x, name)
			errs = append(errs, g2.ReadJSON(xdir, "run.json", &other))
			if !sameRun(r, other) {
				errs = append(errs, fmt.Errorf("%s has another run than %s", xdir, vdir))
			}
			i := slices.IndexFunc(attempts, func(a g1.Attempt) bool { return a.CaseID == x })
			if i < 0 {
				i = len(attempts)
				ax := a
				ax.CaseID, ax.Variants = x, nil
				attempts, dirs = append(attempts, ax), append(dirs, filepath.Join(dir, "also", x))
			}
			attempts[i].Variants = append(attempts[i].Variants, name)
		}
	}
	var sums []g1.Summary
	for i, a := range attempts {
		s, err := auditSummary(a, dirs[i])
		sums, errs = append(sums, s), append(errs, err)
	}
	return sums, errors.Join(errs...)
}

// sameRun says whether a and b are one run, judged for two cases: all but
// the case and its judgment is the same.
func sameRun(a, b g1.VariantRun) bool {
	a.CaseID, a.Observations, a.Verdict = b.CaseID, b.Observations, b.Verdict
	return reflect.DeepEqual(a, b)
}

// auditSummary composes a's summary again from the runs in dir, each of
// which has to have the judgment in its verdict.json, and the verdict
// that follows from its observations.
func auditSummary(a g1.Attempt, dir string) (g1.Summary, error) {
	var files []string
	for _, v := range a.Variants {
		var run g1.VariantRun
		var judged struct {
			Case         string
			Observations []g1.Observation
			Verdict      *runjson.Verdict
		}
		vdir := filepath.Join(dir, v)
		if err := errors.Join(g2.ReadJSON(vdir, "run.json", &run), g2.ReadJSON(vdir, "verdict.json", &judged)); err != nil {
			return g1.Summary{}, err
		}
		if judged.Case != a.CaseID || !reflect.DeepEqual(judged.Observations, run.Observations) || !reflect.DeepEqual(judged.Verdict, run.Verdict) {
			return g1.Summary{}, fmt.Errorf("%s: verdict.json has another case, observation or verdict than run.json", vdir)
		}
		if run.Judge(); !reflect.DeepEqual(judged.Verdict, run.Verdict) {
			return g1.Summary{}, fmt.Errorf("%s: the verdict does not follow from the observations", vdir)
		}
		files = append(files, filepath.Join(v, "run.json"))
	}
	s, err := g1.Summarize(dir, a, files)
	if err != nil {
		return s, err
	}
	want, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return s, err
	}
	name := fmt.Sprintf("series-%d-attempt-%d.json", a.Series, a.Attempt)
	got, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return s, err
	}
	if !bytes.Equal(got, append(want, '\n')) {
		return s, fmt.Errorf("%s in %s is not the summary of its runs, which are %s %q", name, dir, s.Verdict, s.Reasons)
	}
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err == nil && !bytes.Equal(sums, fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(got), name)) {
		err = fmt.Errorf("SHA256SUMS in %s is not the one line of %s", dir, name)
	}
	return s, err
}

// oneCommit fails unless all runs of c in the evidence are of one commit.
func oneCommit(c g3.Case, evidence []string) error {
	var commit runjson.Commit
	for _, dir := range evidence {
		for _, v := range c.Variants {
			var r struct{ Commits runjson.Commits }
			vdir := filepath.Join(dir, c.ID, v.Name)
			if err := g2.ReadJSON(vdir, "run.json", &r); err != nil {
				return err
			}
			if commit == "" {
				commit = r.Commits.Test
			}
			if commit == "" || r.Commits.Test != commit {
				return fmt.Errorf("%s is of commit %q, the first run of %q", vdir, r.Commits.Test, commit)
			}
		}
	}
	return nil
}

// ofThree is a case's verdict from those of its three attempts, as
// docs/acceptance.md gives it. The runner leaves no BLOCKED one.
func ofThree(v []runjson.VerdictValue) runjson.VerdictValue {
	switch {
	case slices.Contains(v, "INVALID"):
		return "INVALID"
	case v[0] == v[1] && v[1] == v[2]:
		return v[0]
	}
	return "FLAKY"
}
