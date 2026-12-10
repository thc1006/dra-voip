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
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func newSuite(t *testing.T, items int) string {
	t.Helper()
	dir := t.TempDir()
	s := Suite{ID: "s1", Environment: "g0a-podman", Purpose: "baseline", Runs: Plan(baseline.Items("g0a-podman")[:items], 1, 7)}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runIDs(t *testing.T, dir string) []runjson.RunID {
	t.Helper()
	s, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	var ids []runjson.RunID
	for _, r := range s.Runs {
		ids = append(ids, r.RunID)
	}
	return ids
}

func TestCaptureGoesOnAfterAPause(t *testing.T) {
	dir := newSuite(t, 3)
	n := 0
	failSecond := func(ctx context.Context, _ string, r Run) (runjson.RunID, error) {
		if n++; n == 2 {
			return "", errors.New("host state changed")
		}
		return runjson.RunID(fmt.Sprint("run", n)), nil
	}
	if err := Capture(t.Context(), dir, failSecond); err == nil {
		t.Fatal("Capture with a failed run = nil, want its error")
	}
	if got, want := runIDs(t, dir), []runjson.RunID{"run1", "", ""}; !slices.Equal(got, want) {
		t.Fatalf("after the pause, run IDs = %q, want %q", got, want)
	}
	if err := Capture(t.Context(), dir, failSecond); err != nil {
		t.Fatal(err)
	}
	if got, want := runIDs(t, dir), []runjson.RunID{"run1", "run3", "run4"}; !slices.Equal(got, want) {
		t.Errorf("after the second Capture, run IDs = %q, want %q", got, want)
	}
}

func TestCaptureStopsOnCancel(t *testing.T) {
	dir := newSuite(t, 2)
	ctx, cancel := context.WithCancel(t.Context())
	cancelFirst := func(context.Context, string, Run) (runjson.RunID, error) {
		cancel()
		return "run1", nil
	}
	if err := Capture(ctx, dir, cancelFirst); !errors.Is(err, context.Canceled) {
		t.Errorf("Capture after a cancel = %v, want %v", err, context.Canceled)
	}
	if got, want := runIDs(t, dir), []runjson.RunID{"run1", ""}; !slices.Equal(got, want) {
		t.Errorf("run IDs = %q, want %q", got, want)
	}
}

func TestCaptureReadsAnalysisBetweenRuns(t *testing.T) {
	dir := newSuite(t, 2)
	n := 0
	analyzeFirst := func(context.Context, string, Run) (runjson.RunID, error) {
		// The second run analyzes the first and adds its rerun.
		if n++; n == 2 {
			s, err := Load(dir)
			if err != nil {
				return "", err
			}
			s.Runs[0].Result = &Result{Decision: "rerun"}
			s.Runs = append(s.Runs, Run{CaseID: s.Runs[0].CaseID, Variant: s.Runs[0].Variant, Attempt: 1})
			if err := s.Save(dir); err != nil {
				return "", err
			}
		}
		return runjson.RunID(fmt.Sprint("run", n)), nil
	}
	if err := Capture(t.Context(), dir, analyzeFirst); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(dir)
	if got, want := runIDs(t, dir), []runjson.RunID{"run1", "run2", "run3"}; !slices.Equal(got, want) || s.Runs[0].Result == nil {
		t.Errorf("run IDs = %q, first result %+v; want %q and the first run's result kept", got, s.Runs[0].Result, want)
	}
}

func TestCaptureNoRunID(t *testing.T) {
	dir := newSuite(t, 1)
	n := 0
	noID := func(context.Context, string, Run) (runjson.RunID, error) {
		if n++; n > 1 {
			return "", errors.New("captured again")
		}
		return "", nil
	}
	if err := Capture(t.Context(), dir, noID); err == nil || !strings.Contains(err.Error(), "no run ID") {
		t.Errorf("Capture with a capturer that gives no run ID = %v, want a no run ID error", err)
	}
}
