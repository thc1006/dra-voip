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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/suite"
)

func TestRunSuite(t *testing.T) {
	oracleFile, err := filepath.Abs("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	sum, _, err := suite.OracleSHA256(oracleFile, "g0b", true)
	if err != nil {
		t.Fatal(err)
	}
	dir, state, build := t.TempDir(), t.TempDir(), "lab-20261210T010000Z-abcd"
	if err := os.MkdirAll(buildDir(state, build), 0o700); err != nil {
		t.Fatal(err)
	}
	s := suite.Suite{ID: "s1", Environment: "g0b", Purpose: "check", OracleSHA256: sum, Unapproved: true}
	for _, item := range []suite.Run{{CaseID: "selftest", Variant: "1"}, {CaseID: "T6", Variant: "kill"}} {
		for a := 1; a <= 3; a++ {
			item.Attempt = a
			s.Runs = append(s.Runs, item)
		}
	}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	var events []string
	n := 0
	oldID, oldG0run, oldRevert := suiteRunID, suiteG0run, suiteRevert
	t.Cleanup(func() { suiteRunID, suiteG0run, suiteRevert = oldID, oldG0run, oldRevert })
	suiteRunID = func() string { n++; return fmt.Sprint("run", n) }
	suiteRevert = func(_ context.Context, _ Env, b, _ string) error {
		events = append(events, "revert")
		return removeNeedsRevert(state, b)
	}
	// g0run analyzes every run as kept but T6 kill's second, which it runs
	// again; selftest 1's second marks the lab to revert.
	suiteG0run = func(_ context.Context, argv []string, extra []*os.File) (int, error) {
		s, err := suite.Load(dir)
		if err != nil {
			return -1, err
		}
		if argv[1] == "suite" {
			for i, r := range s.Runs {
				if r.RunID == "" || r.Result != nil {
					continue
				}
				s.Runs[i].Result = &suite.Result{Decision: "keep"}
				if r.CaseID == "T6" && r.Attempt == 2 && r.Reruns == nil {
					s.Runs[i].Result.Decision = "rerun"
					s.Runs = append(s.Runs, suite.Run{CaseID: r.CaseID, Variant: r.Variant, Attempt: 2, Reruns: []runjson.Rerun{{RunID: r.RunID}}})
				}
			}
			return 0, s.Save(dir)
		}
		r := s.Runs[slices.IndexFunc(s.Runs, func(r suite.Run) bool { return r.RunID == "" })]
		events = append(events, fmt.Sprintf("%s %s %d", r.CaseID, r.Variant, r.Attempt))
		out := argv[slices.Index(argv, "-out")+1]
		if r.CaseID == "selftest" && r.Attempt == 2 {
			if err := MarkNeedsRevert(state, build, NeedsRevert{Schema: schema, RunID: "x", Reason: "relay-1 stopped"}); err != nil {
				return -1, err
			}
		}
		if len(extra) != 1 || argv[len(argv)-1] != "3" {
			t.Errorf("g0run %q with %d extra files, want the lock on fd 3", argv, len(extra))
		}
		if err := os.MkdirAll(out, 0o700); err != nil {
			return -1, err
		}
		return 1, os.WriteFile(filepath.Join(out, "run.json"), []byte("{}\n"), 0o600)
	}
	e := Env{StateDir: state}
	if err := RunSuite(t.Context(), e, build, SuiteOptions{Dir: dir, Oracle: oracleFile, G0run: "g0run", Lock: os.Stdin}); err != nil {
		t.Fatal(err)
	}
	want := []string{"revert", "selftest 1 1", "selftest 1 2", "revert", "selftest 1 3", "revert", "T6 kill 1", "T6 kill 2",
		"revert", "T6 kill 3", "T6 kill 2"}
	if !slices.Equal(events, want) {
		t.Errorf("events %q, want %q", events, want)
	}
	s, _ = suite.Load(dir)
	if len(s.Runs) != 7 || slices.ContainsFunc(s.Runs, func(r suite.Run) bool { return r.RunID == "" || r.Result == nil }) {
		t.Errorf("runs %+v, want seven captured and analyzed", s.Runs)
	}
	if code, _, stderr := mainRun("suite", "-state", state, "-dir", dir); code != 2 {
		t.Errorf("suite without -oracle: exit %d, %s; want 2", code, stderr)
	}
	s.OracleSHA256 = runjson.SHA256(strings.Repeat("0", 64))
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := RunSuite(t.Context(), e, build, SuiteOptions{Dir: dir, Oracle: oracleFile}); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Errorf("RunSuite with another oracle than the suite's = %v, want a sha256 error", err)
	}
	s.Environment = "g0a-podman"
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := RunSuite(t.Context(), e, build, SuiteOptions{Dir: dir, Oracle: oracleFile}); err == nil {
		t.Error("RunSuite of a G0a suite = nil, want an error")
	}
}

// TestRunSuiteHeldTwice stops a suite whose lab's pre-check holds back a
// run again after the revert that followed the first.
func TestRunSuiteHeldTwice(t *testing.T) {
	oracleFile, err := filepath.Abs("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	sum, _, err := suite.OracleSHA256(oracleFile, "g0b", true)
	if err != nil {
		t.Fatal(err)
	}
	const (
		left = "precondition/clean-start: cp: pod/relay-1 is left; delete it with kubectl delete -n dravoip-g0b pod/relay-1"
		half = "precondition/lab-snapshot-state: a snapshot or revert of build b is half done; finish it with labctl"
		mons = "observation-requirement/monitor-ready: ua-1: ssh: timeout"
	)
	for _, tc := range []struct {
		name string
		// why holds back each run in turn; a run with "" is kept.
		why          []runjson.Reason
		events, stop string
	}{
		{"held twice", []runjson.Reason{left, half, ""}, "revert run revert run", half},
		{"kept then held", []runjson.Reason{"", left, ""}, "revert run run revert run", ""},
		{"held then monitors", []runjson.Reason{left, mons, ""}, "revert run revert run revert run", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, state, build := t.TempDir(), t.TempDir(), "lab-20261210T010000Z-abcd"
			s := suite.Suite{ID: "s1", Environment: "g0b", Purpose: "check", OracleSHA256: sum, Unapproved: true}
			for a := range tc.why {
				s.Runs = append(s.Runs, suite.Run{CaseID: "selftest", Variant: "1", Attempt: a + 1})
			}
			if err := errors.Join(os.MkdirAll(buildDir(state, build), 0o700), s.Save(dir)); err != nil {
				t.Fatal(err)
			}
			var events []string
			n := 0
			oldID, oldG0run, oldRevert := suiteRunID, suiteG0run, suiteRevert
			t.Cleanup(func() { suiteRunID, suiteG0run, suiteRevert = oldID, oldG0run, oldRevert })
			suiteRunID = func() string { n++; return fmt.Sprint("run", n) }
			suiteRevert = func(context.Context, Env, string, string) error {
				events = append(events, "revert")
				return nil
			}
			suiteG0run = func(_ context.Context, argv []string, _ []*os.File) (int, error) {
				s, err := suite.Load(dir)
				if err != nil {
					return -1, err
				}
				if argv[1] == "suite" {
					for i, r := range s.Runs {
						switch {
						case r.RunID == "" || r.Result != nil:
						case tc.why[i] == "":
							s.Runs[i].Result = &suite.Result{Decision: "keep"}
						default:
							s.Runs[i].Result = &suite.Result{Decision: "uncounted", Reasons: tc.why[i : i+1]}
						}
					}
					return 0, s.Save(dir)
				}
				events = append(events, "run")
				out := argv[slices.Index(argv, "-out")+1]
				if err := os.MkdirAll(out, 0o700); err != nil {
					return -1, err
				}
				return 1, os.WriteFile(filepath.Join(out, "run.json"), []byte("{}\n"), 0o600)
			}
			err := RunSuite(t.Context(), Env{StateDir: state}, build, SuiteOptions{Dir: dir, Oracle: oracleFile, G0run: "g0run", Lock: os.Stdin})
			switch {
			case tc.stop == "" && err != nil:
				t.Errorf("RunSuite = %v, want nil", err)
			case tc.stop != "" && (err == nil || !strings.Contains(err.Error(), "held back two runs in a row, the last for "+tc.stop+";")):
				t.Errorf("RunSuite = %v, want it stopped for %s", err, tc.stop)
			}
			if got := strings.Join(events, " "); got != tc.events {
				t.Errorf("events %q, want %q", got, tc.events)
			}
		})
	}
}

// TestHeldTwiceNoResult checks that heldTwice stops no suite at a run
// that g0run left without a result.
func TestHeldTwiceNoResult(t *testing.T) {
	held := suite.Run{RunID: "run1", Result: &suite.Result{Reasons: []runjson.Reason{"precondition/clean-start: cp: pod/relay-1 is left"}}}
	for _, tc := range []struct {
		name string
		runs []suite.Run
	}{
		{"the earlier run", []suite.Run{{RunID: "run0"}, held}},
		{"the last run", []suite.Run{held, {RunID: "run2"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if why := heldTwice(tc.runs); why != nil {
				t.Errorf("heldTwice() = %q, want nil", why)
			}
		})
	}
}
