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

package g3

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// runF02Lab runs f02lab.sh with extra in its environment on a fake lab
// whose sleep returns at once and whose watches run until stopped, or end
// at once with FAKE_WATCH_ENDS set. It returns the output directory, the
// lab's calls and the driver's error.
func runF02Lab(t *testing.T, extra ...string) (string, string, error) {
	t.Helper()
	kubectl := `case "$*" in
*"--watch"*) echo '{"type": "ADDED", "object": {}}'; [ -n "${FAKE_WATCH_ENDS:-}" ] || exec timeout 300 tail -f /dev/null ;;
*"pod relay-b -o json") echo '{"metadata": {"namespace": "voip-ns1"}, "spec": {"containers": [{"name": "relay"}]}}' ;;
*"create -f -") cat >/dev/null ;;
*"-o jsonpath"*) echo c1 ;;
*"resourceclaim -o json c1") echo '{"metadata": {"name": "c1"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}' ;;
*"get resourceslices -o json") echo '{"items": [{"spec": {"devices": [{"name": "b1", "taints": [{"key": "k"}]}]}}]}' ;;
*"node worker-a -o json") echo '{"status": {"conditions": [{"type": "Ready", "status": "Unknown"}]}}' ;;
*"pod relay-a -o json") echo '{"metadata": {"deletionTimestamp": "2026-12-21T00:00:00Z"}}' ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*"relay relay-n"* | logs*) ;;
*) echo '{}' ;;
esac
`
	env, calls := labfake.Lab(t, kubectl)
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	stage := strings.TrimPrefix(env[2], "STAGE=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(bin, "sleep"): "#!/bin/sh\n",
		filepath.Join(bin, "sudo"):  "#!/bin/sh\necho \"sudo $*\" >>" + calls + "\n",
		filepath.Join(stage, "bin", "g0run"): "#!/bin/sh\necho \"g0run $*\" >>" + calls + `
mkdir -p "$5/injections" && echo '[]' >"$5/injections/faults.json"
exit ${FAKE_G0RUN_RC:-0}
`,
	})
	out := t.TempDir()
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "f02lab.sh"), out)
	cmd.Env = append(append(os.Environ(), env...), extra...)
	b, err := cmd.CombinedOutput()
	t.Logf("%s", b)
	c, _ := os.ReadFile(calls)
	return out, string(c), err
}

// f02lab.sh freezes kubelet for the control, cuts worker-a with one
// g0run faults run, makes the probes and f02-target inside the cut, and
// leaves what the F02 judge reads.
func TestF02LabCut(t *testing.T) {
	out, calls, err := runF02Lab(t, "F02_WINDOW=0")
	if err != nil {
		t.Fatalf("f02lab.sh: %v\ncalls:\n%s", err, calls)
	}
	want := []string{"ssh sudo systemd-run --unit=g3-heartbeat", "ssh sudo systemctl kill --signal STOP kubelet", "ssh sudo systemctl kill --signal CONT kubelet",
		"get node worker-a -o json",
		"voip-controller create -f -", "get -n voip-ns1 pod relay-a -o json", "voip-controller create -f -", "delete -n voip-ns1 relay relay-n",
		"--as=system:serviceaccount:f02-binder:f02-binder", "ssh sudo journalctl -u kubelet", "ssh sudo systemctl stop g3-heartbeat",
		"sudo -n cat -- /var/lib/libvirt/images/dravoip-lab/worker-a-serial.log"}
	// g0run runs in the background, so its line may come after later ones.
	faults := regexp.MustCompile(`(?m)^g0run faults -plan ` + regexp.QuoteMeta(out) + `/plan.json -out ` + regexp.QuoteMeta(out) + ` -state \S+ -lock-fd 3$`)
	if !labfake.InOrder(calls, want) || strings.Count(calls, "g0run faults") != 1 || !faults.MatchString(calls) {
		t.Errorf("f02lab.sh's calls are not %q in order with one g0run faults under the lab lock:\n%s", want, calls)
	}
	plan, err := os.ReadFile(filepath.Join(out, "plan.json"))
	if err != nil || !labfake.InOrder(string(plan), []string{`"iifname \"lg-worker-a\""`, `"off": "600s"`, `"oifname \"lg-worker-a\""`, `"off": "600s"`}) {
		t.Errorf("plan.json = %s, %v; want both ways of lg-worker-a cut for 600 s", plan, err)
	}
	if _, err := F02(out); err != nil {
		t.Errorf("F02() of f02lab.sh's run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "watch-whole")); err != nil {
		t.Errorf("f02lab.sh with every watch running: %v; want watch-whole", err)
	}
}

// A watch that ended early leaves no watch-whole, also after the exit
// trap stops the watches a second time.
func TestF02LabWatchEnded(t *testing.T) {
	out, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_WATCH_ENDS=1")
	if err != nil {
		t.Fatalf("f02lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if _, err := os.Stat(filepath.Join(out, "watch-whole")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("f02lab.sh with every watch ended: stat watch-whole = %v, want it missing", err)
	}
}

// A cut that g0run did not finish fails the run, and kubelet goes on.
func TestF02LabCutFailed(t *testing.T) {
	_, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_G0RUN_RC=1")
	i := strings.LastIndex(calls, "g0run faults")
	if err == nil || i < 0 || !strings.Contains(calls[i:], "ssh sudo systemctl kill --signal CONT kubelet") {
		t.Errorf("f02lab.sh with g0run failing: error %v, calls\n%s\nwant an error and kubelet continued after g0run", err, calls)
	}
}
