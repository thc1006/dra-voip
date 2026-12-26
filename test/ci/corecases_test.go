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

package ci

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The release stops before its first build unless every core case is PASS;
// a candidate only lists the others.
func TestReleaseCoreCases(t *testing.T) {
	const name = "Check the core acceptance cases"
	wf := load(t, "release.yml")
	j := wf.Jobs["release"]
	run := step(t, j, name)
	var names []string
	for _, s := range j.Steps {
		names = append(names, s.Name)
		if s.Name == name && (s.If != "" || s.ContinueOnError || s.Shell != "") {
			t.Errorf("step %q: if %q, continue-on-error %v, shell %q, want none of them", name, s.If, s.ContinueOnError, s.Shell)
		}
	}
	// This shell has pipefail, without which tee hides the script's status.
	if s, js := wf.Defaults.Run.Shell, j.Defaults.Run.Shell; s != "bash" || js != "" {
		t.Errorf("release.yml: default shell %q, of the job %q, want bash and none", s, js)
	}
	if slices.Index(names, name) > slices.Index(names, "Build the binaries and their SBOMs") {
		t.Errorf("the core cases are checked after the first build: %q", names)
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile("../../docs/acceptance.md")
	if err != nil {
		t.Fatal(err)
	}

	const (
		head   = "| Case | Stage | Core | Verdict |\n|---|---|---|---|\n"
		k01    = "| [K01](cases/g1.md#k01) | G1 | Yes | PASS |\n"
		f01    = "| F01 | G3 | No | PENDING |\n"
		failed = "| M01 | G2 | Yes | FAIL |\n"
		x04    = "| X04 | G3 | No (safety checks) | PENDING |\n"
	)
	tests := []struct {
		name, tag, table string
		pass             bool
		want             string // in the output
	}{
		{"all PASS", "v0.1.0", head + k01 + f01, true, "0 of 1 are not PASS"},
		{"FAIL", "v0.1.0", head + k01 + failed, false, "| M01 | FAIL |"},
		{"BLOCKED", "v0.1.0", head + k01 + "| M02 | G2 | Yes | BLOCKED (environment) |\n", false, "| M02 | BLOCKED (environment) |"},
		{"no verdict", "v0.1.0", head + k01 + "| M02 | G2 | Yes | |\n", false, "| M02 |  |"},
		{"more than PASS", "v0.1.0", head + k01 + "| M02 | G2 | Yes | PASS (old) |\n", false, "| M02 | PASS (old) |"},
		{"beta with a FAIL", "v0.1.0-beta.1", head + k01 + failed, false, "| M01 | FAIL |"},
		{"rc.1x with a FAIL", "v0.1.0-rc.1x", head + k01 + failed, false, "| M01 | FAIL |"},
		{"candidate with a FAIL", "v0.1.0-rc.1", head + k01 + failed, true, "| M01 | FAIL |"},
		{"safety checks", "v0.1.0", head + k01 + x04, true, "- X04: PENDING"},
		{"unknown Core", "v0.1.0-rc.1", head + k01 + "| M03 | G2 | yes | PASS |\n", false, `case M03 has "yes"`},
		{"renamed column", "v0.1.0-rc.1", strings.Replace(head, "Core", "Required", 1) + k01, false, "lacks the column"},
		{"renamed column in a first table", "v0.1.0", strings.Replace(head, "Case", "ID", 1) + failed + "\n" + head + k01, false, "lacks the column"},
		{"no Verdict", "v0.1.0-rc.1", strings.Replace(head, "Verdict", "Result", 1) + k01, false, "lacks the column"},
		{"two renamed columns in a first table", "v0.1.0", "| ID | Stage | Required | Verdict |\n|---|---|---|---|\n" + failed + "\n" + head + k01, false, "lacks the column"},
		{"lower case in a first table", "v0.1.0", strings.ToLower(head) + failed + "\n" + head + k01, false, "lacks the column"},
		{"column twice", "v0.1.0", "| Case | Core | Verdict | Verdict |\n|---|---|---|---|\n| M01 | Yes | FAIL | PASS |\n", false, "the column Verdict twice"},
		{"case twice", "v0.1.0", head + k01 + "| K01 | G1 | Yes | PASS |\n", false, "case K01 has two rows"},
		{"second table without a first |", "v0.1.0", head + k01 + "\nCase | Core | Verdict\n---|---|---\nM01 | Yes | FAIL\n", false, "does not start with one"},
		{"case in another table", "v0.1.0", "| Verdict | Meaning |\n|---|---|\n| M01 | FAIL |\n\n" + head + k01, false, "in the case table: 1, rows that start with a case number: 2"},
		{"case in an HTML table", "v0.1.0", head + k01 + "\n<table><tr><td>M01</td><td>FAIL</td></tr></table>\n", false, "an HTML table"},
		{"case in an HTML table in capitals", "v0.1.0", head + k01 + "\n<TABLE><TR><TD>M01</TD><TD>FAIL</TD></TR></TABLE>\n", false, "an HTML table"},
		{"escaped |", "v0.1.0", head + k01 + "| M01 | a \\| b | Yes |\n", false, "an escaped |"},
		{"no table", "v0.1.0-rc.1", "", false, "no core case"},
		{"no core case", "v0.1.0-rc.1", head + f01, false, "no core case"},
		{"short row", "v0.1.0-rc.1", head + k01 + "| M04 | G2 | Yes |\n", false, "has 3 cells, not 4"},
		{"cut by a blank line", "v0.1.0-rc.1", head + k01 + "\n" + failed, false, "below the case table"},
		{"cut before the last row", "v0.1.0", head + k01 + "<!-- x -->\n" + failed, false, "cuts a table"},
		{"row without its first |", "v0.1.0", head + k01 + failed[2:], false, "does not start with one"},
		{"indented row", "v0.1.0", head + k01 + " " + failed, false, "| M01 | FAIL |"},
		{"docs/acceptance.md", "v0.1.0-rc.1", string(current), true, fmt.Sprintf("of %d are not PASS", strings.Count(string(current), "| Yes |"))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "docs"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "docs/acceptance.md"), []byte("# Status\n\n| Verdict | Meaning |\n|---|---|\n| PASS | x |\n\n"+tc.table), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(repo, "hack"), filepath.Join(dir, "hack")); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", run)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "TAG="+tc.tag, "GITHUB_STEP_SUMMARY="+filepath.Join(dir, "summary"))
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.pass || !strings.Contains(string(out), tc.want) {
				t.Errorf("passed %v, want %v and %q; output:\n%s", err == nil, tc.pass, tc.want, out)
			}
		})
	}
}

// Each case described in docs/cases has a row in the case table, so that a
// row does not get lost.
func TestCasesHaveRows(t *testing.T) {
	const id = `([A-Z]+[0-9]+(?:-[A-Z0-9]+)?)`
	heading := regexp.MustCompile(`(?m)^## ` + id + `(?: and ` + id + `)?$`)
	row := regexp.MustCompile(`(?m)^\| \[?` + id + `(?:\]\([^)]*\))? \| G[1-4] \|`)
	table, err := os.ReadFile("../../docs/acceptance.md")
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]bool{}
	for _, m := range row.FindAllStringSubmatch(string(table), -1) {
		rows[m[1]] = true
	}
	for _, stage := range []string{"g1", "g2", "g3", "g4"} {
		b, err := os.ReadFile("../../docs/cases/" + stage + ".md")
		if err != nil {
			t.Fatal(err)
		}
		cases := heading.FindAllStringSubmatch(string(b), -1)
		if len(cases) == 0 {
			t.Errorf("docs/cases/%s.md has no case", stage)
		}
		for _, m := range cases {
			for _, c := range m[1:] {
				if c != "" && !rows[c] {
					t.Errorf("docs/cases/%s.md has case %s, but the table of docs/acceptance.md has no row of it", stage, c)
				}
			}
		}
	}
}
