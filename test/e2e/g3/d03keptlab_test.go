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
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// runD03Kept runs d03keptlab.sh for group on a fake lab where each relay is
// Ready on its worker with its block b tainted, and each block gets a
// BlockQuarantine. ssh fails the commands that match failing. It returns
// the output directory and the lab's calls.
func runD03Kept(t *testing.T, group, failing string) (string, string) {
	t.Helper()
	const at1, at2 = `{"metadata": {"uid": "u1", "resourceVersion": "1"}`, `{"metadata": {"uid": "u2", "resourceVersion": "2"}`
	env, calls := labfake.Lab(t, `case "$*" in
*"get resourceslices --watch"*) echo '{"type": "ADDED", "object": `+at1+`}} {"type": "ADDED", "object": `+at2+`}}'; exec sleep 60 ;;
*"--watch"*) echo '{"type": "ADDED", "object": `+at1+`}}'; exec sleep 60 ;;
*"get resourceslices -o json"*) echo '{"items": [`+at1+`, "spec": {"nodeName": "worker-a", "devices": [{"name": "b", "taints": [{}]}]}},
  `+at2+`, "spec": {"nodeName": "worker-b", "devices": [{"name": "b", "taints": [{}]}]}}]}' ;;
*"get pods -n voip-ns1 -o json"*) echo '{"items": [`+at1+`}]}' ;;
*"get blockquarantines"*) echo '{"kind": "List", "items": [{"spec": {"node": "worker-a", "block": "b"}}, {"spec": {"node": "worker-b", "block": "b"}}]}' ;;
*"get endpointownerships"*) echo '{"kind": "List", "items": []}' ;;
*"resourceClaimStatuses"*) echo claim ;;
*"get "*"resourceclaim "*) echo '{"metadata": {"uid": "uid-1"}, "status": {"allocation": {"devices": {"results": [{"device": "b"}]}}}}' ;;
*"create -f -") cat >/dev/null ;;
*"logs "*) echo killed ;;
*) echo '{}' ;;
esac
`)
	bin := strings.SplitN(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator), 2)[0]
	quick := filepath.Join(t.TempDir(), "quick.sh")
	failed := filepath.Join(t.TempDir(), "failed")
	labfake.WriteFiles(t, map[string]string{
		// Only a wait after a failed command is to run out.
		quick: "sleep() { command sleep 0.2; [[ ! -e " + failed + " ]] || SECONDS=$((SECONDS + 60)); }\n",
		filepath.Join(bin, "ssh"): `#!/bin/sh
shift $(($# - 2))
[ "$1" != -- ] || shift
echo "ssh $1" >>` + calls + `
case "$1" in
` + failing + `) touch ` + failed + `; exit 1 ;;
*tee*) cat >>` + calls + ` ;;
*fault-hits.log*) echo 'some/point kill' ;;
*"cat /var/lib/dra-voip/state.db"*) printf old ;;
*sha256sum*) echo "new  state.db" ;;
esac
`})
	out := t.TempDir()
	cmd := exec.Command("./d03keptlab.sh", out)
	cmd.Env = append(append(os.Environ(), env...), "D03_GROUP="+group, "BASH_ENV="+quick)
	// A watch left running holds the output open past the driver's end.
	cmd.WaitDelay = 5 * time.Second
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("d03keptlab.sh: %v\n%s", err, b)
	}
	b, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	return out, string(b)
}

// keptFilesHold checks that D03 reads every file of the run in out.
func keptFilesHold(t *testing.T, out string) {
	t.Helper()
	obs, err := D03(out)
	if err != nil {
		t.Fatal(err)
	}
	if files := obs[len(obs)-1]; files.Kind != "d03-files" || files.Result != "holds" {
		t.Errorf("D03 does not read the driver's files: %v", files)
	}
}

// state.db goes only while kubelet and dra-voip-node are stopped, with the
// faults in place, and D03 reads every file of the run.
func TestD03KeptLabCreate(t *testing.T) {
	t.Parallel()
	out, calls := runD03Kept(t, "create", "none")
	if want := []string{"create -f -", "faults.json", `"point": "create/after-open"`, `"point": "create/before-rename"`, "stop kubelet", "cat /var/lib/dra-voip/state.db",
		"ssh sudo rm /var/lib/dra-voip/state.db\n", "start kubelet", "get blockquarantines", "fault-hits.log"}; !labfake.InOrder(calls, want) {
		t.Errorf("d03keptlab.sh's steps are not in the order %q:\n%s", want, calls)
	}
	keptFilesHold(t, out)
}

// A state.db that the driver could not remove leaves the scene not set, and
// kubelet starts again.
func TestD03KeptLabCreateNotRemoved(t *testing.T) {
	t.Parallel()
	out, calls := runD03Kept(t, "create", `*"rm /var/lib/dra-voip/state.db"*`)
	if _, err := os.Stat(filepath.Join(out, "worker-a", "set")); err == nil {
		t.Error("the scene counts as set though state.db was not removed")
	}
	if !labfake.InOrder(calls, []string{"rm /var/lib/dra-voip/state.db", "start kubelet"}) {
		t.Errorf("kubelet was not started again:\n%s", calls)
	}
}
