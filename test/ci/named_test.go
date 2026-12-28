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
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A named run passes only when go test reports each of its tests as
// passed: a renamed test or a changed build tag matches nothing.
func TestNamedRunsPass(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "go")
	// go prints FAKE_OUT and exits with FAKE_RC when its arguments name
	// FAKE_TEST, and passes any other run.
	script := "#!/bin/sh\ncase \"$*\" in *\"$FAKE_TEST\"*) printf '%s' \"$FAKE_OUT\"; exit \"$FAKE_RC\" ;; esac\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// The clock probe check with its containers and build faked.
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"podman": "case $1 in inspect) echo 10.0.0.2 ;; wait) echo 0 ;; esac",
		"make":   "",
		"sleep":  "",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// step is the script of the media job's step name, as the runner runs it.
	step := func(name string) []string {
		for _, s := range load(t, "ci.yml").Jobs["media"].Steps {
			if s.Name == name {
				return []string{"bash", "-eo", "pipefail", "-c", s.Run}
			}
		}
		t.Fatalf("no step %q in the media job", name)
		return nil
	}
	fakePath := "PATH=" + dir + ":" + os.Getenv("PATH")
	// pkg is the package of a run that does not select its test by name.
	runs := []struct {
		tests []string
		pkg   string
		cmd   []string
		env   []string
	}{
		{
			tests: []string{"TestOtherAuthorityRefused", "TestAuthorizeOtherAuthority", "TestBaselineRunReadyWhenStarted", "TestBaselineRunNotReadyBeforeRound", "TestOverlapAcrossAuthorities"},
			cmd:   []string{"make", "--no-print-directory", "-C", "../..", "test", "GO=" + fake},
		},
		{
			tests: []string{"TestContainerProbes"},
			cmd:   []string{"../../hack/lab/clockprobe/container_test.sh"},
			env:   []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "GO=" + fake},
		},
		{
			tests: []string{"TestG2RejectedReinviteKeepsNoPorts"},
			pkg:   "./test/media/kamailiocfg/",
			cmd:   step("Test the Kamailio configs"),
			env:   []string{fakePath, "RUNNER_TEMP=" + dir},
		},
		{
			tests: []string{"TestMarkerDistinctAll"},
			pkg:   "./test/media/playfile/",
			cmd:   step("Compare every pair of markers"),
			env:   []string{fakePath, "RUNNER_TEMP=" + dir},
		},
	}
	// Each test of a run gets line, with NAME replaced, before end. A
	// result with omit runs once per test, without that test's line.
	results := []struct {
		name, line, end string
		rc              int
		pass, omit      bool
	}{
		{name: "passed", line: "--- PASS: NAME (0.01s)\n", end: "PASS\n", pass: true},
		{name: "no test matched", end: "testing: warning: no tests to run\nPASS\n"},
		{name: "skipped", line: "--- SKIP: NAME (0.00s)\n", end: "PASS\n"},
		{name: "failed after it passed", line: "--- PASS: NAME (0.01s)\n", end: "FAIL\n", rc: 1},
		{name: "one test missing", line: "--- PASS: NAME (0.01s)\n", end: "PASS\n", omit: true},
	}
	for _, run := range runs {
		for _, r := range results {
			omitted := []string{""}
			if r.omit {
				omitted = run.tests
			}
			for _, omit := range omitted {
				var printed strings.Builder
				for _, test := range run.tests {
					if test != omit {
						printed.WriteString(strings.ReplaceAll(r.line, "NAME", test))
					}
				}
				printed.WriteString(r.end)
				cmd := exec.Command(run.cmd[0], run.cmd[1:]...)
				cmd.Env = append(os.Environ(), "MAKEFLAGS=", "MAKELEVEL=", "FAKE_TEST="+cmp.Or(run.pkg, run.tests[0]),
					"FAKE_OUT="+printed.String(), "FAKE_RC="+strconv.Itoa(r.rc))
				cmd.Env = append(cmd.Env, run.env...)
				out, err := cmd.CombinedOutput()
				if (err == nil) != r.pass {
					t.Errorf("%s, %s %s: passed %v, want %v; output:\n%s", run.tests, r.name, omit, err == nil, r.pass, out)
				}
			}
		}
	}
}

// go test does not see which files a test's child processes read, so each
// go test of make test has -count=1.
func TestMakeTestReusesNoResult(t *testing.T) {
	dir := t.TempDir()
	fake, calls := filepath.Join(dir, "go"), filepath.Join(dir, "calls")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho \"$GOFLAGS $*\" >>\"$CALLS\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// It fails, since no test reports that it passed; -k runs every target.
	cmd := exec.Command("make", "--no-print-directory", "-k", "-C", "../..", "test", "GO="+fake)
	cmd.Env = append(os.Environ(), "MAKEFLAGS=", "MAKELEVEL=", "GOFLAGS=", "CALLS="+calls)
	out, _ := cmd.CombinedOutput()
	b, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("make test ran no go: %v; output:\n%s", err, out)
	}
	tests := 0
	for line := range strings.Lines(string(b)) {
		args := strings.Fields(line)
		if !slices.Contains(args, "test") {
			continue
		}
		tests++
		if !slices.Contains(args, "-count=1") {
			t.Errorf("make test runs go test without -count=1: %s", line)
		}
	}
	if tests < 6 {
		t.Errorf("make test ran go test %d times, want at least 6; output:\n%s", tests, out)
	}
}
