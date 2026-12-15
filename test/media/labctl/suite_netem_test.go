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

package labctl

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/suite"
)

// TestRunSuiteNetem passes a suite's netem to g0run lab variant, and no
// netem flag for a suite that records none.
func TestRunSuiteNetem(t *testing.T) {
	oracleFile, err := filepath.Abs("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	sum, _, err := suite.OracleSHA256(oracleFile, "g0b", true)
	if err != nil {
		t.Fatal(err)
	}
	oldID, oldG0run, oldRevert := suiteRunID, suiteG0run, suiteRevert
	t.Cleanup(func() { suiteRunID, suiteG0run, suiteRevert = oldID, oldG0run, oldRevert })
	suiteRunID = func() string { return "run1" }
	suiteRevert = func(context.Context, Env, string, string) error { return nil }
	for _, tc := range []struct {
		name  string
		netem *lab.Netem
		want  []string
	}{
		{"the design's", nil, []string{"-lock-fd", "3"}},
		{"another", &lab.Netem{DelayMs: 60, JitterMs: 20}, []string{"-lock-fd", "3", "-netem-delay-ms", "60", "-netem-jitter-ms", "20"}},
	} {
		dir, state := t.TempDir(), t.TempDir()
		s := suite.Suite{ID: "s1", Environment: "g0b", Purpose: "robustness", OracleSHA256: sum, Unapproved: true, Netem: tc.netem,
			Runs: []suite.Run{{CaseID: "M20", Variant: "port-block", Attempt: 1}}}
		if err := s.Save(dir); err != nil {
			t.Fatal(err)
		}
		var got []string
		suiteG0run = func(_ context.Context, argv []string, _ []*os.File) (int, error) {
			if argv[1] == "suite" {
				return 0, nil
			}
			out := argv[slices.Index(argv, "-out")+1]
			got = argv[slices.Index(argv, "-lock-fd"):]
			if err := os.MkdirAll(out, 0o700); err != nil {
				return -1, err
			}
			return 0, os.WriteFile(filepath.Join(out, "run.json"), []byte("{}\n"), 0o600)
		}
		o := SuiteOptions{Dir: dir, Oracle: oracleFile, G0run: "g0run", Lock: os.Stdin}
		if err := RunSuite(t.Context(), Env{StateDir: state}, "lab-20261210T010000Z-abcd", o); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: g0run lab variant ends in %q, want %q", tc.name, got, tc.want)
		}
	}
}
