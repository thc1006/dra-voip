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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

const seqPlan = `[{"slot": "s09-r001", "sequence": 9, "timing_seed": "1"}, {"slot": "s01-r001", "sequence": 1, "timing_seed": "2"},
{"slot": "s02-r001", "sequence": 2, "timing_seed": "3"}, {"slot": "s02-r002", "sequence": 2, "timing_seed": "4"}]`

// runX03SeqLab runs x03seqlab.sh on a fake lab, where the test named in
// FAKE_FAILS fails. What kubectl replaces is in the lab's calls.
func runX03SeqLab(t *testing.T, extra ...string) (out, calls string, err error) {
	t.Helper()
	env, log := labfake.Lab(t, `case "$*" in
*"create -f -"*) cat >/dev/null ;;
*"replace -f -"*) jq -c .spec.template.spec >>"$LAB_STATE/calls" ;;
*scale*) echo "${*##*=}" >"$LAB_STATE/replicas" ;;
*"get pods -n dra-voip-system"*) seq "$(cat "$LAB_STATE/replicas")" ;;
*"get controlterms kamailio-0"*) echo "{\"spec\": {\"term\": $((3 + $(cat "$LAB_STATE/replicas")))}}" ;;
*"get deployment -n dra-voip-system"*) echo '{"spec": {"template": {"spec": {"containers": [{"args": ["--witness-source=kamailio"]}]}}}}' ;;
*"get deployment -n kamailio"*) echo '{"spec": {"template": {"spec": {"volumes": [{"name": "ctl"}], "containers": [
  {"name": "kamailio", "image": "k", "args": ["--ctl=x"]},
  {"name": "executor", "image": "e", "args": ["--ctl=/run/kamailio/kamailio_ctl", "--v=2"], "volumeMounts": [{"name": "ctl"}]}]}}}}' ;;
*"get pods -n kamailio"*) echo '{"items": [{"metadata": {"uid": "pod-1"}, "spec": {"volumes": [{"name": "seq"}]}, "status": {"containerStatuses": [{"started": true}]}}]}' ;;
*"pod relay-1 -o jsonpath"*) echo claim-1 ;;
*"resourceclaim -o json claim-1"*) echo '{"metadata": {"uid": "u1"}}' ;;
*"get setauthorities"*) echo '{"items": [{"metadata": {"name": "set-1001"}, "spec": {"claimUID": "u1", "candidate": true}, "status": {"readBack": "Matched"}}]}' ;;
*) echo '{}' ;;
esac
`)
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
	plan := filepath.Join(t.TempDir(), "plan.json")
	labfake.WriteFiles(t, map[string]string{
		plan: seqPlan,
		filepath.Join(bin, "ssh"): `#!/bin/sh
for x; do [ "$x" = -- ] && break; h=$x; done
shift $(($# - 1))
echo "ssh $h $1" >>` + log + `
case "$1" in
*-test.run*) case "$1" in *"${FAKE_FAILS:-none}"*) exit 1 ;; esac ;;
*"tar -C"*) exec tar -C ` + stage + `/seq -c . ;;
*kubelet-key.pub*) echo ssh-ed25519 KEY ;;
*authorized_keys*) sed "s/^/key: /" >>` + log + ` ;;
*known_hosts*) cat >/dev/null ;;
*"images ls"*) echo localhost/dra-voip/voip-kamailio-executor:faults sha256:f00 ;;
*"podman load"*) [ -z "$FAKE_NO_SIPP" ] || exit 1; echo aa11 ;;
*State.Running*) echo true ;;
*"uac-seq >/dev/null; cat /tmp/load/seq.csv") echo StartTime ;;
esac
`,
		filepath.Join(stage, "images.env"):                      "EXECUTOR_FAULTS=localhost/dra-voip/voip-kamailio-executor:faults\n",
		filepath.Join(stage, "seq", "s02-r001", "observer.log"): "x\n",
		filepath.Join(stage, "sipp", "sipp.json"):               `{"image": "localhost/dra-voip/sipp:v1", "imageID": "aa11"}`,
		filepath.Join(state, "builds", "b1", "ssh/known_hosts"): "10.78.0.11 ssh-ed25519 A\n",
	})
	out = t.TempDir()
	cmd := exec.Command("./x03seqlab.sh", out)
	cmd.Env = slices.Concat(os.Environ(), env, []string{labfake.FastSleep(t), "X03_PLAN=" + plan}, extra)
	b, err := cmd.CombinedOutput()
	t.Logf("%s", b)
	c, _ := os.ReadFile(log)
	return out, string(c), err
}

// The chart's executor gets its fault build and the test's socket, and the
// Deployment leads in sequence 9 alone.
func TestX03SeqLab(t *testing.T) {
	t.Parallel()
	out, calls, err := runX03SeqLab(t)
	want := []string{"sudo install -d /var/lib/dra-voip-seq\n", `command="case $SSH_ORIGINAL_COMMAND in stop|start)`, "KEY",
		`"image":"k","args":["--ctl=x"]`, `"image":"localhost/dra-voip/voip-kamailio-executor@sha256:f00","args":["--ctl=/var/lib/dra-voip/ctl","--v=2"]`,
		"mount --bind /var/lib/kubelet/pods/pod-1/volumes/kubernetes.io~empty-dir/ctl", "--replicas=0", "^TestLabSequences$", "^TestLabLeaderResumes$",
		"systemctl start kubelet", "--replicas=1", "--name dravoip-load-uas", "--name dravoip-load-uac-seq", "^TestLabPlanReload$", "podman wait dravoip-load-uac-seq"}
	if err != nil || !labfake.InOrder(calls, want) {
		t.Errorf("x03seqlab.sh: %v\ncalls:\n%s\nwant %q in order", err, calls, want)
	}
	for file, want := range map[string]string{"seq/s02-r001/observer.log": "x\n", "calls.csv": "StartTime\n"} {
		if b, err := os.ReadFile(filepath.Join(out, file)); err != nil || string(b) != want {
			t.Errorf("%s: %q, %v; want %q", file, b, err, want)
		}
	}
}

// A plan is cut to the sequences and rounds asked for, and a failed test is
// the last one.
func TestX03SeqLabPart(t *testing.T) {
	t.Parallel()
	out, calls, err := runX03SeqLab(t, "X03_SEQUENCES=1 2", "X03_ROUNDS=1", "FAKE_FAILS=TestLabSequences")
	if err == nil || strings.Contains(calls, "^TestLabLeaderResumes$") || strings.Contains(calls, "dravoip-load") {
		t.Errorf("a failed test: %v, and another ran after it:\n%s", err, calls)
	}
	b, _ := os.ReadFile(filepath.Join(out, "plan.json"))
	if s := string(b); !strings.Contains(s, "s01-r001") || !strings.Contains(s, "s02-r001") || strings.Contains(s, "s02-r002") || strings.Contains(s, "s09") {
		t.Errorf("the plan of sequences 1 and 2 in round 1 is %s", s)
	}
	if _, err := os.Stat(filepath.Join(out, "seq", "s02-r001")); err != nil {
		t.Errorf("a failed run's logs: %v", err)
	}
	// A step between the tests fails.
	out, calls, err = runX03SeqLab(t, "FAKE_NO_SIPP=1")
	if _, serr := os.Stat(filepath.Join(out, "seq", "s02-r001", "observer.log")); err == nil || serr != nil || strings.Contains(calls, "^TestLabPlanReload$") {
		t.Errorf("without SIPp: %v, the runs' logs: %v, calls:\n%s", err, serr, calls)
	}
	for _, bad := range []string{"X03_SEQUENCES=10", "X03_SEQUENCES=3", "X03_ROUNDS=0"} {
		if _, calls, err := runX03SeqLab(t, bad); err == nil || strings.Contains(calls, "ssh") {
			t.Errorf("%s: %v, calls:\n%s", bad, err, calls)
		}
	}
}
