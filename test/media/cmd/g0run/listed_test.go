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
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/suite"
)

// TestAnalyzeKeepsListedFile analyzes a complete suite whose t1-pairs.txt
// or robustness.txt SHA256SUMS lists with other text, as an earlier
// analyzer wrote it: the analysis fails and the file stays as listed.
func TestAnalyzeKeepsListedFile(t *testing.T) {
	left := &suite.Result{Decision: "uncounted", Why: "the lab was busy"}
	for _, tc := range []struct {
		name    string
		s       suite.Suite
		analyze func(dir string) error
	}{
		{t1File, suite.Suite{ID: "s1", Environment: "g0a-podman", Runs: []suite.Run{{CaseID: "T1", Variant: "0ms", RunID: "r0", Result: left}}},
			func(dir string) error { return checkT1(dir, oracle.Batch{}, io.Discard) }},
		{robustnessFile, suite.Suite{ID: "s2", Environment: "g0b", Purpose: "robustness"},
			func(dir string) error { return robustnessSummary(dir, &bytes.Buffer{}) }},
	} {
		dir := t.TempDir()
		if err := tc.s.Save(dir); err != nil {
			t.Fatal(err)
		}
		old := []byte("an earlier analysis\n")
		if err := suite.WriteSum(dir, tc.name, old); err != nil {
			t.Fatal(err)
		}
		sums, _ := os.ReadFile(filepath.Join(dir, suite.SumsFile))
		err := tc.analyze(dir)
		if err == nil || !strings.Contains(err.Error(), tc.name+" would have sha256") {
			t.Errorf("%s: analysis = %v, want the hash it would have", tc.name, err)
		}
		got, _ := os.ReadFile(filepath.Join(dir, tc.name))
		after, _ := os.ReadFile(filepath.Join(dir, suite.SumsFile))
		if !bytes.Equal(got, old) || !bytes.Equal(after, sums) {
			t.Errorf("%s: the file is %q and %s %q; want %q and %q", tc.name, got, suite.SumsFile, after, old, sums)
		}
	}
}
