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
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// pathVariants are the variants of cases of the G3 runner that g2path.sh
// runs, which the runner's own series lack.
var pathVariants = map[string]string{"M19": "dtls", "NG15": "dtls"}

// without says which variant a verdict of the runner's series of the case
// does not cover.
func without(caseID string) string {
	if v := pathVariants[caseID]; v != "" {
		return " without " + v + ", which audit-path reads"
	}
	return ""
}

// pathSeries is what the three runs of a formal series of g2path.sh share.
type pathSeries struct {
	caseID       string
	variant      runjson.Variant
	series       int
	plan, oracle runjson.SHA256
	commit       runjson.Commit
	images       string // the SHA-256 of g2path.sh's lists of each node's images
}

// auditPath prints the verdict of a formal series of g2path.sh, from the
// OUT directories of its attempts 1 to 3, which path judge -formal has
// judged, and the reasons of those that are not PASS. It writes nothing there.
func auditPath(args []string, stdout, stderr io.Writer) int {
	if len(args) != 3 {
		_, _ = fmt.Fprintln(stderr, "usage: run audit-path OUT1 OUT2 OUT3")
		return 2
	}
	var first pathSeries
	var verdicts []runjson.VerdictValue
	var why strings.Builder
	for n, dir := range args {
		r, s, err := auditPathRun(dir, n+1)
		if n == 0 {
			first = s
		}
		// An INVALID run whose call left no UAs names no oracle.
		s.oracle, first.oracle = cmp.Or(s.oracle, first.oracle), cmp.Or(first.oracle, s.oracle)
		if err == nil && s != first {
			err = fmt.Errorf("the run is of %+v, attempt 1 of %+v", s, first)
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "attempt %d in %s: %v\n", n+1, dir, err)
			return 1
		}
		verdicts = append(verdicts, r.Verdict.Value)
		if r.Verdict.Value != "PASS" {
			_, _ = fmt.Fprintf(&why, "  attempt %d: %s %q\n", n+1, r.Verdict.Value, r.Verdict.Reasons)
		}
	}
	v := ofThree(verdicts)
	_, _ = fmt.Fprintf(stdout, "%s series %d: %s %q\n%s", strings.TrimSpace(first.caseID+" "+string(first.variant)), first.series, v, verdicts, &why)
	if v != "PASS" {
		return 1
	}
	return 0
}

// auditPathRun reads the judged run of attempt n in dir and fails unless its
// files are as its run.json lists them.
func auditPathRun(dir string, n int) (runjson.Run, pathSeries, error) {
	call := filepath.Join(dir, "call")
	f, err := os.Open(filepath.Join(call, "run.json"))
	if err != nil {
		return runjson.Run{}, pathSeries{}, err
	}
	r, err := runjson.Decode(f)
	if err := errors.Join(err, f.Close()); err != nil {
		return r, pathSeries{}, err
	}
	s := pathSeries{caseID: r.CaseID, variant: r.Variant, series: r.Series, plan: r.PlanSHA256, oracle: r.OracleSHA256, commit: r.Commits.Test}
	if r.Role != "formal" || r.Attempt != n {
		return r, s, fmt.Errorf("the run is attempt %d of role %q, not formal attempt %d", r.Attempt, r.Role, n)
	}
	errs := g0a.CheckFiles(call, r.Files)
	if j := g2.StageJudgment(dir, r); r.Verdict.Value == "PASS" && j.Result != "holds" {
		errs = append(errs, fmt.Errorf("the run is PASS, but %s is %s: %q", j.ID, j.Result, j.Reasons))
	}
	var images []byte
	for _, node := range []string{"cp", "worker-a", "worker-b"} {
		b, err := os.ReadFile(filepath.Join(dir, "images-"+node+".txt"))
		errs, images = append(errs, err), append(images, b...)
	}
	s.images = fmt.Sprintf("%x", sha256.Sum256(images))
	return r, s, errors.Join(errs...)
}
