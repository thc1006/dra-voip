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
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// maxHuntJobs bounds flake-hunt's matrix: four of the sixteen unit slots,
// each up to 9 GiB of a host's memory.
const maxHuntJobs = 4

// flake-hunt reports and never blocks: its jobs take only the unit runners,
// no other workflow waits for it, and only the failed tests' output goes up,
// after the mask. A broken setup fails the run. TestOwnRunnerJobs holds its
// triggers, permissions and secrets.
func TestFlakeHunt(t *testing.T) {
	const name = "flake-hunt.yml"
	wf := load(t, name)
	if wf.Permissions == nil || len(wf.Permissions) != 0 {
		t.Errorf("%s: workflow permissions %v, want {}", name, wf.Permissions)
	}
	if len(wf.Jobs) != len(flakeJobs) {
		t.Errorf("%s: %d jobs, want %d", name, len(wf.Jobs), len(flakeJobs))
	}
	const notCanceled = "${{ !cancelled()" //nolint:misspell // GitHub's spelling
	ifs := map[string]string{
		"Collect the failed tests": notCanceled + " }}",
		"Check the evidence mask":  notCanceled + " && steps.collect.outputs.failed != '0' && steps.collect.outcome == 'success' }}",
		"Upload the failed tests":  notCanceled + " && steps.mask.outcome == 'success' }}",
	}
	runEnv := map[string]string{"PACKAGES": "${{ inputs.packages || './...' }}", "COUNT": "${{ inputs.count || '5' }}",
		"SHARD": "${{ strategy.job-index }}", "SHARDS": "${{ strategy.job-total }}"}
	for n := range flakeJobs {
		j, ok := wf.Jobs[n]
		if !ok {
			t.Errorf("%s: no job %s", name, n)
			continue
		}
		if j.RunsOn != "${{ vars.CI_RUNNER_UNIT }}" || j.If != "vars.CI_RUNNER_UNIT == 'dravoip-unit'" {
			t.Errorf("job %s: runs-on %q, if %q; want CI_RUNNER_UNIT's runner while it is dravoip-unit", n, j.RunsOn, j.If)
		}
		if j.ContinueOnError {
			t.Errorf("job %s: continue-on-error true, want false: a broken setup must fail the run", n)
		}
		if want := map[string]string{"contents": "read"}; !maps.Equal(j.Permissions, want) {
			t.Errorf("job %s: permissions %v, want %v", n, j.Permissions, want)
		}
		s := j.Strategy
		if len(s.Matrix.Shard) > maxHuntJobs || s.MaxParallel < 1 || s.MaxParallel > maxHuntJobs {
			t.Errorf("job %s: %d shards, max-parallel %d; want at most %d of each", n, len(s.Matrix.Shard), s.MaxParallel, maxHuntJobs)
		}
		found, uploads := 0, 0
		for _, st := range j.Steps {
			if want, ok := ifs[st.Name]; ok {
				found++
				if st.If != want {
					t.Errorf("job %s, step %q: if %q, want %q", n, st.Name, st.If, want)
				}
			}
			if st.Name == "Run the tests" && (!maps.Equal(st.Env, runEnv) || st.Timeout <= 0 || st.Timeout >= j.Timeout) {
				t.Errorf("job %s, step %q: env %v, timeout %d; want env %v and a timeout under the job's %d", n, st.Name, st.Env, st.Timeout, runEnv, j.Timeout)
			}
			if strings.HasPrefix(st.Uses, "actions/upload-artifact@") {
				uploads++
				if st.With["path"] != "_output/flakes/" {
					t.Errorf("job %s, step %q: path %v, want _output/flakes/", n, st.Name, st.With["path"])
				}
			}
			if st.Name == "Check the evidence mask" && st.Run != "hack/verify-evidence-mask.sh _output/flakes" {
				t.Errorf("job %s, step %q: run %q, want the mask of _output/flakes", n, st.Name, st.Run)
			}
		}
		if found != len(ifs) || uploads != 1 {
			t.Errorf("job %s: %d of the steps %v and %d upload steps, want all and 1", n, found, slices.Sorted(maps.Keys(ifs)), uploads)
		}
	}
	files, err := filepath.Glob("../../.github/workflows/*.y*ml")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(f) != name && strings.Contains(string(b), "flake-hunt") {
			t.Errorf("%s names flake-hunt: nothing may wait for it", filepath.Base(f))
		}
	}
}

// A failed test fails no step of flake-hunt: the run step fails only on bad
// input, and the collect step keeps the output of what failed, with the
// runner's paths cut, also from a hunt.json whose last line was cut.
func TestFlakeHuntSteps(t *testing.T) {
	j := load(t, "flake-hunt.yml").Jobs["hunt"]
	dir, home, ws := t.TempDir(), t.TempDir(), t.TempDir()
	// p/b: TestFlaky fails twice and TestHung times out. p/c: TestBad
	// fails. p/e fails outside a test with more than a MiB of output.
	big := strings.Repeat("y", 1<<20+1<<19)
	events := `{"Action":"output","Package":"p/b","Test":"TestFlaky","Output":"x_test.go:9: ` + ws + `/p/b/a in ` + home + `/c\n"}
{"Action":"fail","Package":"p/b","Test":"TestFlaky"}
{"Action":"output","Package":"p/b","Test":"TestFlaky","Output":"x_test.go:9: again\n"}
{"Action":"fail","Package":"p/b","Test":"TestFlaky"}
{"Action":"output","Package":"p/b","Test":"TestOK","Output":"fine\n"}
{"Action":"pass","Package":"p/b","Test":"TestOK"}
{"Action":"output","Package":"p/b","Test":"TestHung","Output":"panic: test timed out after 30m0s\n"}
{"Action":"fail","Package":"p/b"}
{"Action":"output","Package":"p/c","Test":"TestBad","Output":"bad\n"}
{"Action":"fail","Package":"p/c","Test":"TestBad"}
{"Action":"output","Package":"p/c","Output":"FAIL\tp/c\t1s\n"}
{"Action":"fail","Package":"p/c"}
{"Action":"output","Package":"p/e","Test":"TestCrash","Output":"start\n"}
{"Action":"output","Package":"p/e","Test":"TestCrash","Output":"` + big + `\n"}
{"Action":"fail","Package":"p/e"}
{"Action":"fail","Package":"p/z"`
	if err := os.WriteFile(filepath.Join(dir, "events"), []byte(events), 0o644); err != nil {
		t.Fatal(err)
	}
	// go lists five packages, or fails for ./bad, and its test prints the
	// events and fails.
	fake := "#!/bin/sh\nif [ \"$1\" = list ]; then [ \"$2\" = ./bad ] && exit 1; printf 'p/a\\np/b\\np/c\\np/d\\np/e\\n'; exit 0; fi\necho \"$*\" >\"$RUNNER_TEMP/args\"\ncat \"$RUNNER_TEMP/events\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(name string, env ...string) int {
		t.Helper()
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", step(t, j, name))
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), append([]string{"PATH=" + dir + ":" + os.Getenv("PATH"), "RUNNER_TEMP=" + dir, "HOME=" + home,
			"GITHUB_WORKSPACE=" + ws, "GITHUB_OUTPUT=" + dir + "/output", "GITHUB_STEP_SUMMARY=" + dir + "/summary"}, env...)...)
		out, _ := cmd.CombinedOutput()
		t.Logf("%s: %.300s", name, out)
		return cmd.ProcessState.ExitCode()
	}
	for _, tc := range []struct {
		packages, count string
		rc              int
	}{{"./...", "3", 0}, {"./...", "0", 1}, {"../x", "3", 1}, {"./bad", "3", 1}} {
		if rc := run("Run the tests", "PACKAGES="+tc.packages, "COUNT="+tc.count, "SHARD=1", "SHARDS=3"); rc != tc.rc {
			t.Errorf("packages %q, count %q: exit status %d, want %d", tc.packages, tc.count, rc, tc.rc)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "args")); string(b) != "test -race -count=3 -timeout=30m -json p/b p/e\n" {
		t.Errorf("shard 1 of 3 ran go %q, want go test of p/b and p/e", b)
	}
	// go's timeout must end before the step's, so that go prints what ran.
	stepLimit := 0
	for _, st := range j.Steps {
		if st.Name == "Run the tests" {
			stepLimit = st.Timeout
		}
	}
	run("Run the tests", "PACKAGES=./...", "COUNT=99", "SHARD=0", "SHARDS=1")
	b, _ := os.ReadFile(filepath.Join(dir, "args"))
	limit := -1
	if m := regexp.MustCompile(` -timeout=([0-9]+)m `).FindStringSubmatch(string(b)); m != nil {
		limit, _ = strconv.Atoi(m[1])
	}
	if limit < 1 || limit >= stepLimit {
		t.Errorf("count 99 ran go %q, want a -timeout under the step's %d minutes", b, stepLimit)
	}
	if rc := run("Collect the failed tests", "SHARD=2"); rc != 0 {
		t.Fatalf("collect: exit status %d, want 0", rc)
	}
	flaky := "x_test.go:9: p/b/a in ~/c\nx_test.go:9: again\n"
	for f, want := range map[string]string{
		"output":                    "failed=4\n",
		"summary":                   "shard 2: 4 failed\n- p/b \n- p/b TestFlaky\n- p/c TestBad\n- p/e \n",
		"_output/flakes/failed.tsv": "p/b\t\np/b\tTestFlaky\np/c\tTestBad\np/e\t\n",
		"_output/flakes/1.txt":      flaky + "fine\npanic: test timed out after 30m0s\n",
		"_output/flakes/2.txt":      flaky,
		"_output/flakes/3.txt":      "bad\n",
		"_output/flakes/4.txt":      big[:1<<20-1] + "\n",
	} {
		if !strings.HasPrefix(f, "_") {
			f = filepath.Join(dir, f)
		} else {
			f = filepath.Join(ws, f)
		}
		if b, err := os.ReadFile(f); string(b) != want {
			t.Errorf("%s: %d bytes %.200q (%v), want %d bytes %.200q", f, len(b), b, err, len(want), want)
		}
	}
}
