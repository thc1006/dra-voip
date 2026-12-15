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
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/suite"
)

// TestCheckT1ListsPairs lists t1File in SHA256SUMS once, and only after
// the suite's last run has its result: until then the pairs change.
func TestCheckT1ListsPairs(t *testing.T) {
	dir := t.TempDir()
	// Uncounted runs: the comparison is void and reads no run directory.
	left := &suite.Result{Decision: "uncounted", Why: "the lab was busy"}
	s := suite.Suite{ID: "s1", Environment: "g0a-podman", Runs: []suite.Run{
		{CaseID: "T1", Variant: "0ms", Attempt: 1, RunID: "r0", Result: left},
		{CaseID: "T1", Variant: "200ms", Attempt: 1, RunID: "r1"},
	}}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := checkT1(dir, oracle.Batch{}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if sums, err := os.ReadFile(filepath.Join(dir, suite.SumsFile)); err == nil {
		t.Errorf("r1 without a result: %s is %q, want none yet", suite.SumsFile, sums)
	}
	s.Runs[1].Result = left
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := checkT1(dir, oracle.Batch{}, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	pairs, err := os.ReadFile(filepath.Join(dir, t1File))
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%x  %s\n", sha256.Sum256(pairs), t1File)
	if sums, _ := os.ReadFile(filepath.Join(dir, suite.SumsFile)); string(sums) != want {
		t.Errorf("every run has its result: %s is %q, want %q", suite.SumsFile, sums, want)
	}
}
