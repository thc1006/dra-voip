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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The release stops before its first build unless every core case is PASS;
// a candidate only lists the others.
func TestReleaseCoreCases(t *testing.T) {
	const name = "Check the core acceptance cases"
	j := load(t, "release.yml").Jobs["release"]
	run := step(t, j, name)
	var names []string
	for _, s := range j.Steps {
		names = append(names, s.Name)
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
		{"candidate with a FAIL", "v0.1.0-rc.1", head + k01 + failed, true, "| M01 | FAIL |"},
		{"safety checks", "v0.1.0", head + k01 + x04, true, "- X04: PENDING"},
		{"unknown Core", "v0.1.0-rc.1", head + k01 + "| M03 | G2 | yes | PASS |\n", false, `case M03 has "yes"`},
		{"renamed column", "v0.1.0-rc.1", strings.Replace(head, "Core", "Required", 1) + k01, false, "lacks the column"},
		{"renamed column in a first table", "v0.1.0", strings.Replace(head, "Case", "ID", 1) + failed + "\n" + head + k01, false, "lacks the column"},
		{"second table without a first |", "v0.1.0", head + k01 + "\nCase | Core | Verdict\n---|---|---\nM01 | Yes | FAIL\n", false, "does not start with one"},
		{"no table", "v0.1.0-rc.1", "", false, "no core case"},
		{"no core case", "v0.1.0-rc.1", head + f01, false, "no core case"},
		{"short row", "v0.1.0-rc.1", head + k01 + "| M04 | G2 | Yes |\n", false, "has 3 cells, not 4"},
		{"cut by a blank line", "v0.1.0-rc.1", head + k01 + "\n" + failed, false, "below the case table"},
		{"cut before the last row", "v0.1.0", head + k01 + "<!-- x -->\n" + failed, false, "cuts a table"},
		{"row without its first |", "v0.1.0", head + k01 + failed[2:], false, "does not start with one"},
		{"indented row", "v0.1.0", head + k01 + " " + failed, false, "| M01 | FAIL |"},
		{"docs/acceptance.md", "v0.1.0-rc.1", string(current), true, "Core acceptance cases at v0.1.0-rc.1"},
	}
	for _, tc := range tests {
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
			t.Errorf("%s: passed %v, want %v and %q; output:\n%s", tc.name, err == nil, tc.pass, tc.want, out)
		}
	}
}
