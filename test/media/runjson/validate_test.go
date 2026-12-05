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

package runjson

import (
	"strings"
	"testing"
	"time"
)

func mustValid(t *testing.T, r Run) {
	t.Helper()
	if err := r.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
}

// wantErr fails unless err has a line that starts with path and holds want.
func wantErr(t *testing.T, err error, path, want string) {
	t.Helper()
	if err != nil {
		for line := range strings.SplitSeq(err.Error(), "\n") {
			if strings.HasPrefix(line, path+": ") && strings.Contains(line, want) {
				return
			}
		}
	}
	t.Errorf("err = %v; want %s: ...%s...", err, path, want)
}

// change edits a fixture. The result must fail at path with want, or be
// valid if path is empty.
type change struct {
	name       string
	mod        func(r *Run)
	path, want string
}

func checkChanges(t *testing.T, base string, cases []change) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := fixture(t, base)
			tc.mod(&r)
			if tc.path == "" {
				mustValid(t, r)
			} else {
				wantErr(t, r.Validate(), tc.path, tc.want)
			}
		})
	}
}

func TestSchemaVersion(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"0", func(r *Run) { r.SchemaVersion = 0 }, "schemaVersion", "want 1"},
		{"99", func(r *Run) { r.SchemaVersion = 99 }, "schemaVersion", "want 1"},
	})
}

func TestRunIDFormat(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"start 22 s later", func(r *Run) { r.Start = r.Start.Add(22 * time.Second) }, "", ""},
		{"start 15 min later", func(r *Run) { r.Start, r.End = r.Start.Add(15*time.Minute), r.End.Add(15*time.Minute) }, "", ""},
		{"start 1 s earlier", func(r *Run) { r.Start = r.Start.Add(-time.Second) }, "runID", "later than the start"},
		{"ID 1 s later", func(r *Run) { r.RunID = "20261204T143001Z-1a2b" }, "runID", "later than the start"},
		{"upper", func(r *Run) { r.RunID = "20261204T143000Z-1A2B" }, "runID", "match"},
		{"no Z", func(r *Run) { r.RunID = "20261204T143000-1a2b" }, "runID", "match"},
		{"empty", func(r *Run) { r.RunID = "" }, "runID", "required"},
	})
}

func TestEnums(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"environment", func(r *Run) { r.Environment = "g0a" }, "environment", "not one of"},
		{"purpose", func(r *Run) { r.Purpose = "test" }, "purpose", "not one of"},
	})
}

func TestPurposeEnvironment(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"formal in G0a", func(r *Run) { r.Purpose = "formal" }, "environment", "G0"},
		{"robustness in G0a", func(r *Run) { r.Purpose = "robustness" }, "environment", "g0b"},
		{"baseline in kind", func(r *Run) { r.Purpose, r.Environment = "baseline", "kind" }, "purpose", "G0"},
		{"calibration in lab", func(r *Run) { r.Purpose, r.Environment = "calibration", "lab" }, "purpose", "G0"},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"robustness in G0b", func(r *Run) { r.Purpose = "robustness" }, "", ""},
	})
}

func TestAttempt(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"baseline 0", func(r *Run) { r.Purpose, r.Attempt = "baseline", 0 }, "attempt", "1 to 3"},
		{"baseline 4", func(r *Run) { r.Purpose, r.Attempt = "baseline", 4 }, "attempt", "1 to 3"},
		{"smoke 20", func(r *Run) { r.Attempt = 20 }, "", ""},
		{"smoke 0", func(r *Run) { r.Attempt = 0 }, "attempt", "at least 1"},
	})
}

func TestTimes(t *testing.T) {
	checkChanges(t, "g0a-smoke", []change{
		{"end before start", func(r *Run) { r.End = r.Start.Add(-time.Second) }, "end", "before start"},
		{"+08:00", func(r *Run) { r.Start = r.Start.In(time.FixedZone("", 8*3600)) }, "start", "UTC"},
		{"+00:00", func(r *Run) { r.Start = r.Start.In(time.FixedZone("", 0)) }, "start", "not +00:00"},
		{"zero", func(r *Run) { r.Start = time.Time{} }, "start", "required"},
	})
}
