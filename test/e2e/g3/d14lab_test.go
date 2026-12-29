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
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// runD14Lab runs d14lab.sh, or d14etcdlab.sh for a variant etcd-*, with
// extra in its environment on a fake lab whose labctl boots worker-a again
// at each step on it, whose fault hits name the point of
// the faults.json written to worker-a, and whose watches of the slices
// and the record run for 30 s, or end at once with FAKE_WATCH_ENDS set.
// A get of the kind FAKE_NEWER returns a later version than its watch
// has. A second after they start, both watches call kubectl slice-event,
// which the calls show; the slices are tainted from their second read, and
// the quarantines after the revert are there from their second read.
// voip-controller runs on worker-b, or on FAKE_CONTROLLER_NODE. ssh fails
// the commands that match FAKE_SSH_FAIL from match FAKE_SSH_FAIL_FROM on,
// 1 by default, and else logs what it reads. The relays are candidates
// from the second read of the SetAuthorities, relay-1's log shows media
// once a call was placed, which the calls show as kubectl media shown, and
// the stage's g0run leaves the run.json of a call between the snapshot and
// the revert and ends with FAKE_CALL_EXIT, 0 by default. The record has a
// new writeID at each read, for the first FAKE_WRITES reads when that is
// set. It returns the output directory, the lab's calls and the driver's
// error. FAKE_NOT_BACK keeps dra-voip-node from registering after the
// revert, and FAKE_NOT_READY worker-a from being Ready then.
func runD14Lab(t *testing.T, extra ...string) (string, string, error) {
	t.Helper()
	fake := t.TempDir()
	boot := filepath.Join(fake, "boot")
	// second N NAME succeeds from the Nth read of NAME on.
	second := `second() { echo >>` + fake + `/$2; [ "$(wc -l <` + fake + `/$2)" -ge "$1" ]; }
`
	kubectl := `boot=$(cat ` + boot + ` 2>/dev/null || echo 0)
` + second + `case "$*" in
*"name=voip-controller"*) echo "${FAKE_CONTROLLER_NODE:-worker-b}" ;;
*"get nodes worker-a --watch"*) echo '{"type": "ADDED", "object": {"metadata": {"name": "worker-a", "uid": "u", "resourceVersion": "7"}}}'; exec sleep 30 ;;
*"--watch"*)
  sleep 1 && kubectl slice-event >/dev/null
  echo '{"type": "ADDED", "object": {"metadata": {"uid": "u", "resourceVersion": "7"}}}'
  case "$*" in *endpointownerships*) cat "${FAKE_EO_WATCH:-/dev/null}" ;; esac
  [ -n "${FAKE_WATCH_ENDS:-}" ] || exec sleep 30 ;;
*" -o json --request-timeout=10s")
  case "$*" in *"get ${FAKE_NEWER:-none} "*) v=8 ;; *) v=7 ;; esac
  echo '{"items": [{"metadata": {"uid": "u", "resourceVersion": "'$v'"}}]}' ;;
*"get endpointownerships"*)
  # The API server has no record in the first read after a restore.
  [ ! -e ` + filepath.Join(fake, "restored") + ` ] || second 2 restored-eo || exit 1
  [ "$(cat ` + filepath.Join(fake, "writes") + ` 2>/dev/null | wc -l)" -ge "${FAKE_WRITES:-99}" ] || echo >>` + filepath.Join(fake, "writes") + `
  echo '{"items": [{"metadata": {"name": "r-a", "uid": "u", "resourceVersion": "7"}, "spec": {"owners": [{"nodeName": "worker-a"}], "blocks": [{"name": "b1"}]}, "status": {"writeID": "w'"$(cat ` + filepath.Join(fake, "writes") + ` 2>/dev/null | wc -l)"'"}}]}' ;;
*"get relayepochs"*)
  jq -n --argjson n "$(cat ` + filepath.Join(fake, "relay") + ` 2>/dev/null | wc -l)" '{items: [range(1; $n + 1) | {spec: {claimUID: "c\(.)", podUID: "p\(.)"}}]}' ;;
*"get setauthorities"*)
  if second 2 sets; then c=true; else c=false; fi
  for u in c1 c2; do echo '{"spec": {"claimUID": "'$u'", "candidate": '$c', "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}'; done | jq -s '{items: .}' ;;
*"get blockquarantines"*) if [ "$boot" = 2 ] && second 2 bq; then echo '{"items": [{"metadata": {"name": "q1", "creationTimestamp": "1970-01-01T00:02:57Z"}, "spec": {"block": "b1", "reason": "WitnessDialog"}}]}'; else echo '{"items": []}'; fi ;;
*"get node worker-a -o json")
  ready=True; [ "$boot${FAKE_NOT_READY:-}" != 21 ] || ready=False
  echo '{"status": {"nodeInfo": {"bootID": "boot-'$boot'"}, "conditions": [{"type": "Ready", "status": "'$ready'"}]}}' ;;
*"get node worker-a -o jsonpath={.status.addresses"*) echo 10.78.0.11 ;;
*"get node worker-a"*) echo "boot-$boot" ;;
*"logs -n voip-ns1 "*" -c relay") echo "log $*"; [ -z "${FAKE_LOG_FAIL:-}" ] || exit 1; [ ! -e ` + filepath.Join(fake, "called") + ` ] || { printf 'Confirmed peer address\n%.0s' 1 2 3 4; kubectl media shown >/dev/null; } ;;
*"get -n dra-voip-system pod/node-a -o jsonpath"*) echo dra-voip-node:t ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*"get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node"*) echo '{"items": [{"spec": {"nodeName": "worker-a"}}]}' ;;
*"logs -n dra-voip-system"*)
  case "$boot $*" in 2*--all-containers) [ -z "${FAKE_LAST_LOG_EXIT:-}" ] || { printf %s "${FAKE_LAST_LOG:-}"; exit "$FAKE_LAST_LOG_EXIT"; } ;; esac
  case "${FAKE_NODE_LOG:+$*}" in *--all-containers) cat "$FAKE_NODE_LOG"; exit ;; esac; [ "$boot${FAKE_NOT_BACK:-}" != 21 ] || exit 0; echo "dravoip-event {\"kind\": \"register-result\", \"bootID\": \"boot-$boot\", \"data\": {}}" ;;
*"create -f -") cat >/dev/null; [ -z "${FAKE_CREATE_FAIL:-}" ] || exit 1; echo >>` + filepath.Join(fake, "relay") + ` ;;
*"pod relay-1 -o jsonpath"*) echo claim-1 ;;
*"pod relay-2 -o jsonpath"*) echo claim-2 ;;
*"resourceclaim -o json claim-2"*) echo '{"metadata": {"uid": "c2"}}' ;;
*"get -n voip-ns1 pod relay-1 -o json") echo '{"status": {"conditions": [{"type": "Ready", "status": "True"}]}}' ;;
*"resourceclaim -o json claim-1"*) echo '{"metadata": {"uid": "c1"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}' ;;
*"get -n voip-ns1 pod relay-2 -o json") echo '{"metadata": {"uid": "p2"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}' ;;
*"get resourceslices -o json"*)
  if second 2 slices; then t='[{"key": "k"}]'; else t='[]'; fi
  echo "{\"items\": [{\"spec\": {\"nodeName\": \"worker-a\", \"devices\": [{\"name\": \"b1\", \"taints\": $t}]}}]}" ;;
*) echo '{}' ;;
esac
`
	env, calls := labfake.Lab(t, kubectl)
	state := strings.TrimPrefix(env[1], "LAB_STATE=")
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	labfake.WriteFiles(t, map[string]string{filepath.Join(bin, "ssh"): `#!/bin/sh
for x; do [ "$x" = -- ] && break; h=$x; done
shift $(($# - 1))
echo "ssh $h $1" >>` + calls + `
` + second + `case "$1" in
${FAKE_SSH_FAIL:-""}) second "${FAKE_SSH_FAIL_FROM:-1}" sshfail && exit 1 ;;
*"tee /var/lib/dra-voip/faults.json"*) cat >` + filepath.Join(fake, "faults.json") + `; exit ;;
*"crictl ps -q"*"relay-1 && echo listed") echo listed ;;
*"/proc/uptime && date"*) echo 50; echo 95 ;;
*"/proc/uptime"*) echo 48 ;;
*"cat /var/lib/dra-voip/journal/"*) echo "journal $1"; [ -z "${FAKE_JOURNAL_FAIL:-}" ] || exit 1 ;;
*"cat /var/lib/dra-voip/fault-hits.log"*) echo "$(jq -r '.[0].point' ` + filepath.Join(fake, "faults.json") + `) pause" ;;
esac
in=$(cat)
[ -z "$in" ] || echo "stdin $in" >>` + calls + `
`, filepath.Join(state, "bin", "current", "labctl"): `#!/bin/sh
echo "labctl $*" >>` + calls + `
case "$1" in etcd-*)
  [ -z "${FAKE_ETCD_FAIL:-}" ] || exit 1
  [ "$1" != etcd-restore ] || touch ` + filepath.Join(fake, "restored") + `
  echo '{"name": "d14", "op": "'"${1#etcd-}"'", "snapshot": {"hash": 5}, "started": "1970-01-01T00:02:45Z", "ended": "1970-01-01T00:02:46Z"}'; exit ;;
esac
[ "$1" = worker-revert ] && [ -n "${FAKE_REVERT_FAIL:-}" ] && exit 1
[ "$1" = worker-snapshot ] && [ -n "${FAKE_SNAPSHOT_FAIL:-}" ] && exit 1
[ "$1" = worker-snapshot-delete ] || echo $(($(cat ` + boot + ` 2>/dev/null || echo 0) + 1)) >` + boot + `
echo '{"vm": "worker-a", "name": "d14", "op": "'"${1#worker-}"'", "state": "running", "started": "1970-01-01T00:02:50Z", "ended": "'"$([ "$1" = worker-revert ] && echo 1970-01-01T00:02:55Z || echo 1970-01-01T00:01:30Z)"'"}'
`, filepath.Join(bin, "date"): `#!/bin/sh
[ "$*" != +%s.%N ] || { echo 175.5; exit; }
exec /usr/bin/date "$@"
`, filepath.Join(state, "stage", "bin", "g0run"): `#!/bin/sh
echo "g0run $*" >>` + calls + `
touch ` + filepath.Join(fake, "called") + `
while [ "$1" != -out ]; do shift; done
mkdir -p "$2" && echo '` + m07Run(t, 100, 160, nil) + `' >"$2/run.json"
exit "${FAKE_CALL_EXIT:-0}"
`, filepath.Join(state, "builds", "b1", "needs-revert"): `{"runID": "r1"}`})
	out := t.TempDir()
	// g3.sh leaves the batch of table inet dravoip there.
	labfake.WriteFiles(t, map[string]string{filepath.Join(out, "nft-worker-a.batch"): "add table inet dravoip\n"})
	script := "d14lab.sh"
	if slices.ContainsFunc(extra, func(e string) bool { return strings.HasPrefix(e, "D14_VARIANT=etcd-") }) {
		script = "d14etcdlab.sh"
	}
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", script), out)
	cmd.Env = append(append(os.Environ(), append(env, "D14_SETTLE=0", labfake.FastSleep(t))...), extra...)
	// A watch left running holds the output open past the driver's end.
	cmd.WaitDelay = 5 * time.Second
	b, err := cmd.CombinedOutput()
	t.Logf("%s", b)
	c, _ := os.ReadFile(calls)
	return out, string(c), err
}

// d14lab.sh snapshots worker-a before relay-1's grant, of its disk or
// with relay-1's Prepare paused, reverts it after the grants, and leaves
// what the D14 judge reads, with the relays' journals and logs for g3.sh.
// A variant with a cut point places its call once both relays are
// candidates, and before the revert. A disk snapshot or revert boots
// worker-a, so g3.sh's batch of table inet dravoip is loaded again after
// each; a memory snapshot or revert keeps the table.
func TestD14LabVariants(t *testing.T) {
	t.Parallel()
	// The driver waits for the taint, the watch's first event and the
	// quarantines, which the fake gives late.
	slices, bq := "get resourceslices -o json", "get blockquarantines -o json"
	sets, keep1 := "get setauthorities", "ssh dravoip@10.78.0.11 sudo cat /var/lib/dra-voip/journal/c1/ng.journal\n"
	nft := "ssh dravoip@10.78.0.11 sudo nft -f -\nstdin add table inet dravoip\n"
	memory := []string{"ssh dravoip@10.78.0.11 sudo tee /var/lib/dra-voip/faults.json", "create -f", "fault-hits.log", "get relayepochs",
		"name=voip-controller", "labctl worker-snapshot -state", "-lock-fd 3 -memory", "ssh dravoip@10.78.0.11 sudo touch /var/lib/dra-voip/d14-release", slices, slices, sets, sets, "create -f",
		"pod/relay-2", sets, "get -n voip-ns1 pod relay-2 -o json", "g0run lab m01 -state ", " -lock-fd 3 -g2 ", " -g2-mark r1 -duration 20s\n",
		"sudo cat /var/lib/dra-voip/journal/c2/ng.journal\n", "logs -n voip-ns1 relay-2 -c relay\n", keep1, "logs -n voip-ns1 relay-1 -c relay\n", "kubectl slice-event\n", "labctl worker-revert", "ssh dravoip@10.78.0.11 sudo ss -HKtnp dport = :443 && sudo touch /var/lib/dra-voip/d14-release\n",
		"fault-hits.log", bq, bq, "ssh dravoip@10.78.0.11 sudo crictl ps", "labctl worker-snapshot-delete"}
	for _, tc := range []struct {
		variant string
		want    []string
		nfts    int
		calls   int
		obs     int
	}{
		{variant: "disk", want: []string{"get relayepochs", "name=voip-controller", "labctl worker-snapshot -state", "-vm worker-a -name d14 -lock-fd 3\n",
			"logs -n dra-voip-system", nft, "create -f", slices, slices, keep1, "logs -n voip-ns1 relay-1 -c relay\n", "kubectl slice-event\n", "get blockquarantines",
			"ssh dravoip@10.78.0.11 sudo crictl inspecti -q 'dra-voip-node:t'", "get nodes worker-a --watch", "labctl worker-revert", "get node worker-a -o json\n", "logs -n dra-voip-system", nft, bq, bq,
			"ssh dravoip@10.78.0.11 sudo crictl ps -q --label io.kubernetes.pod.namespace=voip-ns1 --label io.kubernetes.pod.name=relay-1", "labctl worker-snapshot-delete"}, nfts: 2, obs: 6},
		{variant: "memory-after-witness", want: memory, calls: 1, obs: 6},
		{variant: "memory-after-base-read", want: memory, calls: 1, obs: 6},
		{variant: "memory-after-cas", want: memory, calls: 1, obs: 6},
	} {
		t.Run(tc.variant, func(t *testing.T) {
			t.Parallel()
			out, calls, err := runD14Lab(t, "D14_VARIANT="+tc.variant)
			if err != nil {
				t.Fatalf("d14lab.sh: %v\ncalls:\n%s", err, calls)
			}
			if !labfake.InOrder(calls, tc.want) {
				t.Errorf("d14lab.sh's calls are not %q in order:\n%s", tc.want, calls)
			}
			if n := strings.Count(calls, "nft -f"); n != tc.nfts {
				t.Errorf("d14lab.sh ran nft -f %d times, want %d:\n%s", n, tc.nfts, calls)
			}
			if n := strings.Count(calls, "g0run "); n != tc.calls {
				t.Errorf("d14lab.sh placed %d calls, want %d:\n%s", n, tc.calls, calls)
			}
			kept := map[string]string{"journal-worker-a-c1.ng.journal": "/c1/", "relay-voip-ns1-relay-1.log": " relay-1 "}
			if tc.calls > 0 {
				kept["journal-worker-a-c2.ng.journal"], kept["relay-voip-ns1-relay-2.log"] = "/c2/", " relay-2 "
				if b, err := os.ReadFile(filepath.Join(out, "faults.json")); err != nil || !strings.Contains(string(b), strings.TrimPrefix(tc.variant, "memory-")) {
					t.Errorf("faults.json is %s, %v; want the cut point of %s", b, err, tc.variant)
				}
			}
			for f, want := range kept {
				if b, err := os.ReadFile(filepath.Join(out, "record", f)); err != nil || !strings.Contains(string(b), want) {
					t.Errorf("record/%s is %q, %v; want %q in it", f, b, err, want)
				}
			}
			if obs, err := D14(out); err != nil || len(obs) != tc.obs || obs[1].Kind != "d14-relay-gone" || obs[1].Result != "holds" {
				t.Errorf("D14() of d14lab.sh's run = %+v, %v; want %d observations, nil, the second d14-relay-gone holding", obs, err, tc.obs)
			}
			// The fake's record has no generation; all else of the setup holds.
			if obs, _ := D14(out); tc.calls == 1 && (len(obs) < 3 || len(obs[2].Reasons) != 1 || !strings.Contains(string(obs[2].Reasons[0]), "generation")) {
				t.Errorf("D14() of d14lab.sh's run = %+v, want d14-precondition void for the generation alone", obs)
			}
			if _, err := os.Stat(filepath.Join(out, "watch-whole")); err != nil {
				t.Errorf("d14lab.sh with the slice watch running: %v; want watch-whole", err)
			}
			var after struct{ Items []any }
			if err := readJSON(filepath.Join(out, "blockquarantines-after.json"), &after); err != nil || len(after.Items) != 1 {
				t.Errorf("blockquarantines-after.json has %d items, %v; want the one the fake gives late", len(after.Items), err)
			}
		})
	}
}

// memory-call starts relay-1 before the snapshot of the memory, reads the
// record again after it, places the call once the record has another
// writeID, keeps relay-1's journal and log, and reverts once the record has
// yet another writeID. It arms no fault and closes no connection, and the
// judge takes its setup.
func TestD14LabCall(t *testing.T) {
	t.Parallel()
	out, calls, err := runD14Lab(t, "D14_VARIANT=memory-call")
	if err != nil {
		t.Fatalf("d14lab.sh: %v\ncalls:\n%s", err, calls)
	}
	want := []string{"create -f", "get setauthorities", "logs -n dra-voip-system", "labctl worker-snapshot -state", "-lock-fd 3 -memory\n",
		// eo-copy.json's, eo-next.json's and g2_call's.
		"get endpointownerships", "get endpointownerships", "get endpointownerships",
		"g0run lab m01 -state ", " -lock-fd 3 -g2 " + out + " -g2-mark r1 -duration 20s\n",
		"sudo cat /var/lib/dra-voip/journal/c1/ng.journal\n", "logs -n voip-ns1 relay-1 -c relay\n", "get endpointownerships", "get -n voip-ns1 pod relay-1 -o json\n",
		"kubectl slice-event\n", "labctl worker-revert", "ssh dravoip@10.78.0.11 sudo ss -Htnp dport = :443\n", "get blockquarantines", "sudo crictl ps -q", "logs -n dra-voip-system", "labctl worker-snapshot-delete"}
	if !labfake.InOrder(calls, want) {
		t.Errorf("d14lab.sh's calls are not %q in order:\n%s", want, calls)
	}
	for _, no := range []string{"faults.json", "d14-release", "ss -HK", "relay-2"} {
		if strings.Contains(calls, no) {
			t.Errorf("d14lab.sh memory-call ran %q:\n%s", no, calls)
		}
	}
	obs, err := D14(out)
	if err != nil || len(obs) != 6 {
		t.Fatalf("D14() of d14lab.sh's run = %+v, %v; want 6 observations, nil", obs, err)
	}
	for _, o := range obs[:3] {
		if o.Result != "holds" {
			t.Errorf("%s = %s %q, want holds", o.Kind, o.Result, o.Reasons)
		}
	}
}

// times.tsv has the events, the warnings and the BlockQuarantines on one
// timeline. Its zero is the revert's end at 175 s, and the lab host's clock
// was at 175.5 s when worker-a's were at 50 s and 95 s. What the log has from
// before the snapshot is left out, and a claim-get, which a failed read gives
// too, is no answer.
func TestD14LabTimes(t *testing.T) {
	t.Parallel()
	event := func(boot, boottime, kind, data string) string {
		return `dravoip-event {"seq":1,"bootID":"` + boot + `","boottime":` + boottime + `00000000,"kind":"` + kind + `","data":` + data + "}\n"
	}
	dir := t.TempDir()
	log, disk, watch := filepath.Join(dir, "log"), filepath.Join(dir, "disk"), filepath.Join(dir, "watch")
	after := `1970/01/01 00:01:35 WARN heartbeat not written err="connection reset"` + "\n1970/01/01 00:01:35 INFO a line\n" +
		event("b", "507", "external-lock", "{}") + event("b", "508", "claim-get", "{}") + event("b", "510", "slice-seen", "{}") +
		event("b", "511", "cas", `{"kind":"Grant","txn":"t1","ok":true}`) + event("b", "512", "cas", `{"kind":"Grant","txn":"t2","ok":false,"conflict":true}`) +
		event("b", "513", "prepare-result", `{"claim":"c1","cdiID":"x"}`) + event("b", "514", "prepare-result", `{"claim":"c1","error":"x"}`) +
		event("b", "515", "cas", `{"kind":"Cooling","txn":"t3","ok":true}`) + event("b", "520", "block-state", `{"block":"b1","to":"Quarantined"}`) + "dravoip-event {cut"
	before := `1970/01/01 00:01:20 WARN heartbeat not written err="before"` + "\n"
	labfake.WriteFiles(t, map[string]string{
		log:  before + event("b", "470", "slice-seen", "{}") + event("b", "475", "block-state", `{"block":"b0","to":"Quarantined"}`) + after,
		disk: before + event("a", "9000", "slice-seen", "{}") + after,
		watch: `{"object": {"metadata": {"uid": "u", "resourceVersion": "7"}, "status": {"witness": {"nonce": "n1", "readTime": "1970-01-01T00:02:56.25Z", "counts": [{"dialogs": 1}, {"dialogs": 2}]}}}}
{"object": {"metadata": {"uid": "u", "resourceVersion": "7"}, "status": {"witness": {"nonce": "n2", "readTime": "1970-01-01T00:02:59Z"}}}}
`})
	want := "first-answer\t1.5\tslice-seen\nwarning\t0.5\tWARN heartbeat not written err=\"connection reset\"\n" +
		"grant-cas\t1.6\tt1 ok\ngrant-cas\t1.7\tt2 conflict\nprepared\t1.8\tc1\nwitness\t1.25\t3 dialogs\nquarantined\t2.5\tb1\nblockquarantine\t2\tq1 b1 WitnessDialog\n"
	for variant, log := range map[string]string{"memory-call": log, "memory-after-cas": log, "disk": disk, "etcd-memory-after-cas": log, "etcd-disk": disk} {
		out, calls, err := runD14Lab(t, "D14_VARIANT="+variant, "FAKE_NODE_LOG="+log, "FAKE_EO_WATCH="+watch)
		if err != nil {
			t.Fatalf("%s: %v\ncalls:\n%s", variant, err, calls)
		}
		if b, err := os.ReadFile(filepath.Join(out, "times.tsv")); err != nil || string(b) != want {
			t.Errorf("%s: times.tsv is %q, %v; want %q", variant, b, err, want)
		}
	}
}

// Without a first change of the writeID in time, memory-call stops before
// the call, and without a second before the revert, with the record as last
// read.
func TestD14LabCallNoWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		writes, file, last string
		call               bool
	}{
		{"2", "eo-next.json", "w2", false},
		{"3", "eo-granted.json", "w3", true},
	} {
		out, calls, err := runD14Lab(t, "D14_VARIANT=memory-call", "FAKE_WRITES="+tc.writes, "D14_WRITE=1")
		if err == nil || strings.Contains(calls, "g0run lab") != tc.call || strings.Contains(calls, "worker-revert") || !strings.Contains(calls, "labctl worker-snapshot-delete") {
			t.Errorf("d14lab.sh with %s writes: error %v, calls\n%s\nwant an error, a call %v, no revert and the snapshot deleted", tc.writes, err, calls, tc.call)
		}
		if b, err := os.ReadFile(filepath.Join(out, tc.file)); err != nil || !strings.Contains(string(b), `"writeID": "`+tc.last+`"`) {
			t.Errorf("%s with %s writes is %s, %v; want the record as last read", tc.file, tc.writes, b, err)
		}
	}
}

// A call that failed is left to the judge: the run goes on to the revert.
func TestD14LabCallFails(t *testing.T) {
	t.Parallel()
	out, calls, err := runD14Lab(t, "D14_VARIANT=memory-after-cas", "FAKE_CALL_EXIT=3")
	if b, _ := os.ReadFile(filepath.Join(out, "call.exit")); err != nil || string(b) != "3\n" || !strings.Contains(calls, "labctl worker-revert") {
		t.Errorf("d14lab.sh with a failed call: %v, call.exit %q, calls\n%s\nwant nil, 3 and the revert", err, b, calls)
	}
}

// A journal or a relay's log whose read is cut stops the run before the
// revert, and leaves no file that g2_record takes.
func TestD14LabKeepFails(t *testing.T) {
	t.Parallel()
	for fail, file := range map[string]string{"FAKE_JOURNAL_FAIL=1": "journal-worker-a-c1.ng.journal", "FAKE_LOG_FAIL=1": "relay-voip-ns1-relay-1.log"} {
		out, calls, err := runD14Lab(t, "D14_VARIANT=disk", fail)
		if err == nil || strings.Contains(calls, "worker-revert") || !strings.Contains(calls, "labctl worker-snapshot-delete") {
			t.Errorf("d14lab.sh with %s: %v, calls\n%s\nwant an error, no revert and the snapshot deleted", fail, err, calls)
		}
		if _, err := os.Stat(filepath.Join(out, "record", file)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("record/%s with %s: %v; want none", file, fail, err)
		}
	}
}

// A disk run records worker-a from before the revert until the wait for
// dra-voip-node ends, and goes on when it did not come back.
func TestD14LabNode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		env   []string
		back  bool
		read  bool // relay-1's containers
		marks []string
	}{
		{"back", nil, true, true, []string{"revert\t", "node-ready\t", "wait-end\t"}},
		{"not back", []string{"FAKE_NOT_BACK=1", "D14_BACK=1"}, false, true, []string{"revert\t", "node-ready\t", "wait-end\t"}},
		{"worker-a not Ready", []string{"FAKE_NOT_READY=1", "D14_BACK=1"}, false, true, []string{"revert\t", "wait-end\t"}},
		{"not back, crictl fails", []string{"FAKE_NOT_BACK=1", "D14_BACK=1", "FAKE_SSH_FAIL=sudo crictl ps *"}, false, false, []string{"revert\t", "node-ready\t", "wait-end\t"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, calls, err := runD14Lab(t, append(tc.env, "D14_VARIANT=disk")...)
			if err != nil {
				t.Fatalf("d14lab.sh: %v\ncalls:\n%s", err, calls)
			}
			if _, err := os.Stat(filepath.Join(out, "node-back")); (err == nil) != tc.back {
				t.Errorf("node-back: %v, want it there %t", err, tc.back)
			}
			if _, err := os.Stat(filepath.Join(out, "relay-1-crictl.txt")); (err == nil) != tc.read {
				t.Errorf("relay-1-crictl.txt: %v, want it there %t", err, tc.read)
			}
			for f, want := range map[string]string{"boot-before.txt": "boot-1\n", "image-nodes.txt": "worker-a\n", "nodes-whole": ""} {
				if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || string(b) != want {
					t.Errorf("%s is %q, %v; want %q", f, b, err, want)
				}
			}
			m, _ := os.ReadFile(filepath.Join(out, "marks.tsv"))
			if !labfake.InOrder(string(m), tc.marks) || strings.Count(string(m), "\n") != len(tc.marks) {
				t.Errorf("marks.tsv is %q, want %q alone", m, tc.marks)
			}
			for _, f := range []string{"node-pods.json", "nodes-watch.json", "blockquarantines-after.json", "eo-after.json", "node-after.log"} {
				if _, err := os.Stat(filepath.Join(out, f)); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// A disk run whose dra-voip-node did not come back goes on when its log
// cannot be read. What was printed of the log is then not named as the
// whole of it.
func TestD14LabNodeLog(t *testing.T) {
	t.Parallel()
	const lines = `dravoip-event {"seq":1,"process":"p1","kind":"lock","bootID":"boot-2","data":{}}` + "\n"
	for _, tc := range []struct {
		name, lines, exit string
		env               []string
		file              string // the one that there is
		ok                bool
	}{
		{"read", lines, "0", []string{"D14_VARIANT=disk", "FAKE_NOT_BACK=1", "D14_BACK=1"}, "node-after.log", true},
		{"cut", lines, "1", []string{"D14_VARIANT=disk", "FAKE_NOT_BACK=1", "D14_BACK=1"}, "node-after.log.part", true},
		{"no log", "", "1", []string{"D14_VARIANT=disk", "FAKE_NOT_BACK=1", "D14_BACK=1"}, "node-after.log", true},
		{"back, cut", lines, "1", []string{"D14_VARIANT=disk"}, "node-after.log.part", false},
		{"back, no log", "", "1", []string{"D14_VARIANT=disk"}, "node-after.log.part", false},
		{"memory, cut", lines, "1", []string{"D14_VARIANT=memory-after-cas"}, "node-after.log.part", false},
		{"memory, no log", "", "1", []string{"D14_VARIANT=memory-after-cas"}, "node-after.log.part", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, calls, err := runD14Lab(t, append(tc.env, "FAKE_LAST_LOG="+tc.lines, "FAKE_LAST_LOG_EXIT="+tc.exit)...)
			if (err == nil) != tc.ok {
				t.Fatalf("d14lab.sh: %v, want it to end well %t\ncalls:\n%s", err, tc.ok, calls)
			}
			for _, f := range []string{"node-after.log", "node-after.log.part"} {
				b, err := os.ReadFile(filepath.Join(out, f))
				if (err == nil) != (f == tc.file) || err == nil && string(b) != tc.lines {
					t.Errorf("%s is %q, %v; want only %s, with %q", f, b, err, tc.file, tc.lines)
				}
			}
			steps, err := os.ReadFile(filepath.Join(out, "steps.txt"))
			if want := tc.ok && tc.file != "node-after.log"; err != nil || strings.Contains(string(steps), "node-after.log.part") != want {
				t.Errorf("steps.txt is %q, %v; want it to name the part %t", steps, err, want)
			}
		})
	}
}

// A run whose voip-controller was on worker-a at the snapshot is judged
// void for that alone.
func TestD14LabControllerOnWorker(t *testing.T) {
	t.Parallel()
	out, calls, err := runD14Lab(t, "D14_VARIANT=memory-after-witness", "FAKE_CONTROLLER_NODE=worker-a")
	if err != nil {
		t.Fatalf("d14lab.sh: %v\ncalls:\n%s", err, calls)
	}
	obs, err := D14(out)
	if err != nil || len(obs) != 1 || obs[0].Kind != "d14-placement" || obs[0].Result != "void" ||
		len(obs[0].Reasons) != 1 || !strings.Contains(string(obs[0].Reasons[0]), "voip-controller ran on worker-a") {
		t.Errorf("D14() of a run with voip-controller on worker-a = %+v, %v; want only d14-placement void for it", obs, err)
	}
}

// The paused Prepare waits for the release file at the variant's fault
// point.
func TestD14LabFaults(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"after-witness", "after-base-read", "after-cas"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			out, calls, err := runD14Lab(t, "D14_VARIANT=memory-"+point)
			if err != nil {
				t.Fatalf("d14lab.sh: %v\ncalls:\n%s", err, calls)
			}
			b, err := os.ReadFile(filepath.Join(out, "faults.json"))
			want := `[{"point":"prepare/` + point + `","action":"pause","count":1,"file":"/var/lib/dra-voip/d14-release"}]`
			if err != nil || strings.Join(strings.Fields(string(b)), "") != want {
				t.Errorf("d14lab.sh memory-%s: faults.json %s, %v; want %s", point, b, err, want)
			}
			if obs, err := D14(out); err != nil || len(obs) != 6 {
				t.Errorf("D14() of d14lab.sh's run = %d observations, %v; want 6, nil", len(obs), err)
			}
		})
	}
}

// A slice watch that ended early leaves no watch-whole.
func TestD14LabWatchEnded(t *testing.T) {
	t.Parallel()
	out, calls, err := runD14Lab(t, "D14_VARIANT=disk", "FAKE_WATCH_ENDS=1")
	if err != nil {
		t.Fatalf("d14lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if _, err := os.Stat(filepath.Join(out, "watch-whole")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("d14lab.sh with the slice watch ended: stat watch-whole = %v, want it missing", err)
	}
}

// A watch that lacks the last version of its object leaves no watch-whole.
func TestD14LabWatchBehind(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"disk", "etcd-disk"} {
		for _, kind := range []string{"resourceslices", "endpointownerships"} {
			t.Run(variant+" "+kind, func(t *testing.T) {
				t.Parallel()
				out, calls, err := runD14Lab(t, "D14_VARIANT="+variant, "FAKE_NEWER="+kind)
				if err != nil {
					t.Fatalf("d14lab.sh: %v\ncalls:\n%s", err, calls)
				}
				if _, err := os.Stat(filepath.Join(out, "watch-whole")); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("d14lab.sh: stat watch-whole = %v, want it missing", err)
				}
			})
		}
	}
}

func TestD14LabNodeWatchBehind(t *testing.T) {
	t.Parallel()
	out, calls, err := runD14Lab(t, "D14_VARIANT=disk", "FAKE_NEWER=nodes")
	if err != nil {
		t.Fatalf("d14lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if _, err := os.Stat(filepath.Join(out, "nodes-whole")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("d14lab.sh: stat nodes-whole = %v, want it missing", err)
	}
}

// A failed disk revert still deletes the snapshot. A disk run wrote no
// faults.json, so it has none to remove.
func TestD14LabDeletesSnapshot(t *testing.T) {
	t.Parallel()
	_, calls, err := runD14Lab(t, "D14_VARIANT=disk", "FAKE_REVERT_FAIL=1")
	if err == nil || !strings.Contains(calls, "labctl worker-snapshot-delete") || strings.Contains(calls, "faults.json") {
		t.Errorf("d14lab.sh with a failed revert: error %v, calls\n%s\nwant an error, the snapshot deleted and no faults.json call", err, calls)
	}
}

// A run that stops after faults.json was written releases the paused
// Prepare and removes the file, and a failed removal does not keep the
// snapshot.
func TestD14LabDisarms(t *testing.T) {
	t.Parallel()
	disarm := "ssh dravoip@10.78.0.11 sudo touch /var/lib/dra-voip/d14-release; sudo rm -f /var/lib/dra-voip/faults.json /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/fault-hits.log\n"
	for _, tc := range []struct {
		fail []string
		want []string
	}{
		{fail: []string{"FAKE_CREATE_FAIL=1"}, want: []string{"ssh dravoip@10.78.0.11 sudo tee /var/lib/dra-voip/faults.json", "create -f", disarm}},
		{fail: []string{"FAKE_SNAPSHOT_FAIL=1"}, want: []string{"ssh dravoip@10.78.0.11 sudo tee /var/lib/dra-voip/faults.json", "-lock-fd 3 -memory", disarm}},
		{fail: []string{"FAKE_REVERT_FAIL=1", "FAKE_SSH_FAIL=sudo touch *;*"}, want: []string{"labctl worker-revert", disarm, "labctl worker-snapshot-delete"}},
	} {
		_, calls, err := runD14Lab(t, append(tc.fail, "D14_VARIANT=memory-after-witness")...)
		if err == nil || !labfake.InOrder(calls, tc.want) {
			t.Errorf("d14lab.sh with %v: error %v, calls\n%s\nwant an error and %q in order", tc.fail, err, calls, tc.want)
		}
	}
}

// A memory run arms worker-a with no faults.json, release file or hit
// left from before, and removes what it left once it has copied what the
// judge reads, without touching the release file after that.
func TestD14LabCleansWorker(t *testing.T) {
	t.Parallel()
	_, calls, err := runD14Lab(t, "D14_VARIANT=memory-after-cas")
	rm := "ssh dravoip@10.78.0.11 sudo rm -f /var/lib/dra-voip/faults.json /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/fault-hits.log /var/lib/dra-voip/d14-release\n"
	want := []string{rm, "ssh dravoip@10.78.0.11 sudo tee /var/lib/dra-voip/faults.json.tmp >/dev/null && sudo mv /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/faults.json\n",
		"labctl worker-revert", "ssh dravoip@10.78.0.11 sudo cat /var/lib/dra-voip/fault-hits.log", "ssh dravoip@10.78.0.11 sudo crictl ps", "ssh dravoip@10.78.0.11 sudo journalctl", rm}
	last := strings.LastIndex(calls, rm)
	if err != nil || !labfake.InOrder(calls, want) || strings.Contains(calls[last+len(rm):], "d14-release") {
		t.Errorf("d14lab.sh memory-after-cas: error %v, calls\n%s\nwant %q in order and no release file after the last", err, calls, want)
	}
}

// A run that cannot clean worker-a fails, before it arms and at its end.
func TestD14LabCleanFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from  string
		armed bool
	}{{from: "1"}, {from: "2", armed: true}} {
		_, calls, err := runD14Lab(t, "D14_VARIANT=memory-after-cas", "FAKE_SSH_FAIL=sudo rm -f /var/lib/dra-voip/faults.json *", "FAKE_SSH_FAIL_FROM="+tc.from)
		if armed := strings.Contains(calls, "sudo tee /var/lib/dra-voip/faults.json"); err == nil || armed != tc.armed {
			t.Errorf("d14lab.sh with removal %s failing: error %v, armed %t; want an error, armed %t; calls\n%s", tc.from, err, armed, tc.armed, calls)
		}
	}
}

// A failed load of table inet dravoip, before relay-1 or after the
// revert, stops the run there, and the snapshot is still deleted.
func TestD14LabNftFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, before string
	}{
		{from: "1", before: "create -f"},
		{from: "2", before: "crictl ps"},
	} {
		_, calls, err := runD14Lab(t, "D14_VARIANT=disk", "FAKE_SSH_FAIL=*nft -f -*", "FAKE_SSH_FAIL_FROM="+tc.from)
		if n := strconv.Itoa(strings.Count(calls, "nft -f")); err == nil || n != tc.from || strings.Contains(calls, tc.before) || !strings.Contains(calls, "labctl worker-snapshot-delete") {
			t.Errorf("d14lab.sh with nft load %s failed: error %v, calls\n%s\nwant an error, no load or %q after it and the snapshot deleted", tc.from, err, calls, tc.before)
		}
	}
}

func TestD14LabUnknownVariant(t *testing.T) {
	_, calls, err := runD14Lab(t, "D14_VARIANT=memory")
	if err == nil || calls != "" {
		t.Errorf("d14lab.sh with D14_VARIANT=memory: error %v, calls %q; want an error and no call", err, calls)
	}
}
