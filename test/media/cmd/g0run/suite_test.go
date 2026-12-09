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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/suite"
)

func TestSuiteNewThenAnalyze(t *testing.T) {
	oracleFile, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0a-podman", "-oracle", oracleFile, "-allow-unapproved", "-seed", "7"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite new = %d, stderr %s", rc, &stderr)
	}
	dir := strings.TrimSpace(stdout.String())
	if filepath.Dir(dir) != suite.Scratch {
		t.Fatalf("suite new printed %q, want a directory under %s", dir, suite.Scratch)
	}
	s, err := suite.Load(dir)
	if err != nil || !s.Unapproved || s.Seed != 7 || len(s.Runs) != 84 {
		t.Fatalf("suite.json = %+v, %v; want unapproved, seed 7, 84 runs", s, err)
	}
	s.Runs[0].RunID = "r1"
	if err := os.Mkdir(filepath.Join(dir, "r1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(dir); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"suite", "analyze", "-dir", dir}, &stdout, &stderr); rc != 0 {
		t.Fatalf("suite analyze = %d, stderr %s", rc, &stderr)
	}
	s, _ = suite.Load(dir)
	res := s.Runs[0].Result
	if res == nil || res.Decision != "uncounted" || len(res.Reasons) != 1 || judge.KeyOf(string(res.Reasons[0])) != judge.ExecutionNotJudged {
		t.Errorf("r1's result = %+v, want uncounted as not judged", res)
	}
}

func TestSuiteNewRefusesUnapproved(t *testing.T) {
	oracleFile, err := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	for _, args := range [][]string{
		{"suite", "new", "-env", "g0a-podman", "-oracle", oracleFile},
		{"suite", "new", "-env", "g0a-podman", "-oracle", oracleFile, "-out-root", "out", "-allow-unapproved"},
		{"suite", "new", "-env", "g0b", "-oracle", oracleFile, "-out-root", "out"},
	} {
		var stdout, stderr bytes.Buffer
		if rc := run(args, &stdout, &stderr); rc != 2 {
			t.Errorf("%q = %d, want 2", args, rc)
		}
	}
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"suite", "new", "-env", "g0a-podman", "-oracle", oracleFile, "-out-root", "out"}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "not approved") {
		t.Errorf("suite new of an unapproved oracle = %d, stderr %q; want 1, not approved", rc, &stderr)
	}
	if _, err := os.Stat("out"); err == nil {
		t.Errorf("the refused suite new made out")
	}
}
