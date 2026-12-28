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

// quarantined is the taints of a Quarantined block in its slice.
const quarantined = `[{"key": "dra.voip/state", "value": "Quarantined"}]`

// runF04Lab runs f04lab.sh on a fake lab, whose call ends with status
// callRC. The reads of the slice show the block Serving, then Cooling,
// after relay-1's delete; after the injection the first read fails, and
// the later ones show Cooling, then the taints of end. worker-b's slice has
// a block of the same name. The first read of the BlockQuarantines fails,
// the second gets worker-b's and the third the block's. dra-voip-node's
// log has the time of its read.
func runF04Lab(t *testing.T, callRC, end string) (out, calls string, err error) {
	t.Helper()
	dir := t.TempDir()
	deleted, injected, quarantines := filepath.Join(dir, "deleted"), filepath.Join(dir, "injected"), filepath.Join(dir, "quarantines")
	kubectl := `case "$*" in
*"create -f -") cat >/dev/null ;;
*resourceClaimStatuses*) echo claim-1 ;;
*"resourceclaim -o json claim-1") echo '{"metadata": {"uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"pool": "worker-a", "device": "b1"}]}}}}' ;;
*setauthorities*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*"delete -n voip-ns1 pod/relay-1 --wait=false") touch ` + deleted + ` ;;
*"get resourceslices -o json")
  s='[{"key": "dra.voip/state", "value": "Serving"}]' cooling='[{"key": "dra.voip/state", "value": "Cooling"}]'
  if [ -e ` + injected + ` ]; then
    echo >>` + injected + `
    case $(wc -l <` + injected + `) in 1) exit 1 ;; 2) s=$cooling ;; *) s='` + end + `' ;; esac
  elif [ -e ` + deleted + ` ]; then
    echo >>` + deleted + `
    [ "$(wc -l <` + deleted + `)" = 1 ] || s=$cooling
  fi
  echo '{"items": [{"spec": {"nodeName": "worker-b", "devices": [{"name": "b1"}]}}, {"spec": {"nodeName": "worker-a", "devices": [{"name": "b1", "taints": '"$s"'}]}}]}' ;;
*"get blockquarantines -o json")
  echo >>` + quarantines + `
  case $(wc -l <` + quarantines + `) in
  1) exit 1 ;;
  2) echo '{"items": [{"spec": {"node": "worker-b", "block": "b1", "reason": "CoolingInbound"}}]}' ;;
  *) echo '{"items": [{"spec": {"node": "worker-a", "block": "b1", "reason": "CoolingInbound"}}]}' ;;
  esac ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*"get deployment -n kamailio kamailio -o json") echo '{"spec": {"template": {"spec": {"containers": [{"args": ["-A", "WITH_STRICT_SOURCE"]}]}}}}' ;;
*"logs -n dra-voip-system pod/node-a --all-containers") echo "log of pod/node-a at $(date +%s%N)" ;;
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
case $3 in
*"nft -f -") cat >>` + log + ` ;;
*"inet f04 seen") n=100 ;;
esac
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
	out, calls, err := runF04Lab(t, "0", quarantined)
	if err != nil {
		t.Fatalf("f04lab.sh: %v", err)
	}
	const read, bqs, counter = "get resourceslices -o json\n", "get blockquarantines -o json\n", "ssh dravoip@10.78.0.11 sudo nft list counter inet dravoip media-b1\n"
	want := []string{"g0run lab m01 -state ", " -out " + out + "/call -lock-fd 3 -g2 " + out + " -g2-mark g3-cooling -duration 20s\n",
		"delete -n voip-ns1 pod/relay-1 --wait=false", read, read, "ssh dravoip@10.78.0.11 sudo nft -f -\n",
		"prerouting priority raw - 2;", "ip daddr 10.77.0.11 udp dport 30002 counter name seen\n", counter,
		"sudo -n ip netns exec dravoip-lab-injector ", "/bin/injector foreign -to 10.77.0.11:30002 -duration 2s -unconnected\n", counter,
		"ssh dravoip@10.78.0.11 sudo nft list counter inet f04 seen\n", "ssh dravoip@10.78.0.11 sudo nft delete table inet f04\n", read, read, read, bqs, bqs, bqs, "logs -n dra-voip-system pod/node-a --all-containers"}
	if !labfake.InOrder(calls, want) {
		t.Errorf("f04lab.sh's calls are not %q in order:\n%s", want, calls)
	}
	for f, want := range map[string]string{"counter-before.txt": "5\n", "counter-after.txt": "105\n", "node-seen.txt": "100\n", "blockquarantines.json": `{"items": [{"spec": {"node": "worker-a", "block": "b1", "reason": "CoolingInbound"}}]}` + "\n"} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", f, b, err, want)
		}
	}
	// The times in the files are those of the slice's read, then one from
	// before the log's read.
	var from, to, record, logged int64
	s, _ := os.ReadFile(filepath.Join(out, "last-state.txt"))
	r, _ := os.ReadFile(filepath.Join(out, "record-read.txt"))
	l, _ := os.ReadFile(filepath.Join(out, "summary", "node-worker-a.log"))
	if _, err := fmt.Sscanf(string(s)+string(r)+string(l), "Quarantined %d %d\n%d\nlog of pod/node-a at %d\n", &from, &to, &record, &logged); err != nil || from > to || to > record || record > logged {
		t.Errorf("last-state.txt = %q, record-read.txt = %q and the log %q, %v; want Quarantined and times in order", s, r, l, err)
	}
	if obs, err := F04(out); err != nil || len(obs) != 1 || obs[0].Kind != "cooling-inbound" {
		t.Errorf("F04() of f04lab.sh's run = %+v, %v; want cooling-inbound", obs, err)
	}
}

// left_cooling fails while the slice of relay-1's node shows the block
// Cooling, and keeps that state. worker-b's block of the same name does
// not count.
func TestF04LibStaysCooling(t *testing.T) {
	const slices = `{"items": [{"spec": {"nodeName": "worker-b", "devices": [{"name": "b1"}]}},
		{"spec": {"nodeName": "worker-a", "devices": [{"name": "b1", "taints": [{"key": "dra.voip/state", "value": "Cooling"}]}]}}]}`
	out := t.TempDir()
	cmd := exec.Command("bash", "-c", `. ./f04lib.sh; get() { printf %s "$slices"; }; kubectl=(get); left_cooling b1`)
	cmd.Env = append(os.Environ(), "out="+out, "worker=worker-a", "slices="+slices)
	if b, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("left_cooling succeeded for a block that is Cooling: %s", b)
	}
	var from, to int64
	b, _ := os.ReadFile(filepath.Join(out, "last-state.txt"))
	if _, err := fmt.Sscanf(string(b), "Cooling %d %d\n", &from, &to); err != nil || from > to {
		t.Errorf("last-state.txt = %q, %v; want Cooling and two times", b, err)
	}
}

// inject deletes its table and fails when the sender fails.
func TestF04LibInjectFails(t *testing.T) {
	cmd := exec.Command("bash", "-e", "-c", `. ./f04lib.sh; node_nft() { [[ $1 != delete ]] || echo "deleted ${*:2}"; echo "packets 3 bytes 4"; }
inject 10.77.0.11 30002 false; echo went on`)
	cmd.Env = append(os.Environ(), "out="+t.TempDir(), "device=b1")
	if b, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(b), "deleted table inet f04\n") || strings.Contains(string(b), "went on") {
		t.Errorf("inject with a sender that failed = %v, output %q; want an error and its table deleted", err, b)
	}
}

// An install with other media settings than the variant's ends f04lab.sh
// before its call.
func TestF04LabMedia(t *testing.T) {
	t.Setenv("F04_MEDIA", "delayed strict")
	if _, calls, err := runF04Lab(t, "0", quarantined); err == nil || !strings.Contains(calls, "pgrep -x rtpengine") || strings.Contains(calls, "g0run lab m01") {
		t.Errorf("f04lab.sh = %v on an install with default learning, want it to fail before the call; calls:\n%s", err, calls)
	}
}

// A call that fails ends f04lab.sh before relay-1's delete, and the
// runner voids a run whose driver failed.
func TestF04LabCallFails(t *testing.T) {
	if _, calls, err := runF04Lab(t, "1", quarantined); err == nil || !strings.Contains(calls, "g0run lab m01") || strings.Contains(calls, "delete -n voip-ns1 pod/relay-1") {
		t.Errorf("f04lab.sh with a failed call: %v, want an error after the call and relay-1 left; calls:\n%s", err, calls)
	}
}

// f04lab.sh ends before it makes relay-1 when the stage has no injector.
func TestF04LabNoInjector(t *testing.T) {
	env, log := labfake.Lab(t, "")
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "f04lab.sh"), t.TempDir())
	cmd.Env = append(os.Environ(), env...)
	b, err := cmd.CombinedOutput()
	calls, _ := os.ReadFile(log)
	if err == nil || !strings.Contains(string(b), "no injector in the stage") || strings.Contains(string(calls), "create") {
		t.Errorf("f04lab.sh without an injector: %v, calls %q\n%s", err, calls, b)
	}
}

// A block whose slice has no taint is Available, and f04lab.sh then does
// not wait for a BlockQuarantine.
func TestF04LabAvailable(t *testing.T) {
	out, calls, err := runF04Lab(t, "0", "[]")
	if err != nil {
		t.Fatalf("f04lab.sh: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "last-state.txt")); !strings.HasPrefix(string(b), "Available ") {
		t.Errorf("last-state.txt = %q, %v; want Available", b, err)
	}
	if n := strings.Count(calls, "get blockquarantines"); n != 2 {
		t.Errorf("f04lab.sh read the BlockQuarantines %d times, want 2, the first of which fails", n)
	}
}
