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
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// pairAttempt is what audit-pairs knows of an attempt it has read, or of its
// rerun.
type pairAttempt struct {
	seed    uint64
	verdict runjson.VerdictValue
	rerun   bool
}

// auditPairs prints the tables of attempts and runs that docs/baselines/g3.md
// has for B01 and B02, from the evidence directories of the attempts.
func auditPairs(args []string, stdout, stderr io.Writer) int {
	i := slices.IndexFunc(cases, func(c g3.Case) bool {
		return len(args) > 1 && c.ID == args[0] && (c.ID == "B01" || c.ID == "B02")
	})
	if i < 0 {
		_, _ = fmt.Fprintln(stderr, "usage: run audit-pairs B01|B02 EVIDENCE...")
		return 2
	}
	c, evidence := cases[i].OnLab(), args[1:]
	seen, ids := map[string]pairAttempt{}, map[runjson.RunID]bool{}
	var attempts, runs string
	for _, dir := range evidence {
		if err := addAttempt(c, filepath.Join(dir, c.ID), seen, ids, &attempts, &runs, stderr); err != nil {
			_, _ = fmt.Fprintf(stderr, "%s: %v\n", dir, err)
			return 1
		}
	}
	if err := checkRuns(c, "", evidence); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "| Attempt | Seed | First variant | Summary SHA-256 | Verdict |\n|---|---|---|---|---|\n%s\n", attempts)
	_, _ = fmt.Fprintf(stdout, "| Attempt | Variant | Run ID | `run.json` SHA-256 | Verdict |\n|---|---|---|---|---|\n%s", runs)
	for _, a := range seen {
		if a.verdict != "PASS" {
			return 1
		}
	}
	return 0
}

// addAttempt audits the attempt of c in dir and adds its rows to attempts and
// runs. An attempt in seen may come again once, as its rerun, if it was INVALID.
// No run may be in ids, those of the attempts before.
func addAttempt(c g3.Case, dir string, seen map[string]pairAttempt, ids map[runjson.RunID]bool, attempts, runs *string, stderr io.Writer) error {
	var plan struct {
		Series, Attempt int
		Seed            runjson.Seed
	}
	if err := g2.ReadJSON(dir, "plan.json", &plan); err != nil {
		return err
	}
	sums, err := auditAttempt(c, plan.Series, plan.Attempt, "formal", dir, stderr)
	if err != nil {
		return err
	}
	s := sums[0]
	key := fmt.Sprintf("%d.%d", plan.Series, plan.Attempt)
	label := key
	first, rerun := seen[key]
	if rerun {
		if first.rerun {
			return fmt.Errorf("attempt %s was run again before, and only one rerun counts", key)
		}
		if first.verdict != "INVALID" || first.seed != plan.Seed.Value {
			return fmt.Errorf("attempt %s with seed %d was %s with seed %d before, so this is no rerun of it", key, plan.Seed.Value, first.verdict, first.seed)
		}
		label += ", rerun"
	}
	seen[key] = pairAttempt{plan.Seed.Value, s.Verdict, rerun}
	b, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("series-%d-attempt-%d.json", plan.Series, plan.Attempt)))
	if err != nil {
		return err
	}
	*attempts += fmt.Sprintf("| %s | %d | %s | `%x` | %s |\n", label, plan.Seed.Value, s.Variants[0].Variant, sha256.Sum256(b), s.Verdict)
	var errs []error
	for _, v := range s.Variants {
		for _, r := range v.Runs {
			if ids[r.RunID] {
				return fmt.Errorf("run %s is in the evidence twice", r.RunID)
			}
			ids[r.RunID] = true
			// An INVALID run may lack its evidence, and no pair has it.
			if r.Verdict != "INVALID" {
				errs = append(errs, g3.CheckExpansion(filepath.Join(dir, v.Variant)))
			}
			*runs += fmt.Sprintf("| %s | %s | `%s` | `%s` | %s |\n", label, v.Variant, r.RunID, r.SHA256, r.Verdict)
		}
	}
	return errors.Join(errs...)
}
