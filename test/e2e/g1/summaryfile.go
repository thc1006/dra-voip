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

package g1

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Check says why a cannot run as an attempt before its plan is written:
// what WriteSummary checks, but the plan's hash.
func (a Attempt) Check() error {
	a.PlanSHA256 = runjson.SHA256(strings.Repeat("0", 64))
	return a.check()
}

func (a Attempt) check() error {
	switch {
	case a.CaseID == "":
		return errors.New("attempt has no case")
	case a.Series < 1:
		return fmt.Errorf("series %d is not positive", a.Series)
	case a.Attempt < 1 || a.Attempt > 3:
		return fmt.Errorf("attempt %d is not 1 to 3", a.Attempt)
	case !sha256Hex.MatchString(string(a.PlanSHA256)):
		return fmt.Errorf("plan sha256 %q is not lowercase hex SHA-256", a.PlanSHA256)
	case len(a.Variants) == 0:
		return errors.New("attempt has no variants")
	case len(slices.Compact(slices.Sorted(slices.Values(a.Variants)))) != len(a.Variants):
		return errors.New("attempt lists a variant twice")
	case a.Purpose == "" || a.Environment == "":
		return errors.New("attempt has no purpose or environment")
	case a.Purpose == "formal" && a.Role != "formal":
		return fmt.Errorf("formal attempt has role %q, want formal", a.Role)
	}
	return nil
}

// Summarize composes the summary of attempt a from its run.json files,
// local paths in the evidence directory dir.
func Summarize(dir string, a Attempt, files []string) (Summary, error) {
	if err := a.check(); err != nil {
		return Summary{}, err
	}
	runs := make([]Run, 0, len(files))
	for _, f := range files {
		if !filepath.IsLocal(f) {
			return Summary{}, fmt.Errorf("%s is not a path inside %s", f, dir)
		}
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			return Summary{}, err
		}
		var r Run
		if err := json.Unmarshal(b, &r); err != nil {
			return Summary{}, fmt.Errorf("%s: %w", f, err)
		}
		r.File, r.SHA256 = f, runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(b)))
		runs = append(runs, r)
	}
	return Compose(a, runs), nil
}

// WriteSummary writes the summary of attempt a, as Summarize composes it,
// to series-<s>-attempt-<n>.json in dir. The summary is never rewritten;
// its hash is appended to dir/SHA256SUMS in the format of sha256sum.
func WriteSummary(dir string, a Attempt, files []string) (Summary, error) {
	s, err := Summarize(dir, a, files)
	if err != nil {
		return Summary{}, err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return Summary{}, err
	}
	b = append(b, '\n')
	name := fmt.Sprintf("series-%d-attempt-%d.json", a.Series, a.Attempt)
	if err := labctl.CreateFile(filepath.Join(dir, name), b); err != nil {
		return Summary{}, err
	}
	return s, AppendSum(dir, name, b)
}

// AppendSum appends the hash of b, which dir/name holds, to dir/SHA256SUMS
// in the format of sha256sum.
func AppendSum(dir, name string, b []byte) error {
	return appendFile(filepath.Join(dir, "SHA256SUMS"), fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(b), name))
}

// appendTimings appends a table of s's timings, a row per variant, to the
// Markdown file name.
func appendTimings(name string, s Summary) error {
	b := []byte("\n| Variant | Setup (s) | Run (s) | Judge (s) | Cleanup (s) |\n| --- | ---: | ---: | ---: | ---: |\n")
	for _, tm := range s.Timings {
		b = fmt.Appendf(b, "| %s | %.0f | %.0f | %.0f | %.0f |\n", path.Join(s.CaseID, tm.Variant),
			tm.SetupSeconds, tm.RunSeconds, tm.JudgeSeconds, tm.CleanupSeconds)
	}
	return appendFile(name, b)
}

// noteTimings appends s's timings to the step summary file name, if any.
// The job summary is a convenience: an error is logged, never a failure.
func noteTimings(logf func(format string, args ...any), name string, s Summary) {
	if name == "" {
		return
	}
	if err := appendTimings(name, s); err != nil {
		logf("timings not in the job summary: %v", err)
	}
}

func appendFile(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return errors.Join(err, f.Sync(), f.Close())
}
