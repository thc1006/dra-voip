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

package x04

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// ownerships lists the EndpointOwnership of blocks 2 and 1.
var ownerships = func() string {
	ip, eo := "10.77.0.11", v1alpha1.EndpointOwnership{}
	eo.Spec.LocalIP = ip
	eo.Spec.Blocks = []v1alpha1.BlockEntry{{Name: "b-relay-b", AdvertisedIP: ip, MediaFirst: 20004, MediaLast: 20007},
		{Name: "b-relay-a", AdvertisedIP: ip, MediaFirst: 20000, MediaLast: 20003, GateIngress: v1alpha1.ListenerSpec{BindIP: ip, Port: 2000}}}
	b, err := json.Marshal(v1alpha1.EndpointOwnershipList{Items: []v1alpha1.EndpointOwnership{eo}})
	if err != nil {
		panic(err)
	}
	return string(b)
}()

// restartKubectl is the part of the clusters below that row 8 restarts
// dra-voip-node in. FAKE_BOOT is the boot the node's second Pod registers
// in, FAKE_CUT a relay that does not connect to that Pod, and FAKE_UNSEEN
// one that Pod does not accept. FAKE_LOGGED is block 1's state in the
// node's log when read again, which FAKE_NO_LOG=1 fails, and
// FAKE_NOT_READY=1 has a node not Ready.
const restartKubectl = `
  *"wait node --all"*) exit ${FAKE_NOT_READY:-0} ;;
  *"get pod -n dra-voip-system"*"-o name") [ -e "$LAB_STATE/node-deleted" ] && echo pod/node-b || echo pod/node-a ;;
  *"get node worker-a -o jsonpath={.status.nodeInfo.bootID}") echo boot-1 ;;
  *"delete -n dra-voip-system pod/node-a") touch "$LAB_STATE/node-deleted" ;;
  *"logs -n dra-voip-system pod/node-a") [ -z "${FAKE_NO_LOG:-}" ] || exit 1
    [ -z "${FAKE_LOGGED:-}" ] ||
      echo "dravoip-event {\"kind\": \"block-state\", \"boottime\": 9, \"data\": {\"block\": \"b-relay-a\", \"to\": \"$FAKE_LOGGED\"}}" ;;
  *"logs -n dra-voip-system pod/node-b") echo "dravoip-event {\"kind\": \"register-result\", \"bootID\": \"${FAKE_BOOT:-boot-1}\", \"data\": {}}" ;;
  *"logs -f -n dra-voip-system pod/node-b") for r in relay-a relay-b; do
      [ "$r" = "${FAKE_UNSEEN:-}" ] || echo "dravoip-event {\"kind\": \"relay-connected\", \"data\": {\"claim\": \"u-$r\"}}"; done ;;
  *"pod relay-a -o jsonpath={.status.containerStatuses"*) echo containerd://ca ;;
  *"pod relay-b -o jsonpath={.status.containerStatuses"*) echo containerd://cb ;;
  *"logs -f -n voip-ns"*" -c relay") echo 'level=INFO msg="connected to dra-voip-node"'
    until [ -e "$LAB_STATE/node-deleted" ]; do sleep 0.02; done
    case "$*" in *" ${FAKE_CUT:-none} "*) ;; *) echo 'level=INFO msg="connected to dra-voip-node"' ;; esac ;;`

// fakeKubectl answers the reads of the driver's functions on the fake
// lab; FAKE_FAIL fails the lists, FAKE_PLACED places relay-c, FAKE_WHY
// says why it is not, FAKE_PHASE is the RelayEpochs' phase,
// FAKE_POD_PHASE relay-a's Pod's, FAKE_NOT_CANDIDATE leaves relay-c's
// set out, FAKE_WATCH keeps the watches running, and FAKE_C_READY=never
// or late fails each or the first wait for relay-c's Pod.
var fakeKubectl = `case "$*" in` + restartKubectl + `
  *"pod/relay-c --timeout="*) case ${FAKE_C_READY:-} in
      never) exit 1 ;;
      late) [ -e "$LAB_STATE/c-waited" ] || { touch "$LAB_STATE/c-waited"; exit 1; } ;;
    esac ;;
  *"--watch"*) [ -z "${FAKE_WATCH:-}" ] || exec sleep 60 ;;
  *"get resourceclaims,setauthorities -A -o json") [ -z "${FAKE_FAIL:-}" ] || exit 1; echo '{"items": []}' ;;
  *"get relayepochs -o json") for c in a b c; do echo "{\"spec\": {\"claimUID\": \"u-relay-$c\", \"epoch\": \"e$c\"},
    \"status\": {\"node\": {\"phase\": \"${FAKE_PHASE:-Draining}\"}}}"; done | jq -s '{items: .}' ;;
  *"get setauthorities -o json") [ -n "${FAKE_NOT_CANDIDATE:-}" ] && echo '{"items": []}' ||
    echo '{"items": [{"spec": {"claimUID": "u-relay-c", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
  *"-o jsonpath={.metadata.uid}") echo pa ;;
  *"get endpointownerships -o json") echo '` + ownerships + `' ;;
  *"pod relay-a -o jsonpath={.status.phase}") echo "${FAKE_POD_PHASE-Succeeded}" ;;
  *"auth whoami"*) echo admin ;;
  *"create -f -") cat >>"$LAB_STATE/calls" ;;
  *"delete -n voip-ns1 pod relay-a --wait=false --ignore-not-found") touch "$LAB_STATE/deleted" ;;
  *"get -n voip-ns1 pod relay-a -o name") [ ! -e "$LAB_STATE/deleted" ] ;;
  *"get -n voip-ns2 pod relay-c -o json") [ -n "${FAKE_PLACED:-}" ] && echo '{"spec": {"nodeName": "worker-a"}}' ||
    echo "{\"spec\": {}, \"status\": {\"conditions\": [{\"type\": \"PodScheduled\", \"reason\": \"Unschedulable\",
      \"message\": \"0/3 nodes: ${FAKE_WHY:-cannot allocate all claims}\"}]}}" ;;
  *" -o json") echo '{"items": []}' ;;
esac`

// fakeSipcase does the steps of -a's script as sipcase lab's UAs do: each
// waits for its trigger, then has a 200 in the caller's live steps.jsonl,
// which goes to both UAs' out at the end. A step is in calls before its
// 200 lets the driver go on. FAKE_CALL is call c's Call-ID, FAKE_STUCK a
// step it never ends, as CALL-STEP, FAKE_LINGER keeps it running after the
// last, and FAKE_EXIT is its exit status. The callee's last packet has SSRC
// 7 and goes to FAKE_TO, unless FAKE_NO_RTP. FAKE_DEAF_CALL ignores TERM.
const fakeSipcase = `#!/bin/bash
echo "sipcase $*" >>"$LAB_STATE/calls"
trap 'echo "sipcase stopped $name" >>"$LAB_STATE/calls"; exit 1' TERM
[[ -z ${FAKE_DEAF_CALL:-} ]] || trap '' TERM
declare -A f=()
while (($# > 1)); do [[ $1 != -* ]] || f[$1]=$2; shift; done
out=${f[-out]} name=${f[-out]##*/} ua=${f[-a-ua]}
call=call-$name
[[ $name != c ]] || call=${FAKE_CALL-call-c}
mkdir -p "$out/triggers" "$out/live/$ua" "$out/$ua/out" "$out/${f[-b-ua]}/out"
while read -r id file; do
  until [[ $name-$id != "${FAKE_STUCK:-}" && ( -z $file || $file == /triggers/* && -e $out$file ) ]]; do sleep 0.02; done
  echo "sipcase $name $id" >>"$LAB_STATE/calls"
  jq -nc --arg id "$id" --arg call "$call" '{id: $id, result: "SIP/2.0 200 OK"} | if .id == "invite" then .callID = $call else . end' >>"$out/live/$ua/steps.jsonl"
done < <(jq -r '.[] | "\(.id) \(.file // "")"' "${f[-a]}")
while [[ -n ${FAKE_LINGER:-} ]]; do sleep 0.02; done
for u in "$ua" "${f[-b-ua]}"; do cp "$out/live/$ua/steps.jsonl" "$out/$u/out"; done
[[ -n ${FAKE_NO_RTP:-} ]] || printf '2026-12-25T00:00:00Z\t10.77.0.22:4000\t%s\t7\t%s\t15840\t0\tfalse\tsum\n' "${FAKE_TO:-10.77.0.11:20002}" "${FAKE_SEQ:-99}" >"$out/${f[-b-ua]}/out/rtp-out.tsv"
[[ -e $out/${f[-b-ua]}/out/rtp-out.tsv ]] || : >"$out/${f[-b-ua]}/out/rtp-out.tsv"
exit "${FAKE_EXIT:-0}"
`

// writeStage writes the stage's x04, labcap and sipcase, which log to
// calls.
func writeStage(t *testing.T, lab []string, calls string) {
	t.Helper()
	for _, e := range lab {
		if stage, ok := strings.CutPrefix(e, "STAGE="); ok {
			labfake.WriteFiles(t, map[string]string{filepath.Join(stage, "bin", "x04"): "#!/bin/sh\necho \"x04 $*\" >>" + calls + `
case $1 in steps) [ "$2" != hold ] || exit 2; printf '%s\n' $FAKE_STEPS ;; uas) printf '%s\n' "$2-1" "$2-2" ;; guard) cat >/dev/null; exit ${FAKE_GUARD:-0} ;; esac
`, filepath.Join(stage, "bin", "labcap"): "#!/bin/bash\ntrap 'echo \"labcap stopped\" >>" + calls + `; kill $!; exit 1' TERM
echo "labcap $*" >>` + calls + `
[ -n "${FAKE_NO_READY:-}" ] || { mkdir -p "$4/capture" && : >"$4/capture/ready"; }
/bin/sleep 60 & wait
`, filepath.Join(stage, "bin", "sipcase"): fakeSipcase})
		}
	}
}

// driver runs script in bash on the fake lab after sourcing workerdrv.sh
// and x04lib.sh, with stubs of g2_relay and claim (FAKE_C is relay-c's
// block), a short sleep, and a stage whose x04 prints the steps
// FAKE_STEPS and whose sipcase is fakeSipcase. It returns the fake lab's
// log of calls, OUT_DIR and whether the script succeeded.
func driver(t *testing.T, script string, env ...string) (calls, out string, ok bool) {
	t.Helper()
	lab, calls := labfake.Lab(t, fakeKubectl)
	writeStage(t, lab, calls)
	out = t.TempDir()
	cmd := exec.Command("bash", "-c", `set -o errexit -o nounset -o pipefail
. test/e2e/g2/workerdrv.sh "$1"
. test/e2e/g2/x04lib.sh
calls=$LAB_STATE/calls
g2_relay() { echo "g2_relay $*" >>"$calls"; declare -gA uids; uids[$2]=u-$2; }
claim() {
  local d=${FAKE_DEVICE:-b-$2}
  [[ $2 != relay-c ]] || d=${FAKE_C:-b-relay-a}
  if [[ $2 == relay-c && -n ${FAKE_C_LATE:-} && ! -e $LAB_STATE/c-read ]]; then
    touch "$LAB_STATE/c-read"
    echo '{}'
    return
  fi
  echo "{\"metadata\": {\"uid\": \"u-$2\"}, \"status\": {\"allocation\": {\"devices\": {\"results\": [{\"device\": \"$d\"}]}}}}"
}
sleep() { command sleep 0.05; }
drv_up
`+script, "x04", out)
	cmd.Dir = "../../../.."
	cmd.Env = slices.Concat(os.Environ(), lab, []string{"FAKE_STEPS=0"}, env)
	b, err := cmd.CombinedOutput()
	t.Logf("%s", b)
	c, _ := os.ReadFile(calls)
	return string(c), out, err == nil
}

func TestX04List(t *testing.T) {
	_, out, ok := driver(t, "x04_list; FAKE_FAIL=1 x04_list; x04_list")
	lists, _ := os.ReadFile(filepath.Join(out, "lists.jsonl"))
	beats, _ := os.ReadFile(filepath.Join(out, "heartbeat.txt"))
	if !ok || string(lists) != "{\"items\":[]}\n{\"items\":[]}\n" || strings.Count(string(beats), "\n") != 2 {
		t.Errorf("x04_list three times, the second failing: ok %t, lists %q, beats %q; want two of each", ok, lists, beats)
	}
}

func TestX04Watch(t *testing.T) {
	// The lists go on in the background.
	calls, _, ok := driver(t, `x04_watch; try_await 30 test -s "$out/heartbeat.txt"; end_watches`)
	if !ok {
		t.Errorf("x04_watch failed, calls\n%s", calls)
	}
	// The watches start in the background, in any order.
	for _, w := range []string{"resourceclaims -A", "pods -n voip-ns1", "pods -n voip-ns2", "setauthorities", "relayepochs",
		"relaydrains", "blockquarantines", "events -A"} {
		if want := "get " + w + " --watch --output-watch-events -o json\n"; !strings.Contains(calls, want) {
			t.Errorf("x04_watch calls\n%s\nwant %q", calls, want)
		}
	}
}

func TestX04Lab(t *testing.T) {
	// $out has capture/ready from driver's drv_up. In a directory of its
	// own, x04lab.sh waits for its own labcap.
	calls, out, ok := driver(t, `mkdir "$out/lab"; X04_VARIANT=main test/e2e/g2/x04lab.sh "$out/lab"`)
	out = filepath.Join(out, "lab")
	log, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
	want := []string{"x04 steps main", "get endpointownerships -o json", "labcap -state /", " -out " + out + " -relays " + out + "/endpointownerships.json -ssh /",
		"/builds/b1/ssh\n", "get resourceslices -o json", "labcap stopped", "journalctl -k --since @", "ps -ww -o pid,lstart,args -C qemu-system-x86"}
	if _, err := os.Stat(filepath.Join(out, "node-worker-a-node-a.log")); !ok || err != nil || !labfake.InOrder(calls, want) ||
		!labfake.InOrder(string(log), []string{"row 0", "done"}) {
		t.Errorf("x04lab.sh main: ok %t, node log %v, calls\n%s\nsteps\n%s\nwant calls %q, steps row 0 and done", ok, err, calls, log, want)
	}
	if calls, _, ok := driver(t, `X04_VARIANT=hold test/e2e/g2/x04lab.sh "$out"`); ok || strings.Contains(calls, "resourceslices") {
		t.Errorf("x04lab.sh hold succeeded or ran a step, calls\n%s", calls)
	}
}

// Only a formal run, or a check that asks for it, has netem, on what x04 uas
// prints for the variant.
func TestX04LabNetem(t *testing.T) {
	for _, tc := range []struct{ env, want string }{
		{"X04_VARIANT=replay G3_PURPOSE=formal", "/ssh -netem replay-1,replay-2\n"},
		{"X04_VARIANT=main G3_PURPOSE=check X04_NETEM=1", "/ssh -netem main-1,main-2\n"},
		{"X04_VARIANT=main G3_PURPOSE=check", "/ssh\n"},
	} {
		calls, _, ok := driver(t, `mkdir "$out/lab"; `+tc.env+` test/e2e/g2/x04lab.sh "$out/lab"`)
		if !ok || !strings.Contains(calls, tc.want) || strings.Contains(calls, "netem") != strings.Contains(tc.want, "netem") {
			t.Errorf("%s: ok %t, calls\n%s\nwant labcap's end %q", tc.env, ok, calls, tc.want)
		}
	}
}

func TestX04Capture(t *testing.T) {
	calls, out, ok := driver(t, `echo listening >>"$calls"`)
	exit, _ := os.ReadFile(filepath.Join(out, "labcap.exit"))
	want := []string{"labcap -state /", " -out " + out + " -relays " + out + "/endpointownerships.json -ssh /", "listening", "labcap stopped"}
	if !ok || !labfake.InOrder(calls, want) || string(exit) != "1\n" {
		t.Errorf("drv_up: ok %t, labcap.exit %q, calls\n%s\nwant in order %q and exit 1", ok, exit, calls, want)
	}
	// In 3 s labcap has long been able to take the TERM.
	calls, _, ok = driver(t, `echo listening >>"$calls"`, "FAKE_NO_READY=1", "LABCAP_WAIT=3")
	if ok || strings.Contains(calls, "listening") || !strings.Contains(calls, "labcap stopped") {
		t.Errorf("drv_up with no capture ready: ok %t, calls\n%s\nwant a failure and labcap stopped", ok, calls)
	}
}

func TestX04Rows(t *testing.T) {
	for _, tc := range []struct {
		name, steps string
		hold        bool
	}{{"with a hold", "0 1 2 7 8 9 10", true}, {"without", "0 1 2 10", false}} {
		t.Run(tc.name, func(t *testing.T) {
			calls, out, ok := driver(t, `steps=(`+tc.steps+`); row_1; row_2; row_3; row_4; echo "row 1 $a_claim $a_epoch $block1" >>"$calls"`)
			guard, _ := os.ReadFile(filepath.Join(out, "guard-a.txt"))
			want := []string{"g2_relay voip-ns1 relay-a \n", "x04 guard u-relay-a ea",
				"sipcase lab -ssh /", "/builds/b1/ssh -sipua /", "/bin/sipua -out " + out + "/calls/a -a " + out + "/calls/a/script.json -a-ua ua-a -b-ua ua-b -run 2",
				"Z-000a -limit 30m\n", "sipcase a invite\n", "g2_relay voip-ns2 relay-b \n", "g2_relay voip-ns2 relay-c  nowait",
				"get -n voip-ns2 pod relay-c -o json", "row 1 u-relay-a ea b-relay-a"}
			script, _ := os.ReadFile(filepath.Join(out, "calls", "a", "script.json"))
			if !ok || !labfake.InOrder(calls, want) || strings.Contains(string(script), `"file": "/triggers/hold"`) != tc.hold || string(guard) != "held\n" {
				t.Errorf("rows 1 to 4: ok %t, guard-a.txt %q, calls\n%s\nwant in order %q, a hold %t", ok, guard, calls, want, tc.hold)
			}
		})
	}
}

func TestX04RowsFail(t *testing.T) {
	for _, tc := range []struct{ name, script, env string }{
		{"C placed", "row_4", "FAKE_PLACED=1"},
		{"C not placed for another reason", "row_4", "FAKE_WHY=untolerated taint"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if calls, _, ok := driver(t, tc.script, tc.env, "X04_CAP=0"); ok {
				t.Errorf("%s succeeded, calls\n%s", tc.script, calls)
			}
		})
	}
	if calls, _, ok := driver(t, "row_4", "FAKE_C_LATE=1"); !ok {
		t.Errorf("row 4 failed when C's claim came a moment after its Pod, calls\n%s", calls)
	}
	calls, out, ok := driver(t, "steps=(); row_1; row_2", "FAKE_GUARD=1", "X04_CAP=5")
	guard, _ := os.ReadFile(filepath.Join(out, "guard-a.txt"))
	if !ok || !strings.HasSuffix(string(guard), "timeout\n") || !strings.Contains(calls, "sipcase a invite") {
		t.Errorf("row 2 with a guard that does not hold: ok %t, guard-a.txt %q, calls\n%s\nwant the call placed and timeout", ok, guard, calls)
	}
}

func TestSeen(t *testing.T) {
	_, _, ok := driver(t, `printf '%s\n' 'level=INFO msg=x' 'dravoip-event {"kind": "block-state", "data": {"block": "b-1", "to": "Cleaning"}}' >"$out/node-worker-a-p.log"
seen 'any(.[]; .kind == "block-state" and .data.block == $b and .data.to == "Cleaning")' --arg b b-1
! seen 'any(.[]; .kind == "block-state" and .data.block == $b and .data.to == "Available")' --arg b b-1`)
	if !ok {
		t.Error("seen did not find block-state b-1 Cleaning, or found Available")
	}
	// node_seen's second copy of the log adds none.
	if _, _, ok := driver(t, nodeLog("Cleaning", "Cooling")+`cp "$out/node-worker-a-p.log" "$out/node-worker-a-p-again.log"; seen 'length == 2'`); !ok {
		t.Error("seen counted a line of the log that was read again twice")
	}
}

// nodeLog writes the node's log with block b-relay-a's states, one a line
// in order.
func nodeLog(states ...string) string {
	s := `printf '%s\n'`
	for i, st := range states {
		s += fmt.Sprintf(` 'dravoip-event {"seq": %d, "process": "p", "bootID": "b", "kind": "block-state", "boottime": %d, "data": {"block": "b-relay-a", "to": "%s"}}'`, i+1, i, st)
	}
	return s + ` >"$out/node-worker-a-p.log"; `
}

// prepared adds A's Prepare to nodeLog's, and loggedLater a later state.
const prepared = `echo 'dravoip-event {"seq": 50, "process": "p", "bootID": "b", "kind": "prepare-result", "boottime": 50, "data": {"claim": "u-relay-a", "cdiID": "x"}}' >>"$out/node-worker-a-p.log"; `

func loggedLater(state string) string {
	return `echo 'dravoip-event {"seq": 60, "process": "p", "bootID": "b", "kind": "block-state", "boottime": 60, "data": {"block": "b-relay-a", "to": "` + state + `"}}' >>"$out/node-worker-a-p.log"; `
}

// identSh stubs node_sh to log the last line of its script, which
// calls relay_ident, and print it with before or after, as the node's
// Pod was deleted or not. It fails unless the script starts with
// relay_ident's definition, or when FAKE_NO_IDENT names the container.
const identSh = `node_sh() {
  local id=${2##*$'\n'}
  echo "node_sh $1: $id" >>"$calls"
  [[ $2 == "$(declare -f relay_ident)"* && $id != "relay_ident ${FAKE_NO_IDENT:-}" ]] || return 1
  if [[ -e $LAB_STATE/node-deleted ]]; then echo "$id after"; else echo "$id before"; fi
}
`

// TestX04Calls places calls a and b as rows 2 and 6 do, and ends them.
func TestX04Calls(t *testing.T) {
	const script = `[{"id": "invite"}, {"id": "bye", "file": "/triggers/bye"}]`
	two := "call_start a ua-a ua-b '" + script + "'; try_await 0 call_done a bye && exit 1; try_await 5 call_done a invite || exit 1; " +
		"call_start b ua-c ua-d '" + script + "'; try_await 5 call_done b invite || exit 1; call_file a bye; call_end a; "
	calls, out, ok := driver(t, two+`echo "a over" >>"$calls"`, "FAKE_EXIT=3")
	if want := []string{"sipcase a invite\n", "sipcase b invite\n", "sipcase a bye\n", "a over\n", "sipcase stopped b\n"}; !ok || !labfake.InOrder(calls, want) || strings.Contains(calls, "sipcase stopped a") {
		t.Errorf("calls a and b: ok %t, calls\n%s\nwant in order %q", ok, calls, want)
	}
	if exit, _ := os.ReadFile(filepath.Join(out, "calls", "a", "exit")); string(exit) != "3\n" {
		t.Errorf("calls/a/exit is %q, want 3", exit)
	}
	for _, d := range []string{"a-caller", "a-callee"} {
		if _, err := os.Stat(filepath.Join(out, "ua", d, "steps.jsonl")); err != nil {
			t.Error(err)
		}
	}
	calls, _, ok = driver(t, "cap=0; "+two+`echo "a over" >>"$calls"`, "FAKE_LINGER=1")
	if ok || strings.Contains(calls, "a over") || !strings.Contains(calls, "sipcase stopped a") || !strings.Contains(calls, "sipcase stopped b") {
		t.Errorf("call a's UAs do not end: ok %t, calls\n%s\nwant a failure and both calls stopped", ok, calls)
	}
}

// A step that got no 2xx is not done.
func TestCallDone(t *testing.T) {
	for result, want := range map[string]bool{"SIP/2.0 200 OK": true, "SIP/2.0 202 Accepted": true, "SIP/2.0 486 Busy Here": false, "canceled": false} {
		script := fmt.Sprintf(`mkdir -p "$out/calls/a/live/ua-a"; echo '{"id": "invite", "result": %q}' >"$out/calls/a/live/ua-a/steps.jsonl"; call_done a invite`, result)
		if _, _, ok := driver(t, script); ok != want {
			t.Errorf("call_done of a step that ended with %q: %t, want %t", result, ok, want)
		}
	}
}

func TestX04RowsRestart(t *testing.T) {
	calls, out, ok := driver(t, identSh+"steps=(7); row_1; row_2; row_3; row_7; row_8; row_9")
	want := []string{"sipcase a hold\n", "node_sh worker-a: relay_ident ca\n", "node_sh worker-a: relay_ident cb\n",
		"delete -n dra-voip-system pod/node-a", "logs -n dra-voip-system pod/node-b\n", "node_sh worker-a: relay_ident ca\n", "node_sh worker-a: relay_ident cb\n",
		"sipcase a resume\n", "sipcase stopped a\n"}
	if !ok || !labfake.InOrder(calls, want) || !strings.Contains(calls, "logs -f -n dra-voip-system pod/node-b\n") {
		t.Errorf("rows 7 to 9: ok %t, calls\n%s\nwant in order %q and the new Pod's log streamed", ok, calls, want)
	}
	for f, w := range map[string]string{"before-relay-a": "relay_ident ca before\n", "after-relay-a": "relay_ident ca after\n",
		"before-relay-b": "relay_ident cb before\n", "after-relay-b": "relay_ident cb after\n"} {
		if b, _ := os.ReadFile(filepath.Join(out, "identity-"+f+".txt")); string(b) != w {
			t.Errorf("identity-%s.txt is %q, want %q", f, b, w)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(out, "log-relay-b.log")); strings.Count(string(b), "connected to dra-voip-node") != 2 {
		t.Errorf("log-relay-b.log is %q, want both connections", b)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "steps.txt")); strings.Contains(string(b), "was not back") {
		t.Errorf("steps.txt says a relay was not back:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(out, "state-restarted.db")); err != nil {
		t.Error(err)
	}
	// A relay still cut off is the judges' to weigh.
	for _, env := range []string{"FAKE_CUT=relay-b", "FAKE_UNSEEN=relay-b"} {
		calls, out, ok = driver(t, identSh+"steps=(7); row_1; row_2; row_3; row_7; cap=3; row_8; cap=60; row_9", env)
		if b, _ := os.ReadFile(filepath.Join(out, "steps.txt")); !ok || !strings.Contains(calls, "sipcase a resume\n") ||
			!strings.Contains(string(b), "relay-b was not back at the new node") || strings.Contains(string(b), "relay-a was not back") {
			t.Errorf("row 8 with %s: ok %t, steps\n%s\nwant it noted for B alone, and call a resumed", env, ok, b)
		}
	}
	_, out, ok = driver(t, identSh+"row_1; row_3; row_8", "FAKE_NO_IDENT=cb")
	files, _ := filepath.Glob(filepath.Join(out, "identity-*"))
	if !ok || len(files) != 2 || !strings.HasSuffix(files[0], "identity-after-relay-a.txt") || !strings.HasSuffix(files[1], "identity-before-relay-a.txt") {
		t.Errorf("row 8 with B's identity unreadable: ok %t, files %q, want A's two files only", ok, files)
	}
	calls, _, ok = driver(t, identSh+"row_1; row_3; cap=1; row_8; row_9", "FAKE_BOOT=boot-2")
	if ok || strings.Contains(calls, "resume") {
		t.Errorf("rows 8 and 9 with the node back in another boot: ok %t, calls\n%s\nwant a failure before the resume", ok, calls)
	}
}

// TestX04Ident runs relay_ident on TestX04IdentRelay's process, with
// crictl stubbed to print its PID, a PID no process has, 0, or to fail.
func TestX04Ident(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatal(err)
	}
	rtp := filepath.Join(t.TempDir(), "rtpengine")
	if err := os.WriteFile(rtp, b, 0o755); err != nil {
		t.Fatal(err)
	}
	// Another UDP socket of the net namespace is not the relay's.
	other, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	relay := exec.Command(os.Args[0], "-test.run=^TestX04IdentRelay$")
	relay.Env = append(os.Environ(), "X04_IDENT_RTPENGINE="+rtp)
	relay.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// The relay ends when this process closes its stdin.
	if _, err := relay.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := relay.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-relay.Process.Pid, syscall.SIGKILL)
		_ = relay.Wait()
	})
	p := strconv.Itoa(relay.Process.Pid)
	var child, sock string
	found := func() bool {
		b, _ := exec.Command("pgrep", "-P", p).Output()
		kids := strings.Fields(string(b))
		fds, _ := filepath.Glob("/proc/" + p + "/fd/*")
		for _, fd := range fds {
			if l, _ := os.Readlink(fd); strings.HasPrefix(l, "socket:[") {
				sock = strings.Trim(l, "socket:[]")
			}
		}
		for _, k := range kids {
			if comm, _ := os.ReadFile("/proc/" + k + "/comm"); string(comm) == "rtpengine\n" {
				child = k
			}
		}
		return len(kids) == 2 && child != "" && sock != ""
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	end := time.After(5 * time.Second)
	for !found() {
		select {
		case <-tick.C:
		case <-end:
			t.Fatalf("relay %s: rtpengine %q, socket %q after 5 s; want both and one more child", p, child, sock)
		}
	}
	// A kernel without CONFIG_PROC_CHILDREN has no such file.
	lead, err := os.ReadFile("/proc/" + p + "/task/" + p + "/children")
	noChildren := os.IsNotExist(err)
	if err != nil && !noChildren {
		t.Fatal(err)
	}
	if slices.Contains(strings.Fields(string(lead)), child) {
		t.Fatalf("relay %s: rtpengine %s is a child of the main thread; want another thread", p, child)
	}
	ticks := func(p string) string {
		b, _ := os.ReadFile("/proc/" + p + "/stat")
		_, after, _ := bytes.Cut(b, []byte(") "))
		return strings.Fields(string(after))[19]
	}
	stub := ""
	ident := func(id string) (string, error) {
		cmd := exec.Command("bash", "-c", stub+`. hack/lab/relayident.sh
crictl() { case $6 in gone) echo 999999999 ;; exited) echo 0 ;; fail) return 1 ;; *) echo "$0" ;; esac; }
relay_ident "$1"`, p, id)
		cmd.Dir = "../../../.."
		b, err := cmd.Output()
		return string(b), err
	}
	if noChildren {
		if got, err := ident("c1"); err == nil {
			t.Errorf("relay_ident on a kernel without children files: %q, want an error", got)
		}
		// pgrep gives what the files of all threads would hold.
		stub = `cat() { [[ $* == "/proc/$0/task/*/children" ]] && pgrep -P "$0"; }
`
	}
	want := fmt.Sprintf("relay %s %s\nrtpengine %s %s\ngate %s\n", p, ticks(p), child, ticks(child), sock)
	for _, tc := range []struct{ id, want string }{{"c1", want}, {"gone", "relay exited\n"}, {"exited", "relay exited\n"}} {
		if got, err := ident(tc.id); err != nil || got != tc.want {
			t.Errorf("relay_ident %s: %q, %v, want %q", tc.id, got, err, tc.want)
		}
	}
	if got, err := ident("fail"); err == nil {
		t.Errorf("relay_ident with crictl failing: %q, want an error", got)
	}
}

// relay_ident finds a gate that only one of its three reads of the UDP
// table lists.
func TestX04IdentReads(t *testing.T) {
	sh, err := os.ReadFile("../../../../hack/lab/relayident.sh")
	if err != nil {
		t.Fatal(err)
	}
	for listed := 1; listed <= 3; listed++ {
		dir := t.TempDir()
		p := filepath.Join(dir, "7")
		files := map[string]string{
			"stat":            "7 (voip-relay) S" + strings.Repeat(" 0", 18) + " 99 0\n",
			"task/7/children": "",
		}
		for i := 1; i <= 3; i++ {
			inode := 5
			if i == listed {
				inode = 4242
			}
			files[fmt.Sprintf("net/udp.%d", i)] = fmt.Sprintf("1: 0100007F:61A9 00000000:0000 07 0:0 00:0 0 0 0 %d 2\n", inode)
		}
		for name, s := range files {
			f := filepath.Join(p, name)
			if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Mkdir(filepath.Join(p, "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("socket:[4242]", filepath.Join(p, "fd/3")); err != nil {
			t.Fatal(err)
		}
		// The table changes when the loop over one read of it ends.
		cmd := exec.Command("bash", "-c", strings.ReplaceAll(string(sh), "/proc/", dir+"/")+`
crictl() { echo 7; }
n=1
next() { if [[ -e $0/udp.$n ]]; then mv "$0/udp.$n" "$0/udp"; fi; n=$((n + 1)); }
read() { builtin read "$@" || { next; return 1; }; }
next
relay_ident c1`, filepath.Join(p, "net"))
		b, err := cmd.CombinedOutput()
		if want := "relay 7 99\ngate 4242\n"; err != nil || string(b) != want {
			t.Errorf("gate in read %d only: %q, %v, want %q", listed, b, err, want)
		}
	}
}

// TestX04IdentRelay is TestX04Ident's relay when X04_IDENT_RTPENGINE
// names rtpengine: it holds a UDP socket and starts rtpengine from a
// thread other than the main one, and sleep.
func TestX04IdentRelay(t *testing.T) {
	rtp := os.Getenv("X04_IDENT_RTPENGINE")
	if rtp == "" {
		t.Skip("TestX04Ident runs it")
	}
	gate, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Close() }()
	// A second descriptor of the socket gives no second gate line.
	dup, err := gate.(*net.UDPConn).File()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dup.Close() }()
	errs := make(chan error, 2)
	start := func(name string) { errs <- exec.Command(name, "60").Start() }
	// No other goroutine runs on this thread while it is locked.
	runtime.LockOSThread()
	self, err := os.Readlink("/proc/thread-self")
	if err != nil {
		t.Fatal(err)
	}
	if pid := strconv.Itoa(os.Getpid()); self == pid+"/task/"+pid {
		go start(rtp)
	} else {
		start(rtp)
	}
	start("sleep")
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// journalSh stubs node_sh to log its call and print "journal SCRIPT",
// unless FAKE_NO_JOURNAL names the claim in SCRIPT.
const journalSh = `node_sh() {
  echo "node_sh $1: $2" >>"$calls"
  [[ -z ${FAKE_NO_JOURNAL:-} || $2 != *"/$FAKE_NO_JOURNAL/"* ]] || return 1
  echo "journal $2"
}
`

func TestX04RowsEnd(t *testing.T) {
	calls, out, ok := driver(t, journalSh+"steps=(); row_1; row_2; row_3; row_5; row_6; row_10; row_11; "+nodeLog("Available", "Cleaning", "Cooling", "Available")+
		"row_12; row_13; row_14")
	j, _ := os.ReadFile(filepath.Join(out, "journal-worker-a-u-relay-a.ng.journal"))
	want := []string{"create -f -", `"uid": "pa"`, `"requester": "admin"`, "x04 guard u-relay-b eb", "/calls/b/script.json -a-ua ua-c -b-ua ua-d -run 2",
		"Z-000b -limit 30m -beside 2", "Z-000a\n", "sipcase b invite\n", "sipcase a bye\n", "node_sh worker-a: cat /var/lib/dra-voip/journal/u-relay-a/ng.journal\n",
		"delete -n voip-ns1 pod relay-a --wait=false", "get -n voip-ns1 pod relay-a -o name"}
	if !ok || !labfake.InOrder(calls, want) || string(j) != "journal cat /var/lib/dra-voip/journal/u-relay-a/ng.journal\n" {
		t.Errorf("rows 5, 6 and 10 to 14: ok %t, A's journal %q, calls\n%s\nwant in order %q and A's journal", ok, j, calls, want)
	}
	calls, out, ok = driver(t, journalSh+"row_1; "+nodeLog("Cleaning", "Available")+"row_14", "FAKE_NO_JOURNAL=u-relay-a")
	if _, err := os.Stat(filepath.Join(out, "journal-worker-a-u-relay-a.ng.journal")); !ok || err == nil || !strings.Contains(calls, "delete -n voip-ns1 pod relay-a") {
		t.Errorf("row 14 with A's journal unreadable: ok %t, journal file %v, calls\n%s\nwant no file and the Pod deleted", ok, err, calls)
	}
	// voip-controller deleted the Pod first: its phase reads empty.
	if calls, _, ok = driver(t, journalSh+"row_1; "+nodeLog("Cleaning", "Available")+"row_14", "FAKE_POD_PHASE=", "X04_CAP=0"); !ok {
		t.Errorf("row 14 with A's Pod gone failed, calls\n%s", calls)
	}
}

// Relay B may be past Draining when the driver looks, but only when it
// has no call.
func TestX04Drained(t *testing.T) {
	for _, tc := range []struct {
		script, phase string
		missed        bool
	}{
		{"row_5", "Draining", false}, {"row_5", "DrainComplete", true}, {"row_5", "Ended", true},
		{"up=(c b); row_18", "Draining", false}, {"up=(c b); row_18", "DrainComplete", true}, {"up=(c b); row_18", "Ended", true},
		{"row_18", "Draining", false}, {"row_18", "DrainComplete", false}, {"row_18", "Ended", false}, {"row_18", "Serving", true},
	} {
		_, out, ok := driver(t, "row_1; row_3; "+tc.script, "FAKE_PHASE="+tc.phase, "X04_CAP=0")
		if missed, _ := os.ReadFile(filepath.Join(out, "missed.txt")); !ok || strings.Contains(string(missed), "is not Draining") != tc.missed {
			t.Errorf("%s with the relay %s: ok %t, missed.txt %q; want a miss: %t", tc.script, tc.phase, ok, missed, tc.missed)
		}
	}
}

// A sample that worker-a did not give is said to be missing, whether its
// first or its second reading failed.
func TestX04SampleMissing(t *testing.T) {
	for _, fails := range []string{"cut", "*cdi*"} {
		_, out, ok := driver(t, `c_waits=c; state_db() { :; }; node_sh() { [[ $2 != `+fails+`* ]] && echo 1; }; node_sample held`)
		steps, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
		if !ok || !strings.Contains(string(steps), "refused/held.json was not written") {
			t.Errorf("a sample whose %s failed: ok %t, steps.txt %q; want it said", fails, ok, steps)
		}
	}
}

// TestX04RowsMissed wants the driver to end in order, with the reason in
// missed.txt and no later step, when the product does not do its part,
// and to fail when a node is not Ready.
func TestX04RowsMissed(t *testing.T) {
	for _, tc := range []struct{ name, script, env, want string }{
		{"A not Draining", "row_1; row_5", "FAKE_PHASE=Serving", "cluster: relay-a is not Draining within 0 s\n"},
		{"call a not resumed", "steps=(7); cap=60; row_1; row_2; row_7; cap=0; row_9", "FAKE_STUCK=a-resume", "call a-caller resume: call a was not resumed within 0 s\n"},
		{"no Cleaning", "row_1; " + nodeLog("Available") + "row_12", "", "cluster: b-relay-a did not go to Cleaning within 0 s\n"},
		{"Available only before Cleaning", "row_1; " + nodeLog("Available", "Cleaning", "Cooling") + "row_13", "", "cluster: b-relay-a was not Available again within 0 s\n"},
		{"Cleaning only before A's Prepare", "row_1; " + nodeLog("Cleaning", "Cooling", "Available") + prepared + "row_12", "", "cluster: b-relay-a did not go to Cleaning within 0 s\n"},
		{"Available after another's Cleaning only", "row_1; " + nodeLog("Cleaning", "Cooling", "Available") + prepared + loggedLater("Cleaning") + "row_13", "", "cluster: b-relay-a was not Available again within 0 s\n"},
		{"A not ended", "row_1; row_14", "FAKE_POD_PHASE=Running", "cluster: relay-a did not end within 0 s\n"},
		{"B on block 1", "row_1; row_3", "FAKE_DEVICE=b-relay-a", "cluster: relay-b took block 1, b-relay-a, which relay-a holds\n"},
		{"C on block 2", "row_1; row_15", "FAKE_C=b-relay-b", "cluster: relay-c did not take block 1, b-relay-a\n"},
		{"C not Ready", "row_16", "FAKE_C_READY=never", "cluster: relay-c is not Ready within 0 s\n"},
		{"C without a RelayEpoch", "row_1; row_15; epoch_of() { return 1; }; row_17", "", "cluster: relay-c has no RelayEpoch within 0 s\n"},
		{"C not a candidate", "row_1; row_15; row_17", "FAKE_NOT_CANDIDATE=1", "cluster: relay-c's set is not a candidate within 0 s\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := tc.script + `; echo "a later step" >>"$calls"`
			calls, out, ok := driver(t, script, tc.env, "X04_CAP=0")
			missed, _ := os.ReadFile(filepath.Join(out, "missed.txt"))
			steps, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
			if ranOut.MatchString(strings.TrimSpace(tc.want)) && !strings.Contains(string(steps), "Z not within 0 s: ") {
				t.Errorf("%s: steps.txt %q does not say that the limit ran out", tc.script, steps)
			}
			if !ok || string(missed) != tc.want || strings.Contains(calls, "a later step") || strings.Contains(calls, "delete") {
				t.Errorf("%s: ok %t, missed.txt %q, calls\n%s\nwant %q and no later step", tc.script, ok, missed, calls, tc.want)
			}
			calls, out, ok = driver(t, script, tc.env, "X04_CAP=0", "FAKE_NOT_READY=1")
			if _, err := os.Stat(filepath.Join(out, "missed.txt")); ok || err == nil || strings.Contains(calls, "a later step") {
				t.Errorf("%s with a node not Ready: ok %t, missed.txt %v, calls\n%s\nwant a failure without missed.txt", tc.script, ok, err, calls)
			}
		})
	}
	// A read that fails after the wait says nothing of the product.
	for _, tc := range [][2]string{{"device_of", "row_1; %s row_15"}, {"epoch_of", "row_1; row_15; %s row_17"}} {
		once := tc[0] + `() { [[ ! -e $out/read ]] || return 1; : >"$out/read"; echo b-relay-a; };`
		_, out, ok := driver(t, fmt.Sprintf(tc[1], once), "X04_CAP=0")
		if _, err := os.Stat(filepath.Join(out, "missed.txt")); ok || err == nil {
			t.Errorf("a second %s that fails: ok %t, missed.txt %v; want a failure without missed.txt", tc[0], ok, err)
		}
	}
	// The stream of the log ended before the state, or within its line.
	for _, tc := range []struct{ row, had, logged string }{{"12", nodeLog("Draining"), "Cleaning"}, {"13", nodeLog("Cleaning", "Cooling"), "Available"},
		{"13", nodeLog("Cleaning") + `printf 'dravoip-event {"kind": "block-st' >>"$out/node-worker-a-p.log"; `, "Available"}} {
		script := "row_1; " + tc.had + "row_" + tc.row
		_, out, ok := driver(t, script, "X04_CAP=0", "FAKE_LOGGED="+tc.logged)
		if _, err := os.Stat(filepath.Join(out, "missed.txt")); !ok || err == nil {
			t.Errorf("%s with %s only in the Pod's log: ok %t, missed.txt %v; want the row to end", script, tc.logged, ok, err)
		}
		_, out, ok = driver(t, script, "X04_CAP=0", "FAKE_NO_LOG=1")
		if _, err := os.Stat(filepath.Join(out, "missed.txt")); ok || err == nil {
			t.Errorf("%s with the Pod's log unreadable: ok %t, missed.txt %v; want a failure", script, ok, err)
		}
		if again, _ := filepath.Glob(filepath.Join(out, "*-again.log*")); len(again) > 0 {
			t.Errorf("%s with the Pod's log unreadable left %q", script, again)
		}
	}
	// The second Pod's log comes first in the glob, its events later.
	_, _, ok := driver(t, `row_1; printf '%s\n' 'dravoip-event {"kind": "block-state", "boottime": 9, "data": {"block": "b-relay-a", "to": "Available"}}' >"$out/node-worker-a-a.log"
printf '%s\n' 'dravoip-event {"kind": "block-state", "boottime": 5, "data": {"block": "b-relay-a", "to": "Cleaning"}}' >"$out/node-worker-a-b.log"
row_13`, "X04_CAP=0")
	if !ok {
		t.Error("row 13 did not order two Pods' logs by boottime")
	}
}

// nodeBeats has the node log an event every 0.1 s.
const nodeBeats = `beats() { while :; do echo "dravoip-event {\"kind\": \"external-lock\", \"realtime\": $(date +%s%N)}"; /bin/sleep 0.1; done; }
bg beats >"$out/node-worker-a-node-a.log"
`

// logSleep has the driver's sleeps, which are short, in the log of calls.
const logSleep = `sleep() { echo "sleep $*" >>"$calls"; command sleep 0.05; }` + "\n"

func TestX04RowsHandover(t *testing.T) {
	for _, tc := range []struct {
		name, rows string
		b          bool
		env        string
	}{{"with call b", "row_6; ", true, ""}, {"without", "", false, ""}, {"C allocated late", "", false, "FAKE_C_LATE=1"},
		{"a failed wait for C's Pod", "", false, "FAKE_C_READY=late"}} {
		t.Run(tc.name, func(t *testing.T) {
			calls, out, ok := driver(t, journalSh+nodeBeats+logSleep+"watch_to watch-relayepochs.json relayepochs; steps=(19); row_1; row_3; "+tc.rows+
				"row_15; row_16; row_17; row_18; row_19; row_20", tc.env, "FAKE_WATCH=1")
			handover, _ := os.ReadFile(filepath.Join(out, "handover.json"))
			claims, _ := os.ReadFile(filepath.Join(out, "claims.json"))
			want := []string{"wait -n voip-ns2 --for=condition=Ready pod/relay-c", `"name": "relay-b"`, "x04 guard u-relay-c ec",
				"/calls/c/script.json -a-ua ua-a -b-ua ua-b -run 2", " -rtp 4100\n", "sipcase c invite\n", "sleep 20\n", "sipcase c bye\n"}
			if tc.b {
				want = append(want, "sipcase b bye\n")
			}
			want = append(want, "node_sh worker-a: cat /var/lib/dra-voip/journal/u-relay-b/ng.journal\n",
				"node_sh worker-a: cat /var/lib/dra-voip/journal/u-relay-c/ng.journal\n")
			wantHandover := `{"block":"b-relay-a","new":"u-relay-c","call":"call-c","old":"u-relay-a","oldEpoch":"ea"}`
			wantClaims := `{"a":"u-relay-a","b":"u-relay-b","c":"u-relay-c"}`
			if !ok || !labfake.InOrder(calls, want) || strings.Contains(calls, "sipcase b bye") != tc.b || compact(t, handover) != wantHandover ||
				compact(t, claims) != wantClaims {
				t.Errorf("rows 15 to 20: ok %t, handover.json %s, claims.json %s, calls\n%s\nwant in order %q, %s and %s", ok, handover, claims, calls, want, wantHandover, wantClaims)
			}
			for _, f := range []string{"journal-worker-a-u-relay-b.ng.journal", "journal-worker-a-u-relay-c.ng.journal", "watch-relayepochs.whole"} {
				if _, err := os.Stat(filepath.Join(out, f)); err != nil {
					t.Errorf("rows 15 to 20: %v", err)
				}
			}
		})
	}
	// An event from before row 20 does not count, and the driver goes on
	// also when the node's log cannot be read again.
	const old = `echo "dravoip-event {\"kind\": \"external-lock\", \"realtime\": $(date +%s%N)}" >"$out/node-worker-a-node-a.log"` + "\n"
	for _, tc := range []struct {
		node, env string
		want      bool
	}{{old, "", true}, {old, "FAKE_NO_LOG=1", true}, {nodeBeats, "", false}} {
		_, out, ok := driver(t, journalSh+tc.node+"steps=(19); row_1; row_3; row_15; row_16; row_17; row_18; row_19; row_20", "FAKE_WATCH=1", "X04_CAP=2", tc.env)
		steps, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
		if !ok || strings.Contains(string(steps), "worker-a logged no event after row 20 began") != tc.want {
			t.Errorf("row 20 with %q and a node that runs %q: ok %t, steps.txt\n%s\nwant a line of no event: %t", tc.env, tc.node, ok, steps, tc.want)
		}
	}
	if calls, out, ok := driver(t, "steps=(19); row_1; row_3; row_15; row_16; row_17; row_19; row_20", "FAKE_CALL="); ok {
		h, _ := os.ReadFile(filepath.Join(out, "handover.json"))
		t.Errorf("rows 15 to 20 without a Call-ID succeeded, handover.json %s, calls\n%s", h, calls)
	}
}

// TestX04Left stops the driver in a row and wants the files that the
// judges need of what it saw.
func TestX04Left(t *testing.T) {
	const cutSteps = `eval "whole_$(declare -f call_keep)"; call_keep() { whole_call_keep "$@"; printf '{"id": "by' >>"$out/ua/c-caller/steps.jsonl"; }; `
	const on = `on() { echo "on $*" >>"$calls"; date +%s%N; }; `
	calls, out, ok := driver(t, journalSh+on+"steps=(7); row_0; row_1; row_2; row_3; row_4; "+nodeLog("Cleaning", "Quarantined")+"cap=0; row_13", "FAKE_WATCH=1")
	if missed, _ := os.ReadFile(filepath.Join(out, "missed.txt")); !ok || string(missed) != "cluster: b-relay-a was not Available again within 0 s\n" {
		t.Fatalf("row 13 with block 1 Quarantined: ok %t, missed.txt %q, calls\n%s", ok, missed, calls)
	}
	for f, want := range map[string]string{"handover.json": `{"block":"b-relay-a","new":"u-relay-c","old":"u-relay-a","oldEpoch":"ea"}`,
		"claims.json": `{"a":"u-relay-a","b":"u-relay-b"}`} {
		if b, _ := os.ReadFile(filepath.Join(out, f)); compact(t, b) != want {
			t.Errorf("%s is %s, want %s", f, b, want)
		}
	}
	for _, f := range []string{"journal-worker-a-u-relay-a.ng.journal", "journal-worker-a-u-relay-b.ng.journal", "ua/a-caller/steps.jsonl", "watch-blockquarantines.whole"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Error(err)
		}
	}
	if o, err := PlannedEnd(out, "main"); err != nil || o.Result != "fail" {
		t.Errorf("PlannedEnd() of what is left = %+v, %v; want fail", o, err)
	}
	// Two lines of row 0 and two of the exit, each however long ssh took.
	clocks, _ := os.ReadFile(filepath.Join(out, "clocks.txt"))
	lines := strings.Split(strings.TrimSuffix(string(clocks), "\n"), "\n")
	for i, want := range []string{"10.78.0.21", "10.78.0.22", "10.78.0.21", "10.78.0.22"} {
		var ip string
		var before, vm, after int64
		if len(lines) == 4 {
			_, _ = fmt.Sscanf(lines[i], "%s %d %d %d", &ip, &before, &vm, &after)
		}
		if ip != want || before == 0 || vm < before || after < vm || !strings.Contains(calls, "on "+want+" date") {
			t.Errorf("clocks.txt %q: line %d is not of %s with its time between two of the host's", clocks, i+1, want)
		}
	}
	// Call c is known also when it does not end in row 20, and with a last
	// line of its steps cut short.
	calls, out, ok = driver(t, journalSh+on+cutSteps+"steps=(19); row_0; row_1; row_3; row_15; row_16; row_17; row_19; cap=0; row_20", "FAKE_WATCH=1", "FAKE_STUCK=c-bye")
	b, _ := os.ReadFile(filepath.Join(out, "handover.json"))
	missed, _ := os.ReadFile(filepath.Join(out, "missed.txt"))
	if want := `{"block":"b-relay-a","new":"u-relay-c","call":"call-c","old":"u-relay-a","oldEpoch":"ea"}`; !ok || compact(t, b) != want ||
		string(missed) != "call c-caller bye: call c did not end within 0 s\n" {
		t.Errorf("row 20 without the end of call c: ok %t, missed.txt %q, handover.json %s, calls\n%s\nwant %s", ok, missed, b, calls, want)
	}
	// Before the first relay, nothing is known of either file.
	calls, out, ok = driver(t, "on() { return 1; }; g2_relay() { return 1; }; row_0; row_1")
	if files, _ := filepath.Glob(filepath.Join(out, "*.json")); ok || slices.ContainsFunc(files, func(f string) bool { return strings.HasSuffix(f, "/handover.json") }) ||
		!strings.Contains(calls, "labcap stopped") {
		t.Errorf("row 1 without A: ok %t, files %q, calls\n%s\nwant a failure, no handover.json and labcap stopped", ok, files, calls)
	}
}

// compact returns b's JSON without spaces, or "" if it is not JSON.
func compact(t *testing.T, b []byte) string {
	t.Helper()
	var c bytes.Buffer
	if json.Compact(&c, b) != nil {
		return ""
	}
	return c.String()
}

func TestX04Replay(t *testing.T) {
	stubs := `sleep() { echo "sleep $*" >>"$calls"; }
node_sh() {
  echo "node_sh $1: $2" >>"$calls"
  [[ $2 != *tcpdump* || -n ${FAKE_DEAF:-} ]] || echo "tcpdump: listening on any" >&2
  [[ $2 != *x04-ngsend* ]] || { echo "ngsend: said" >&2; return "${FAKE_NGSEND:-0}"; }
}
node_put() { echo "node_put $*" >>"$calls"; }
samples_stop() { echo "samples_stop $*" >>"$calls"; }
`
	for _, tc := range []struct{ name, env, exit string }{{"replayed", "", "0\n"}, {"nothing matched", "FAKE_NGSEND=2", "2\n"}} {
		t.Run(tc.name, func(t *testing.T) {
			calls, out, ok := driver(t, stubs+"steps=(0 1 2 replay 20); row_1; row_2; row_replay", tc.env)
			exit, _ := os.ReadFile(filepath.Join(out, "replay.exit"))
			want := []string{"get endpointownerships -o json",
				"exec tcpdump -i any --immediate-mode -B 16384 -U -Z root -w /var/tmp/x04-ng.pcap \"udp and dst host 10.77.0.11 and (dst port 2000 or ip[6:2] & 0x1fff != 0)\"\n",
				"x04 guard u-relay-a ea", "sipcase a invite\n", "sleep 5\n", "samples_stop cp ng-capture.txt", "node_put cp ", "/bin/ngsend /var/tmp/x04-ngsend\n",
				"node_sh cp: /var/tmp/x04-ngsend -ng 10.77.0.11:2000 -replay /var/tmp/x04-ng.pcap -claim u-relay-a -epoch ea\n", "sleep 10\n"}
			said, _ := os.ReadFile(filepath.Join(out, "replay.stderr"))
			if !ok || !labfake.InOrder(calls, want) || string(exit) != tc.exit || string(said) != "ngsend: said\n" {
				t.Errorf("replay: ok %t, replay.exit %q, replay.stderr %q, calls\n%s\nwant in order %q, exit %q and what ngsend said", ok, exit, said, calls, want, tc.exit)
			}
		})
	}
	// The exit stops the capture.
	if calls, _, ok := driver(t, stubs+"steps=(0 1 2 replay 20); row_1; row_2", "FAKE_DEAF=1", "X04_CAP=0"); ok || strings.Contains(calls, "x04 guard") ||
		!strings.Contains(calls, "samples_stop cp ng-capture.txt\n") {
		t.Errorf("row 2 with tcpdump not listening: ok %t, calls\n%s\nwant a failure before the guard and the capture stopped", ok, calls)
	}
	if calls, _, ok := driver(t, stubs+"steps=(0 1 2 20); row_1; row_2"); !ok || strings.Contains(calls, "tcpdump") {
		t.Errorf("row 2 without the replay: ok %t, calls\n%s\nwant no capture", ok, calls)
	}
}

// A command that fails leaves no file of what it wrote until then.
func TestX04Keep(t *testing.T) {
	_, out, ok := driver(t, `keep "$out/kept" echo whole; keep "$out/torn" sh -c "echo part; exit 3" && exit 1; true`)
	if b, err := os.ReadFile(filepath.Join(out, "kept")); !ok || err != nil || string(b) != "whole\n" {
		t.Errorf("keep of a command that succeeds: ok %t, kept %q, %v", ok, b, err)
	}
	if torn, _ := filepath.Glob(filepath.Join(out, "torn*")); len(torn) != 0 {
		t.Errorf("keep of a command that fails left %q", torn)
	}
}
