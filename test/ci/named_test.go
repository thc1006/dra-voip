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
	"strconv"
	"strings"
	"testing"
)

// A run of one named test passes only when go test reports that test as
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
	runs := []struct {
		test string
		cmd  []string
		env  []string
	}{
		{test: "TestOtherAuthorityRefused", cmd: []string{"make", "--no-print-directory", "-C", "../..", "test", "GO=" + fake}},
		{
			test: "TestContainerProbes",
			cmd:  []string{"../../hack/lab/clockprobe/container_test.sh"},
			env:  []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "GO=" + fake},
		},
	}
	results := []struct {
		name, out string
		rc        int
		pass      bool
	}{
		{name: "passed", out: "--- PASS: NAME (0.01s)\nPASS\n", pass: true},
		{name: "no test matched", out: "testing: warning: no tests to run\nPASS\n"},
		{name: "skipped", out: "--- SKIP: NAME (0.00s)\nPASS\n"},
		{name: "failed after it passed", out: "--- PASS: NAME (0.01s)\nFAIL\n", rc: 1},
	}
	for _, run := range runs {
		for _, r := range results {
			cmd := exec.Command(run.cmd[0], run.cmd[1:]...)
			cmd.Env = append(os.Environ(), "MAKEFLAGS=", "MAKELEVEL=", "FAKE_TEST="+run.test,
				"FAKE_OUT="+strings.ReplaceAll(r.out, "NAME", run.test), "FAKE_RC="+strconv.Itoa(r.rc))
			cmd.Env = append(cmd.Env, run.env...)
			out, err := cmd.CombinedOutput()
			if (err == nil) != r.pass {
				t.Errorf("%s, %s: passed %v, want %v; output:\n%s", run.test, r.name, err == nil, r.pass, out)
			}
		}
	}
}
