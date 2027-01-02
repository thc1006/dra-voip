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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// runKubectl is a cluster that goes through a handover: relay-a's block
// is cleaned once a RelayDrain names it, and goes to relay-c once
// relay-a's Pod is deleted. FAKE_NO_DRAIN refuses the RelayDrains,
// FAKE_PHASE is the RelayEpochs' phase, FAKE_NO_CLEANING leaves the block
// as it is, FAKE_POD_PHASE is relay-a's Pod's phase, FAKE_NOT_GONE keeps
// that Pod, FAKE_C is relay-c's block, FAKE_C_NOT_READY keeps relay-c's Pod
// from Ready, and FAKE_NOT_CANDIDATE leaves its set out. In refuse
// relay-new's claim is prepared once the allocation is written, unless
// FAKE_NO_PREPARE; FAKE_NOT_WRITTEN refuses the write, and FAKE_NEW keeps
// relay-new's Pod from Ready. In stale-sender the block is Cleaning once
// the driver is past row forge, or before with FAKE_EARLY, and then
// Quarantined, or not with FAKE_CLEANING; with FAKE_C_GETS relay-c then
// gets FAKE_C. With FAKE_USED it was Cleaning and Available before
// relay-a's Prepare.
var runKubectl = `case "$*" in` + restartKubectl + `
  *"--watch"*) exec /bin/sleep 60 ;;
  *"logs -f "*)
    [ -z "${FAKE_USED:-}" ] || echo 'dravoip-event {"kind": "block-state", "boottime": 0, "seq": 1, "data": {"block": "b-relay-a", "to": "Cleaning"}}
dravoip-event {"kind": "block-state", "boottime": 0, "seq": 2, "data": {"block": "b-relay-a", "to": "Available"}}
dravoip-event {"kind": "prepare-result", "boottime": 0, "seq": 3, "data": {"claim": "u-relay-a", "cdiID": "x"}}'
    if [ "$X04_VARIANT" = refuse ] && [ -z "${FAKE_NO_PREPARE:-}" ]; then
      until [ -e "$LAB_STATE/written" ]; do /bin/sleep 0.02; done
      echo 'dravoip-event {"kind": "prepare-result", "boottime": 0, "data": {"claim": "u-relay-new", "error": "BlockHeld: x"}}'
    fi
    until [ -e "$LAB_STATE/drained" ] && [ -z "${FAKE_NO_CLEANING:-}" ]; do /bin/sleep 0.02; done
    states="1:Cleaning 2:Cooling 3:Available"
    if [ "$X04_VARIANT" = stale-sender ]; then
      until [ -n "${FAKE_EARLY:-}" ] || grep -q ' row 11$' "$OUT/steps.txt"; do /bin/sleep 0.02; done
      states=1:Cleaning
      [ -n "${FAKE_CLEANING:-}" ] || states="1:Cleaning 2:Quarantined"
    fi
    for s in $states; do
      echo "dravoip-event {\"kind\": \"block-state\", \"boottime\": ${s%:*}, \"data\": {\"block\": \"b-relay-a\", \"to\": \"${s#*:}\"}}"
    done
    while /bin/sleep 0.2; do echo "dravoip-event {\"kind\": \"external-lock\", \"realtime\": $(date +%s%N)}"; done ;;
  *"create -f -")
    body=$(cat)
    echo "$body" >>"$LAB_STATE/calls"
    case $body in *'"RelayDrain"'*) [ -z "${FAKE_NO_DRAIN:-}" ] || exit 1; case $body in *x04-relay-a*) touch "$LAB_STATE/drained" ;; esac ;; esac ;;
  *"get relayepochs -o json") for c in a b c; do echo "{\"spec\": {\"claimUID\": \"u-relay-$c\", \"epoch\": \"e$c\"},
    \"status\": {\"node\": {\"phase\": \"${FAKE_PHASE:-Draining}\"}}}"; done | jq -s '{items: .}' ;;
  *"get setauthorities -o json") for c in a b ${FAKE_NOT_CANDIDATE:-c new}; do echo "{\"spec\": {\"claimUID\": \"u-relay-$c\", \"candidate\": true, \"revision\": 1},
    \"status\": {\"revision\": 1, \"readBack\": \"Matched\"}}"; done | jq -s '{items: .}' ;;
  *"get endpointownerships -o json") echo '` + ownerships + `' ;;
  *"-o jsonpath={.status.resourceClaimStatuses"*) for w; do case $w in relay-*) echo "$w" ;; esac; done ;;
  *" resourceclaim -o json relay-c") d=
    if [ -e "$LAB_STATE/deleted" ] || { [ -n "${FAKE_C_GETS:-}" ] && [ -e "$LAB_STATE/forge-stop" ]; }; then d=${FAKE_C:-b-relay-a}; fi
    echo "{\"metadata\": {\"uid\": \"u-relay-c\"}, \"status\": {\"allocation\": {\"devices\": {\"results\": [{\"device\": \"$d\"}]}}}}" |
      jq 'if .status.allocation.devices.results[0].device == "" then del(.status) else . end' ;;
  *"create -f "*"/relay-new.json") for w; do :; done; cat "$w" >>"$LAB_STATE/calls" ;;
  *" patch -n voip-ns1 resourceclaim relay-new "*) [ -z "${FAKE_NOT_WRITTEN:-}" ] && touch "$LAB_STATE/written" ;;
  *"wait "*"pod/relay-new "*) [ -z "${FAKE_NEW:-}" ] ;;
  *" resourceclaim -o json relay-"*) for w; do :; done
    echo "{\"metadata\": {\"name\": \"$w\", \"uid\": \"u-$w\"}, \"status\": {\"allocation\": {\"devices\": {\"results\": [{\"device\": \"b-$w\"}]}}}}" ;;
  *"wait "*"pod/relay-c "*) [ -z "${FAKE_C_NOT_READY:-}" ] ;;
  *"-o jsonpath={.metadata.uid}") echo pod-uid ;;
  *"pod relay-a -o jsonpath={.status.phase}") echo "${FAKE_POD_PHASE:-Succeeded}" ;;
  *"auth whoami"*) echo admin ;;
  *"delete -n voip-ns1 pod relay-a "*) [ -n "${FAKE_NOT_GONE:-}" ] || touch "$LAB_STATE/deleted" ;;
  *"get -n voip-ns1 pod relay-a -o name") [ ! -e "$LAB_STATE/deleted" ] ;;
  *"get -n voip-ns2 pod relay-c -o json") echo '{"spec": {}, "status": {"conditions": [{"type": "PodScheduled", "reason": "Unschedulable",
    "message": "0/3 nodes: '"${FAKE_WHY:-cannot allocate all claims}"'"}]}}' ;;
  *" -o json") echo '{"items": []}' ;;
esac`

// runSSH answers on the VMs: the capture on cp listens unless FAKE_DEAF,
// ngsend exits with FAKE_NGSEND, and a gate journal and a relay's
// identity are one line. injector sends one packet, unless FAKE_NO_FORGE,
// and with FAKE_EARLY only once the node logged Cleaning. It ends by itself
// with FAKE_FORGE_ENDS, and ignores TERM with FAKE_NO_STOP.
const runSSH = `#!/bin/bash
script=$(cat)
case $script in
*"exec tcpdump"*) echo "# pid 1 1"; [[ -n ${FAKE_DEAF:-} ]] || echo "listening on any" >&2; exec /bin/sleep 60 ;;
*"x04-ngsend -ng"*) echo "$script" >>"$LAB_STATE/calls"; echo '{"name": "1"}'; exit "${FAKE_NGSEND:-0}" ;;
*ng.journal) echo "$script" ;;
*$'\n'relay_ident*) echo "relay 10 500" ;;
*"x04-injector forge"*) echo "$script" >>"$LAB_STATE/calls"; echo "# pid 7 77"
  until [[ -z ${FAKE_EARLY:-} ]] || grep -q Cleaning "$OUT/node-worker-a-node-a.log"; do /bin/sleep 0.02; done
  [[ -n ${FAKE_NO_FORGE:-} ]] || echo "sent 100 16000 1"
  [[ -z ${FAKE_FORGE_ENDS:-} ]] || exit 1
  until [[ -e $LAB_STATE/forge-stop ]]; do /bin/sleep 0.02; done ;;
*"/proc/7/stat"*) echo "forge stopped" >>"$LAB_STATE/calls"; [[ -n ${FAKE_NO_STOP:-} ]] || touch "$LAB_STATE/forge-stop" ;;
*dra.voip-claim-u-relay-new.json*) printf 'false\nfalse\n12.34\n' ;;
*uptime*) echo 12.30 ;;
esac
`

// labCmd returns the command of x04lab.sh's variant with fakes of kubectl,
// ssh, scp, the stage's programs and sleep, which is short. It also
// returns the fakes' log and OUT_DIR.
func labCmd(t *testing.T, variant, limit string, env ...string) (cmd *exec.Cmd, log, out string) {
	t.Helper()
	lab, log := labfake.Lab(t, runKubectl)
	writeStage(t, lab, log)
	bin, _, _ := strings.Cut(strings.TrimPrefix(lab[0], "PATH="), string(os.PathListSeparator))
	labfake.WriteFiles(t, map[string]string{filepath.Join(bin, "ssh"): runSSH, filepath.Join(bin, "sleep"): "#!/bin/sh\nexec /bin/sleep 0.05\n"})
	want, err := Steps(variant)
	if err != nil {
		t.Fatal(err)
	}
	out = t.TempDir()
	cmd = exec.Command("test/e2e/g2/x04lab.sh", out)
	cmd.Dir = "../../../.."
	cmd.Env = slices.Concat(os.Environ(), lab, []string{"OUT=" + out, "X04_VARIANT=" + variant, "X04_CAP=" + limit, "X04_NEW_CAP=" + limit, "LABCAP_WAIT=" + limit, "FAKE_STEPS=" + strings.Join(want, " ")}, env)
	return cmd, log, out
}

// runLab runs labCmd's command and returns the fakes' log, OUT_DIR,
// steps.txt and whether the driver succeeded.
func runLab(t *testing.T, variant, limit string, env ...string) (calls, out, steps string, ok bool) {
	t.Helper()
	cmd, log, out := labCmd(t, variant, limit, env...)
	b, err := cmd.CombinedOutput()
	t.Logf("%s", b)
	c, _ := os.ReadFile(log)
	s, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
	return string(c), out, string(s), err == nil
}

func TestX04LabReplay(t *testing.T) {
	for _, exit := range []string{"0", "2"} {
		t.Run("ngsend exits with "+exit, func(t *testing.T) {
			t.Parallel()
			calls, out, steps, ok := runLab(t, "replay", "30", "FAKE_NGSEND="+exit)
			rows, _ := Steps("replay")
			for i := range rows {
				rows[i] = " row " + rows[i] + "\n"
			}
			want := []string{"labcap -state", "sipcase a invite\n", "sipcase a bye\n", "sipcase c invite\n",
				"x04-ngsend -ng 10.77.0.11:2000 -replay /var/tmp/x04-ng.pcap -claim u-relay-a -epoch ea\n", "sipcase c bye\n", "labcap stopped\n"}
			if !ok || !labfake.InOrder(steps, append(rows, " done\n")) || !labfake.InOrder(calls, want) || strings.Contains(calls, "sipcase stopped") {
				t.Fatalf("ok %t, steps\n%s\ncalls\n%s\nwant in order %q and %q", ok, steps, calls, rows, want)
			}
			for file, want := range map[string]string{"replay.exit": exit + "\n", "replies.jsonl": `{"name": "1"}` + "\n", "calls/a/exit": "0\n", "calls/c/exit": "0\n",
				"journal-worker-a-u-relay-a.ng.journal": "", "journal-worker-a-u-relay-b.ng.journal": "", "journal-worker-a-u-relay-c.ng.journal": "",
				"ua/a-caller/steps.jsonl": "", "ua/a-callee/steps.jsonl": "", "ua/c-caller/steps.jsonl": "", "ua/c-callee/steps.jsonl": "",
				"guard-a.txt": "held\n", "guard-c.txt": "held\n", "slices.json": "", "endpointownerships.json": "", "claims.json": "", "heartbeat.txt": "", "watch-relayepochs.whole": "-"} {
				b, err := os.ReadFile(filepath.Join(out, file))
				if err != nil || want == "" && len(b) == 0 || want != "" && want != "-" && string(b) != want {
					t.Errorf("%s = %q, %v; want %q", file, b, err, want)
				}
			}
			h, _ := os.ReadFile(filepath.Join(out, "handover.json"))
			if want := `{"block":"b-relay-a","new":"u-relay-c","call":"call-c","old":"u-relay-a","oldEpoch":"ea"}`; compact(t, h) != want {
				t.Errorf("handover.json = %s, want %s", h, want)
			}
		})
	}
}

// TestX04LabReplayFails has a wait of the replay variant run out, or
// another step fail: the driver says why, stops the captures and the calls
// still up, and ends in order only when it is the product that fell short.
func TestX04LabReplayFails(t *testing.T) {
	for _, tc := range []struct{ env, why, up, missed string }{
		{"FAKE_NO_READY=1", "labcap did not listen", "", ""},
		{"FAKE_DEAF=1", "tcpdump on cp did not listen", "", ""},
		{"FAKE_STUCK=a-invite", "call a was not set up", "a", "call a-caller invite"},
		{"FAKE_WHY=untolerated taint", "relay-c is not Pending", "a", ""},
		{"FAKE_NO_DRAIN=1", "the RelayDrain of relay-a was not created", "a", ""},
		{"FAKE_PHASE=Serving", "relay-a is not Draining", "a", "cluster"},
		{"FAKE_STUCK=a-bye", "call a did not end", "a", "call a-caller bye"},
		{"FAKE_LINGER=1", "the UAs of call a did not end", "a", ""},
		{"FAKE_NO_CLEANING=1", "b-relay-a did not go to Cleaning", "", "cluster"},
		{"FAKE_POD_PHASE=Running", "relay-a did not end", "", "cluster"},
		{"FAKE_NOT_GONE=1", "relay-a's Pod is still there", "", "cluster"},
		{"FAKE_C=b-relay-b", "relay-c did not take block 1", "", "cluster"},
		{"FAKE_C_NOT_READY=1", "relay-c is not Ready", "", "cluster"},
		{"FAKE_NOT_CANDIDATE=b", "relay-c's set is not a candidate", "", "cluster"},
		{"FAKE_STUCK=c-invite", "call c was not set up", "c", "call c-caller invite"},
		{"FAKE_STUCK=c-bye", "call c did not end", "c", "call c-caller bye"},
		{"FAKE_CALL=", "call c has no Call-ID", "", ""},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Parallel()
			wantEnd(t, "replay", tc.env, tc.why, tc.up, tc.missed)
		})
	}
}

// wantEnd runs variant with env and wants the driver to say why, and to
// stop labcap and the calls up. It ends in order, with missed.txt
// starting with missed, or fails if missed is empty. It returns the
// fakes' log.
func wantEnd(t *testing.T, variant, env, why, up, missed string) string {
	t.Helper()
	calls, out, steps, ok := runLab(t, variant, "5", env)
	m, _ := os.ReadFile(filepath.Join(out, "missed.txt"))
	var stopped string
	for _, c := range []string{"a", "b", "c"} {
		if strings.Contains(calls, "sipcase stopped "+c+"\n") {
			stopped += c
		}
	}
	if ok != (missed != "") || missed == "" && len(m) > 0 || missed != "" && !strings.HasPrefix(string(m), missed+": "+why) ||
		!strings.Contains(steps, why) || strings.Contains(steps, " done\n") || stopped != up || !strings.Contains(calls, "labcap stopped\n") {
		t.Errorf("ok %t, missed.txt %q, calls stopped %q, steps\n%s\ncalls\n%s\nwant missed %q, %q, calls %q and labcap stopped", ok, m, stopped, steps, calls, missed, why, up)
	}
	return calls
}

// TestX04LabMain runs all the rows of the two variants that restart
// dra-voip-node, and leaves a file for each check of JudgeX04.
func TestX04LabMain(t *testing.T) {
	for variant, order := range map[string][]string{
		"main":                 {"x04-relay-a", "sipcase b invite\n", "sipcase a hold\n", "pod/node-a\n", "sipcase a resume\n", "sipcase a bye\n", "sipcase c invite\n", "sipcase c bye\n"},
		"restart-before-drain": {"sipcase a hold\n", "pod/node-a\n", "sipcase a resume\n", "x04-relay-a", "sipcase b invite\n", "sipcase a bye\n", "sipcase c invite\n", "sipcase b bye\n"},
	} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			calls, out, steps, ok := runLab(t, variant, "30")
			rows, _ := Steps(variant)
			for i := range rows {
				rows[i] = " row " + rows[i] + "\n"
			}
			if !ok || !labfake.InOrder(steps, append(rows, " done\n")) || !labfake.InOrder(calls, order) || strings.Contains(calls, "sipcase stopped") || strings.Contains(steps, "was not back") {
				t.Fatalf("ok %t, steps\n%s\ncalls\n%s\nwant in order %q and %q", ok, steps, calls, rows, order)
			}
			for _, f := range []string{"slices.json", "endpointownerships.json", "claims.json", "handover.json", "heartbeat.txt", "labcap.exit",
				"guard-a.txt", "guard-b.txt", "guard-c.txt", "log-relay-a.log", "log-relay-b.log", "state-restarted.db", "state-restarted-again.db",
				"identity-before-relay-a.txt", "identity-after-relay-a.txt", "identity-before-relay-b.txt", "identity-after-relay-b.txt",
				"node-worker-a-node-a.log", "node-worker-a-node-b.log", "watch-relayepochs.whole", "watch-blockquarantines.whole",
				"journal-worker-a-u-relay-a.ng.journal", "journal-worker-a-u-relay-b.ng.journal", "journal-worker-a-u-relay-c.ng.journal",
				"ua/a-caller/steps.jsonl", "ua/b-caller/steps.jsonl", "ua/c-caller/steps.jsonl"} {
				if _, err := os.Stat(filepath.Join(out, f)); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// TestX04LabMainFails has the node's restart fail, and each step of calls
// a and b that replay lacks.
func TestX04LabMainFails(t *testing.T) {
	for _, tc := range []struct{ env, why, up, missed string }{
		{"FAKE_STUCK=b-invite", "call b was not set up", "ab", "call b-caller invite"},
		{"FAKE_STUCK=a-hold", "call a was not held", "ab", "call a-caller hold"},
		{"FAKE_BOOT=boot-2", "dra-voip-node on worker-a did not restart", "ab", ""},
		{"FAKE_STUCK=a-resume", "call a was not resumed", "ab", "call a-caller resume"},
		{"FAKE_STUCK=b-bye", "call b did not end", "b", "call b-caller bye"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Parallel()
			wantEnd(t, "main", tc.env, tc.why, tc.up, tc.missed)
		})
	}
}

// TestX04LabRefuse runs all the rows of refuse, which gives relay-new
// block 1's allocation and samples worker-a twice.
func TestX04LabRefuse(t *testing.T) {
	calls, out, steps, ok := runLab(t, "refuse", "30")
	rows, _ := Steps("refuse")
	for i := range rows {
		rows[i] = " row " + rows[i] + "\n"
	}
	order := []string{"sipcase a invite\n", `"name": "relay-new"`, "x04-relay-a", "sipcase b invite\n", "sipcase a hold\n", "sipcase a bye\n", "sipcase b bye\n"}
	if !ok || !labfake.InOrder(steps, append(rows, " done\n")) || !labfake.InOrder(calls, order) || strings.Contains(calls, "relay-c") || strings.Contains(calls, "sipcase stopped") {
		t.Fatalf("ok %t, steps\n%s\ncalls\n%s\nwant in order %q and %q, and no relay-c", ok, steps, calls, rows, order)
	}
	for f, want := range map[string]string{
		"handover.json":         `{"block":"b-relay-a","new":"u-relay-new","old":"u-relay-a","oldEpoch":"ea"}`,
		"claims.json":           `{"a":"u-relay-a","b":"u-relay-b","c":"u-relay-new"}`,
		"refused/held.json":     `{"from":12300000000,"spec":false,"config":false,"boottime":12350000000}`,
		"refused/cleaning.json": `{"from":12300000000,"spec":false,"config":false,"boottime":12350000000}`,
		"relay-new-patch.json":  `{"status":{"allocation":{"devices":{"results":[{"device":"b-relay-a"}]}},"reservedFor":[{"resource":"pods","name":"relay-new","uid":"pod-uid"}]}}`,
	} {
		b, err := os.ReadFile(filepath.Join(out, f))
		if err != nil || compact(t, b) != want {
			t.Errorf("%s = %s, %v; want %s", f, b, err, want)
		}
	}
	for _, f := range []string{"refused/held.db", "refused/cleaning.db", "journal-worker-a-u-relay-new.ng.journal"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Error(err)
		}
	}
}

// TestX04LabRefuseFails has the rows that only refuse has fail. An early
// one leaves call a up, a late one call b.
func TestX04LabRefuseFails(t *testing.T) {
	for _, tc := range []struct{ env, why, up, missed string }{
		{"FAKE_NOT_WRITTEN=1", "relay-new did not get b-relay-a", "a", ""},
		{"FAKE_NEW=1", "relay-new is not Ready", "b", "cluster"},
		{"FAKE_NOT_CANDIDATE=c", "relay-new's set is not a candidate", "b", "cluster"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Parallel()
			wantEnd(t, "refuse", tc.env, tc.why, tc.up, tc.missed)
		})
	}
	// The judge believes a limit only with the driver's line of it.
	if _, _, steps, _ := runLab(t, "refuse", "5", "FAKE_NEW=1"); !labfake.InOrder(steps, []string{" row confirm-refused\n", " not within 5 s: ", " missed cluster: relay-new is not Ready within 5 s\n"}) {
		t.Errorf("steps with relay-new never Ready:\n%s", steps)
	}
	// Without a Prepare there is no refusal to judge, and the run goes on.
	_, out, steps, ok := runLab(t, "refuse", "5", "FAKE_NO_PREPARE=1")
	if _, err := os.Stat(filepath.Join(out, "missed.txt")); !ok || err == nil || !labfake.InOrder(steps, []string{"worker-a had no Prepare of relay-new", " done\n"}) {
		t.Errorf("without a Prepare: ok %t, missed.txt %v, steps\n%s\nwant it noted and the run to its end", ok, err, steps)
	}
}

// TestX04LabStale runs all the rows of stale-sender, whether the block
// was quarantined or not: that is the judges' to weigh. A Cleaning before
// relay-a had the block is not the one that the rows look for.
func TestX04LabStale(t *testing.T) {
	for _, env := range [][]string{nil, {"FAKE_CLEANING=1"}, {"FAKE_CLEANING=1", "FAKE_USED=1"}} {
		t.Run(strings.Join(env, " "), func(t *testing.T) {
			t.Parallel()
			calls, out, steps, ok := runLab(t, "stale-sender", "5", env...)
			rows, _ := Steps("stale-sender")
			for i := range rows {
				rows[i] = " row " + rows[i] + "\n"
			}
			order := []string{"sipcase a bye\n", "x04-injector forge -from 10.77.0.22:4000 -to 10.77.0.11:20002 -ssrc 7 -seq 99 -ts 15840 -duration 15m\n", "forge stopped\n", "sipcase b bye\n"}
			if !ok || !labfake.InOrder(steps, append(rows, " done\n")) || !labfake.InOrder(calls, order) || strings.Contains(calls, "sipcase stopped") ||
				strings.Contains(steps, "did not leave Cleaning") != (env != nil) || strings.Contains(steps, "logged no event") {
				t.Fatalf("ok %t, steps\n%s\ncalls\n%s\nwant in order %q and %q", ok, steps, calls, rows, order)
			}
			for f, want := range map[string]string{
				"handover.json": `{"block":"b-relay-a","new":"u-relay-c","old":"u-relay-a","oldEpoch":"ea"}`,
				"claims.json":   `{"a":"u-relay-a","b":"u-relay-b"}`,
			} {
				b, err := os.ReadFile(filepath.Join(out, f))
				if err != nil || compact(t, b) != want {
					t.Errorf("%s = %s, %v; want %s", f, b, err, want)
				}
			}
			if b, err := os.ReadFile(filepath.Join(out, "forge.txt")); err != nil || string(b) != "# pid 7 77\nsent 100 16000 1\n" {
				t.Errorf("forge.txt = %q, %v", b, err)
			}
			for _, f := range []string{"journal-worker-a-u-relay-a.ng.journal", "journal-worker-a-u-relay-b.ng.journal", "watch-setauthorities.whole"} {
				if _, err := os.Stat(filepath.Join(out, f)); err != nil {
					t.Error(err)
				}
			}
			if _, err := os.Stat(filepath.Join(out, "journal-worker-a-u-relay-c.ng.journal")); !os.IsNotExist(err) {
				t.Errorf("a gate journal of relay-c, which has no gate: %v", err)
			}
		})
	}
}

// TestX04LabStaleFails has row forge fail, before and after injector
// started, and a later row, where the exit must stop injector.
func TestX04LabStaleFails(t *testing.T) {
	for _, tc := range []struct {
		env, why, missed string
		stopped          bool
	}{
		{"FAKE_NO_RTP=1", "ua-b sent no RTP in call a", "", false},
		{"FAKE_TO=10.77.0.11:20004", "ua-b sent to 10.77.0.11:20004, not to b-relay-a at 10.77.0.11, ports 20000 to 20003", "", false},
		{"FAKE_TO=10.77.0.11:19999", "ua-b sent to 10.77.0.11:19999, not to b-relay-a", "", false},
		{"FAKE_TO=10.77.0.12:20002", "ua-b sent to 10.77.0.12:20002, not to b-relay-a", "", false},
		{"FAKE_SEQ=9;x", "ua-b's last packet has SSRC, sequence number and timestamp 7 9;x 15840", "", false},
		{"FAKE_NO_FORGE=1", "injector sent nothing", "", true},
		{"FAKE_EARLY=1", "b-relay-a went to Cleaning before injector sent", "", true},
		{"FAKE_FORGE_ENDS=1", "injector ended before it was stopped", "", true},
		{"FAKE_NO_STOP=1", "injector was not stopped", "", true},
		{"FAKE_C_GETS=1", "relay-c got b-relay-a while b-relay-a was Quarantined", "cluster", true},
		{"FAKE_NO_CLEANING=1", "b-relay-a did not go to Cleaning", "cluster", true},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Parallel()
			calls := wantEnd(t, "stale-sender", tc.env, tc.why, "b", tc.missed)
			if strings.Contains(calls, "forge stopped\n") != tc.stopped {
				t.Errorf("calls\n%s\nwant injector stopped: %t", calls, tc.stopped)
			}
		})
	}
	// A block of C's with block 1 not Quarantined is the judges' to weigh.
	if _, out, steps, ok := runLab(t, "stale-sender", "5", "FAKE_C_GETS=1", "FAKE_CLEANING=1"); !ok || read(filepath.Join(out, "missed.txt")) != "" || strings.Count(steps, "relay-c got b-relay-a\n") != 1 {
		t.Errorf("ok %t with C given a block that is not Quarantined, steps\n%s\nwant it noted once and the run to its end", ok, steps)
	}
}

func read(f string) string { b, _ := os.ReadFile(f); return string(b) }
