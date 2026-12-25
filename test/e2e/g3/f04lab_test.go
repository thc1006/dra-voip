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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// runF04Lab runs f04lab.sh on a fake lab, whose call ends with status
// callRC. The reads of the slice show the block Serving, then Cooling,
// after relay-1's delete; after the injection the first read fails, and
// the later ones show Cooling, then Quarantined.
func runF04Lab(t *testing.T, callRC string) (out, calls string, err error) {
	t.Helper()
	dir := t.TempDir()
	deleted, injected := filepath.Join(dir, "deleted"), filepath.Join(dir, "injected")
	kubectl := `case "$*" in
*"create -f -") cat >/dev/null ;;
*resourceClaimStatuses*) echo claim-1 ;;
*"resourceclaim -o json claim-1") echo '{"metadata": {"uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"pool": "worker-a", "device": "b1"}]}}}}' ;;
*setauthorities*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*"delete -n voip-ns1 pod/relay-1 --wait=false") touch ` + deleted + ` ;;
*"get resourceslices -o json")
  s=Serving
  if [ -e ` + injected + ` ]; then
    echo >>` + injected + `
    case $(wc -l <` + injected + `) in 1) exit 1 ;; 2) s=Cooling ;; *) s=Quarantined ;; esac
  elif [ -e ` + deleted + ` ]; then
    echo >>` + deleted + `
    [ "$(wc -l <` + deleted + `)" = 1 ] || s=Cooling
  fi
  echo '{"items": [{"spec": {"nodeName": "worker-a", "devices": [{"name": "b1", "taints": [{"key": "dra.voip/state", "value": "'$s'"}]}]}}]}' ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*"logs -n dra-voip-system pod/node-a --all-containers") echo "log of pod/node-a" ;;
*) echo '{"items": []}' ;;
esac
`
	env, log := labfake.Lab(t, kubectl)
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(state, "builds", "b1", "needs-revert"): `{"schema": 1, "runID": "g3-cooling"}`,
		filepath.Join(bin, "sleep"):                          "#!/bin/sh\n",
		filepath.Join(bin, "ssh"): "#!/bin/sh\nshift $(($# - 3))\necho \"ssh $1 $3\" >>" + log + `
n=5
[ ! -e ` + injected + ` ] || n=105
echo "	packets $n bytes 1720"
`,
		filepath.Join(bin, "sudo"):              "#!/bin/sh\necho \"sudo $*\" >>" + log + "\ntouch " + injected + "\necho 'sent 0 0 1766275200000000000'\n",
		filepath.Join(stage, "bin", "injector"): "",
		filepath.Join(stage, "bin", "g0run"): "#!/bin/sh\necho \"g0run $*\" >>" + log + `
mkdir -p "$6"
echo '{"resolved": {"relayPorts": [{"ua": "ua-b", "component": "rtp", "port": 30004}, {"ua": "ua-a", "component": "rtcp", "port": 30003},
  {"ua": "ua-a", "component": "rtp", "port": 30002}]}}' >"$6/run.json"
exit ` + callRC + "\n",
	})
	out = t.TempDir()
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "f04lab.sh"), out)
	cmd.Env = append(os.Environ(), env...)
	b, err := cmd.CombinedOutput()
	t.Logf("f04lab.sh:\n%s", b)
	c, _ := os.ReadFile(log)
	return out, string(c), err
}

// f04lab.sh calls through relay-1, deletes it, injects from the injection
// point to ua-a's relay port once the block is Cooling, waits until a read
// shows it in another state, and leaves what the F04 judge reads.
func TestF04Lab(t *testing.T) {
	out, calls, err := runF04Lab(t, "0")
	if err != nil {
		t.Fatalf("f04lab.sh: %v", err)
	}
	const read, counter = "get resourceslices -o json\n", "ssh dravoip@10.78.0.11 sudo nft list counter inet dravoip media-b1\n"
	want := []string{"g0run lab m01 -state ", " -out " + out + "/call -lock-fd 3 -g2 " + out + " -g2-mark g3-cooling -duration 20s\n",
		"delete -n voip-ns1 pod/relay-1 --wait=false", read, read, counter,
		"sudo -n ip netns exec dravoip-lab-injector ", "/bin/injector foreign -to 10.77.0.11:30002 -duration 2s -unconnected\n", counter, read, read, read, "get blockquarantines -o json", "logs -n dra-voip-system pod/node-a --all-containers"}
	if !labfake.InOrder(calls, want) {
		t.Errorf("f04lab.sh's calls are not %q in order:\n%s", want, calls)
	}
	for f, want := range map[string]string{"counter-before.txt": "5\n", "counter-after.txt": "105\n", "summary/node-worker-a.log": "log of pod/node-a\n"} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", f, b, err, want)
		}
	}
	// The record is read after the slice.
	var from, to, record int64
	s, _ := os.ReadFile(filepath.Join(out, "last-state.txt"))
	r, _ := os.ReadFile(filepath.Join(out, "record-read.txt"))
	if _, err := fmt.Sscanf(string(s)+string(r), "Quarantined %d %d\n%d\n", &from, &to, &record); err != nil || from > to || to > record {
		t.Errorf("last-state.txt = %q and record-read.txt = %q, %v; want Quarantined and times in order", s, r, err)
	}
	if obs, err := F04(out); err != nil || len(obs) != 1 || obs[0].Kind != "cooling-inbound" {
		t.Errorf("F04() of f04lab.sh's run = %+v, %v; want cooling-inbound", obs, err)
	}
}

// A call that fails ends f04lab.sh before relay-1's delete, and the
// runner voids a run whose driver failed.
func TestF04LabCallFails(t *testing.T) {
	if _, calls, err := runF04Lab(t, "1"); err == nil || !strings.Contains(calls, "g0run lab m01") || strings.Contains(calls, "delete -n voip-ns1 pod/relay-1") {
		t.Errorf("f04lab.sh with a failed call: %v, want an error after the call and relay-1 left; calls:\n%s", err, calls)
	}
}
