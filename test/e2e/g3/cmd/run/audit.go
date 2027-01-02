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
	"strings"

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
		sums, err := auditAttempt(c, *series, n+1, "formal", filepath.Join(evidence, c.ID), stderr)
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
	if err := checkRuns(c, "", fs.Args()[1:]); err != nil {
		_, _ = fmt.Fprintf(stderr, "%s series %d: %v\n", c.ID, *series, err)
		return 1
	}
	code := 0
	for _, id := range ids {
		v := ofThree(verdicts[id])
		if v != "PASS" {
			code = 1
		}
		_, _ = fmt.Fprintf(stdout, "%s series %d%s: %s %q\n", id, *series, without(id), v, verdicts[id])
	}
	return code
}

// coreCases are the cases in docs/lab.md's table of core cases to name.
var coreCases = []string{"K05", "K06", "F06", "M18", "NG02", "NG03", "NG07", "NG08", "D03", "D12", "D14", "F02", "F03", "X03",
	"M05", "M10", "M11", "M12", "M13", "M14", "M16", "M17", "NG05", "NG11", "NG13", "D08", "D13"}

// auditCheck prints the verdicts of a check on the lab that ran all
// variants of a case, or of one of each core case, from its evidence
// directory: as auditSeries, but for one attempt at the commit given.
func auditCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("audit-check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	commit := fs.String("commit", "", "the full SHA of the commit that the runs have to be of")
	series := fs.Int("series", 1, "the series of the check")
	attempt := fs.Int("attempt", 1, "the attempt of the check")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ids := []string{fs.Arg(0)}
	if fs.Arg(0) == "core" {
		ids = coreCases
	}
	i := slices.IndexFunc(cases, func(c g3.Case) bool { return c.ID == ids[0] && c.LabDriver != "" })
	if i < 0 || fs.NArg() != 2 || *commit == "" {
		_, _ = fmt.Fprintln(stderr, "usage: run audit-check -commit=SHA [-series=S -attempt=N] CASE|core EVIDENCE")
		return 2
	}
	code := 0
	for _, id := range ids {
		c := cases[slices.IndexFunc(cases, func(c g3.Case) bool { return c.ID == id })].OnLab()
		sums, err := auditAttempt(c, *series, *attempt, "check", filepath.Join(fs.Arg(1), id), stderr)
		if err == nil {
			err = checkRuns(c, runjson.Commit(*commit), fs.Args()[1:])
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "%s: %v\n", id, err)
			code = 1
			continue
		}
		for _, s := range sums {
			_, _ = fmt.Fprintf(stdout, "%s series %d attempt %d%s: %s %q\n", s.CaseID, s.Series, s.Attempt, without(s.CaseID), s.Verdict, s.Reasons)
			code = max(code, status(s, nil))
		}
	}
	return code
}

// allOK matches what labctl check prints when no check fails.
var allOK = regexp.MustCompile(`^(ok .*\n)+$`)

// sumLine is the line for b in name that g1.AppendSum writes.
func sumLine(name string, b []byte) []byte {
	return fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(b), name)
}

// labAtEnd fails unless, after the attempt in dir, labctl revert printed
// nothing and labctl check found no failure. It returns the line of
// end-check.txt that SHA256SUMS has if both exited with 0.
func labAtEnd(dir string) ([]byte, error) {
	revert, err := os.ReadFile(filepath.Join(dir, "end-revert.txt"))
	if err == nil && len(revert) > 0 {
		err = fmt.Errorf("end-revert.txt is not empty, but %q", revert)
	}
	check, cerr := os.ReadFile(filepath.Join(dir, "end-check.txt"))
	if cerr == nil && !allOK.Match(check) {
		cerr = errors.New("end-check.txt has a check that is not ok")
	}
	return sumLine("end-check.txt", check), errors.Join(err, cerr)
}

// auditAttempt composes the summaries of attempt n of c in dir again, c's
// first. Each has to be the one that is there, the files that the runs
// list have to be as they were, and labAtEnd has to pass.
func auditAttempt(c g3.Case, series, n int, purpose runjson.Purpose, dir string, stderr io.Writer) ([]g1.Summary, error) {
	a, err := newAttempt(c, nil, series, n, purpose, "lab")
	if err != nil {
		return nil, err
	}
	check, err := labAtEnd(dir)
	if err != nil {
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
		if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return f.ID == "driver-log" && f.Path == "driver.log" }) {
			errs = append(errs, fmt.Errorf("%s lists no driver.log as its driver-log", vdir))
		}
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
		s, err := auditSummary(a, dirs[i], check, stderr)
		check = nil // only the first has it
		sums, errs = append(sums, s), append(errs, err)
	}
	return sums, errors.Join(errs...)
}

// sameRun says whether a and b are one run, judged for two cases: all but
// the case, its judge's observations and the verdict is the same.
func sameRun(a, b g1.VariantRun) bool {
	judged := func(o g1.Observation) bool { return !strings.HasPrefix(o.Kind, "g3-") }
	a.Observations = slices.DeleteFunc(slices.Clone(a.Observations), judged)
	b.Observations = slices.DeleteFunc(slices.Clone(b.Observations), judged)
	a.CaseID, a.Verdict = b.CaseID, b.Verdict
	return reflect.DeepEqual(a, b)
}

// auditSummary composes a's summary again from the runs in dir, each of
// which has to have the judgment in its verdict.json, and the verdict
// that follows from its observations. SHA256SUMS has to have the line of the
// summary and then check. If the summary has no format, check may be missing
// and an image may have no ID, and stderr gets a note.
func auditSummary(a g1.Attempt, dir string, check []byte, stderr io.Writer) (g1.Summary, error) {
	var files []string
	var noID []string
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
		for _, i := range run.Build.Images {
			if i.ID == "" && run.Verdict.Value != "INVALID" {
				noID = append(noID, fmt.Sprintf("%s in %s", i.Name, vdir))
			}
		}
		files = append(files, filepath.Join(v, "run.json"))
	}
	s, err := g1.Summarize(dir, a, files)
	if err != nil {
		return s, err
	}
	name := fmt.Sprintf("series-%d-attempt-%d.json", a.Series, a.Attempt)
	got, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return s, err
	}
	var stored struct{ Format int }
	if err := json.Unmarshal(got, &stored); err != nil {
		return s, fmt.Errorf("%s in %s: %w", name, dir, err)
	}
	if stored.Format == 0 {
		s.Format = 0
	}
	if len(noID) > 0 {
		if s.Format != 0 {
			return s, fmt.Errorf("without an ID: %s", strings.Join(noID, ", "))
		}
		_, _ = fmt.Fprintf(stderr, "note: without an ID: %s\n", strings.Join(noID, ", "))
	}
	bare := s
	if s.Format == 0 {
		bare.Missing = nil
	}
	want, err := json.MarshalIndent(s, "", "  ")
	wantBare, berr := json.MarshalIndent(bare, "", "  ")
	if err := errors.Join(err, berr); err != nil {
		return s, err
	}
	// Without a format it may lack the missing list, which does not change
	// the verdict.
	if !bytes.Equal(got, append(want, '\n')) && !bytes.Equal(got, append(wantBare, '\n')) {
		return s, fmt.Errorf("%s in %s is not the summary of its runs, which are %s %q", name, dir, s.Verdict, s.Reasons)
	}
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if s.Format == 0 && check != nil && bytes.Equal(sums, sumLine(name, got)) {
		_, _ = fmt.Fprintf(stderr, "note: SHA256SUMS in %s has no line of end-check.txt, so a cut end-check.txt is not noticed\n", dir)
		return s, nil
	}
	if err == nil && !bytes.Equal(sums, append(sumLine(name, got), check...)) {
		err = fmt.Errorf("SHA256SUMS in %s is not %q", dir, append(sumLine(name, got), check...))
	}
	return s, err
}

// checkRuns fails unless all runs of c in the evidence are of commit, or of
// the first run's when it is empty, each has a run ID of its own, and each
// variant had the same images in every attempt. Two variants may differ in
// their images, and a run that is INVALID for c and for each case in Also may
// lack some.
func checkRuns(c g3.Case, commit runjson.Commit, evidence []string) error {
	seen := map[runjson.RunID]string{}
	images := map[string][]string{} // by variant, in its first run that is valid for a case
	for _, dir := range evidence {
		for _, v := range c.Variants {
			var r struct {
				RunID   runjson.RunID
				Commits runjson.Commits
				Build   struct{ Images []runjson.Image }
				Verdict runjson.Verdict
			}
			vdir := filepath.Join(dir, c.ID, v.Name)
			if err := g2.ReadJSON(vdir, "run.json", &r); err != nil {
				return err
			}
			if commit == "" {
				commit = r.Commits.Test
			}
			if commit == "" || r.Commits.Test != commit {
				return fmt.Errorf("%s is of commit %q, not %q", vdir, r.Commits.Test, commit)
			}
			if first, ok := seen[r.RunID]; ok {
				return fmt.Errorf("%s and %s both have the run ID %q", first, vdir, r.RunID)
			}
			seen[r.RunID] = vdir
			valid := r.Verdict.Value != "INVALID"
			for _, x := range v.Also {
				var other struct{ Verdict runjson.Verdict }
				if err := g2.ReadJSON(filepath.Join(dir, c.ID, "also", x, v.Name), "run.json", &other); err != nil {
					return err
				}
				valid = valid || other.Verdict.Value != "INVALID"
			}
			if !valid {
				continue
			}
			var ids []string
			for _, i := range r.Build.Images {
				ids = append(ids, fmt.Sprintf("%s %s %s", i.Name, i.Ref, i.ID))
			}
			if len(ids) == 0 {
				return fmt.Errorf("%s lists no image", vdir)
			}
			slices.Sort(ids)
			if _, ok := images[v.Name]; !ok {
				images[v.Name] = ids
			}
			if !slices.Equal(ids, images[v.Name]) {
				return fmt.Errorf("%s has the images %q, the first valid run %q", vdir, ids, images[v.Name])
			}
		}
	}
	return nil
}

// ofThree is a case's verdict from those of its three attempts, as
// docs/acceptance.md gives it. Only g2path.sh leaves a BLOCKED one.
func ofThree(v []runjson.VerdictValue) runjson.VerdictValue {
	switch {
	case slices.Contains(v, "INVALID"):
		return "INVALID"
	case slices.Contains(v, "BLOCKED"):
		return "BLOCKED"
	case v[0] == v[1] && v[1] == v[2]:
		return v[0]
	}
	return "FLAKY"
}
