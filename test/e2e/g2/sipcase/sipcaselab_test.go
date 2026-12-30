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

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// labKubectl has relay-1 on worker-a, once created, and worker-b's block b2,
// which m19-mixed's relay-2 gets. After the call it cannot get NO_KIND.
// Kamailio's container restarts by the second look at its Pod after the signal
// and is Ready by the third, and QUARANTINE is there from the second look on.
const labKubectl = `case "$*" in
  *"get ${NO_KIND:-none} -o json") [ ! -e "$OUT/labcap.exit" ] || exit 1 ;;
esac
case "$*" in
  *" create -f -") jq -r '"relay \(.metadata.namespace)/\(.metadata.name) on \(.spec.nodeNames)"' >>"$CALLS" ;;
  *"get -n voip-ns1 pod relay-1 -o jsonpath"*) echo claim-relay-1 ;;
  *"get -n voip-ns1 pod relay-1 -o json") echo '{"kind": "Pod"}'; exit ${POD_EXIT:-0} ;;
  *"get -n voip-ns"*" pod relay-"[23]" -o jsonpath"*) echo "$*" | sed 's/.* pod \(relay-.\) .*/claim-\1/' ;;
  *"get -n voip-ns"*" pod relay-"[23]" -o json") echo '{"kind": "Pod"}' ;;
  *"logs -n voip-ns2 relay-2 -c relay") echo "holding epoch e2" ;;
  *" resourceclaim -o json claim-relay-"[23]) echo "{\"metadata\": {\"uid\": \"${*##* }\"}}" ;;
  *"get deployment -n dra-voip-system voip-controller -o json") jq -n --arg i "$(cat "$OUT/chart-image" 2>/dev/null || echo first)" '{spec: {template: {spec: {containers: [{args: ["-v=2", "--rtpengine-image=\($i)"]}]}}}}' ;;
  *"logs -n voip-ns1 relay-1 -c relay") printf 'holding an epoch\n%s\n' "$RELAY_1_LOG"; exit ${LOG_EXIT:-0} ;;
  *" resourceclaim -o json claim-relay-1") echo '{"metadata": {"uid": "claim-relay-1"}}' ;;
  *"get setauthorities -o json") echo '{"items": [{"spec": {"claimUID": "claim-relay-1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched", "incarnation": "2-b"}},
    {"spec": {"claimUID": "claim-relay-2", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched", "incarnation": "2-b"}},
    {"spec": {"claimUID": "claim-relay-3", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched", "incarnation": "2-b"}}]}' ;;
  *"get relayepochs -o json") echo '{"items": [{"spec": {"claimUID": "claim-relay-1", "epoch": "e1", "node": "worker-a", "block": "b1"}},
    {"spec": {"claimUID": "claim-relay-2", "epoch": "e2", "node": "worker-b", "block": "b2"}}]}' ;;
  *"kamcmd htable.get tok boot") i=1-a; ! grep -q "crictl stop" "$CALLS" || i=2-b
    printf '{\n\titem: {\n\t\tname: boot\n\t\tvalue: %s\n\t}\n}\n' "$i" ;;
  *"kamcmd rtpengine.get_hash_total") if [ -e "$OUT/total-after.txt" ]; then echo 0; else echo 1; fi ;;
  *"get pod -n dra-voip-system -l "*)
    case $NO_LAYER in
      error) exit 1 ;;
      empty) echo '{"items": []}' ;;
      *) echo '{"items": [{"metadata": {"name": "layer-1", "namespace": "dra-voip-system"}}]}' ;;
    esac ;;
  *"get pod -n voip-ns1 --field-selector metadata.name=relay-1 -o json") echo '{"items": [{"metadata": {"name": "relay-1", "namespace": "voip-ns1"}}]}' ;;
  *"get pod -n kamailio -l "*) n=0 ready=True
    if grep -q 'pgrep -o -x kamailio' "$CALLS"; then
      echo >>"$OUT/looks"
      case $(wc -l <"$OUT/looks") in
        1) ;;
        2) n=1 ready=False ;;
        *) n=1; echo 2026-12-25T00:00:20Z >"$OUT/now" ;;
      esac
    fi
    echo "{\"items\": [{\"metadata\": {\"name\": \"kamailio-1\", \"namespace\": \"kamailio\"}, \"spec\": {\"nodeName\": \"cp\"}, \"status\": {
      \"containerStatuses\": [{\"restartCount\": $n}], \"conditions\": [{\"type\": \"Ready\", \"status\": \"$ready\"}]}}]}" ;;
  *"get blockquarantines -o json") [ -e "$OUT/looked" ] || QUARANTINE=
    touch "$OUT/looked"
    echo "{\"items\": [${QUARANTINE:-}]}" ;;
  *"logs -n kamailio deploy/kamailio -c kamailio") echo "G2-READY" ;;
  *"get resourceslices -o json") echo '{"items": [{"spec": {"devices": [
    {"name": "b2", "attributes": {"relayBackendPort": {"int": 25212}}}, {"name": "b1", "attributes": {"relayBackendPort": {"int": 25111}}}]}}]}' ;;
  *"get controlterm kamailio-0 -o json") i=1-a; ! grep -q "crictl stop" "$CALLS" || i=2-b; echo '{"status": {"admission": "Open", "incarnation": "'$i'"}}' ;;
  *"get pods -n kamailio "*) n=0; ! grep -q "crictl stop" "$CALLS" || n=1
    echo '{"items": [{"spec": {"nodeName": "cp"}, "status": {"containerStatuses": [{"name": "kamailio", "restartCount": '$n'}]}}]}' ;;
  *"get endpointownerships -o json") echo '{"items": [
    {"spec": {"blocks": [{"name": "b2", "advertisedIP": "10.77.0.12", "gateIngress": {"port": 25202}, "mediaFirst": 31000, "mediaLast": 31099, "kamailioSetID": 8}]}},
    {"spec": {"blocks": [{"name": "b1", "advertisedIP": "10.77.0.11", "gateIngress": {"bindIP": "10.77.0.11", "port": 25101}, "mediaFirst": 30000, "mediaLast": 30099, "kamailioSetID": 7}]}}]}' ;;
esac`

// sipcaseLab runs sipcaselab.sh for variant on a fake lab. END is the end
// of ua-a's call step by its clock, NOW the host's time, LABCAP_EXIT
// labcap's exit status, and JOURNAL the relay's journal on worker-a.
// BESIDE_EXIT is the exit status of a call beside ua-a's, whose Call-ID is its
// directory's name, or stuck for one that stops the driver, HELM_FAILS and
// HELM_HANGS the end of the image that helm does not set, and NO_COUNTS a
// tcpdump on worker-a that ends without its counts. The fakes end by
// themselves after a while, so that a driver that leaves one running does
// not hang the test.
func sipcaseLab(t *testing.T, variant string, env ...string) (out, calls string, err error) {
	t.Helper()
	lenv, log := labfake.Lab(t, labKubectl)
	state := filepath.Dir(log)
	bin, _, _ := strings.Cut(strings.TrimPrefix(lenv[0], "PATH="), string(os.PathListSeparator))
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(bin, "ssh"): `#!/bin/bash
read -r cmd
echo "ssh ${*: -3:1} $cmd" >>"$CALLS"
if [[ $cmd == "ss "* ]]; then
  printf 'UNCONN 0 0 10.77.0.11:%d 0.0.0.0:*\n' 25101 30000 30099 30100
  exit
fi
case $cmd in
"crictl pods "*) echo sandbox-1; exit ;;
*"pgrep -o -x kamailio"*) exit ${END_EXIT:-0} ;;
"crictl stop "*) exit ;;
"procs() {"*) printf '41 900 voip-relay\n42 950 rtpengine\n'; exit ;;
"read -r up _ "*) echo true 1798156811000000000 1000; exit ;;
esac
if [[ $cmd == *"exec tcpdump"* ]]; then
  echo "listening on it" >&2
  counted=
  for _ in {1..400}; do
    [[ ! -e $OUT/interrupted ]] || break
    [[ -n $counted || ! -e $OUT/asked ]] || { echo "tcpdump: 0 packets captured, 0 packets received by filter, 0 packets dropped by kernel" >&2; counted=1; }
    /bin/sleep 0.05
  done
  echo "tcpdump stopped" >>"$CALLS"
  [[ -n $NO_COUNTS ]] || echo "5 packets captured" >&2
  exit
fi
[[ $cmd != *"kill -USR1"* ]] || touch "$OUT/asked"
[[ $cmd != *"kill -INT"* ]] || touch "$OUT/interrupted"
[[ ${*: -3:1} != dravoip@10.78.0.12 ]] || JOURNAL=journal-2
[[ ${*: -3:1} == dravoip@10.78.0.1[12] && -n $JOURNAL ]] && echo "$JOURNAL"
`,
		filepath.Join(bin, "helm"): `#!/bin/bash
[[ $* =~ rtpengineImage=([^ ]+) ]]
image=${BASH_REMATCH[1]}
echo "helm $image" >>"$CALLS"
[[ $image != *"$HELM_FAILS" ]] || exit 1
if [[ $image == *"$HELM_HANGS" ]]; then
  # The driver cannot give ua-a its next trigger.
  mv "$OUT/triggers" "$OUT/triggers.gone"
  trap 'echo "helm stopped" >>"$CALLS"; exit 1' TERM
  for _ in {1..400}; do /bin/sleep 0.05; done
fi
echo "$image" >"$OUT/chart-image"
`,
		filepath.Join(bin, "scp"): `#!/bin/bash
echo "scp ${*: -2}" >>"$CALLS"
`,
		// The driver's polls sleep 2 s or 0.5 s; its waits for a trigger's
		// time are not slept.
		filepath.Join(bin, "sleep"): `#!/bin/bash
[[ $1 != 2 && $1 != 0.5 ]] || exec /bin/sleep 0.05
echo "sleep $1" >>"$CALLS"
`,
		// The host's time stands still at NOW, and at 20 s once Kamailio
		// restarted.
		filepath.Join(bin, "date"): `#!/bin/bash
[[ $1 != +%s.%N ]] || set -- -d "$(cat "$OUT/now" 2>/dev/null || echo "$NOW")" "$@"
exec /bin/date "$@"
`,
		filepath.Join(bin, "tcpdump"): `#!/bin/bash
echo "d7:call-id6:call-17:command6:deletee"
`,
		filepath.Join(state, "stage", "bin", "labcap"): `#!/bin/bash
echo "labcap $*" >>"$CALLS"
mkdir -p "$OUT/capture"
touch "$OUT/capture/bridge.pcap" "$OUT/capture/ready"
echo "0 packets captured" >"$OUT/capture/tcpdump.stderr"
[[ -z $LABCAP_DIES ]] || exit 1
trap 'echo "labcap stopped" >>"$CALLS"; exit $LABCAP_EXIT' TERM
for _ in {1..400}; do /bin/sleep 0.05; done
`,
		filepath.Join(state, "stage", "bin", "gatefault"): `#!/bin/bash
echo "$*"
`,
		filepath.Join(state, "stage", "bin", "probe"): `#!/bin/bash
echo "probe $*" >>"$CALLS"
[[ ! -e /dev/fd/3 ]] || echo "probe has the lock" >>"$CALLS"
[[ $1 != "$PROBE_DIES" ]] || exit 1
trap 'echo "probe stopped" >>"$CALLS"; echo "final" >"$4"; exit 0' TERM
for _ in {1..400}; do /bin/sleep 0.05; done
`,
		filepath.Join(state, "stage", "bin", "sipcase"): `#!/bin/bash
echo "sipcase $*" >>"$CALLS"
[[ $1 == lab ]] || exit "$QUERY_EXIT"
while [[ $1 != -out ]]; do shift; done
if [[ $2 != "$OUT" ]]; then
  trap 'echo "call beside stopped" >>"$CALLS"; exit 1' TERM
  mkdir -p "$2/ua-c/out" "$2/live/ua-c" "$2/triggers"
  echo run-beside >"$2/run-id"
  echo "{\"id\": \"call\", \"callID\": \"${2##*/}\"}" | tee "$2/live/ua-c/steps.jsonl" >"$2/ua-c/out/steps.jsonl"
  [[ $SIPCASE_VARIANT != m14-* || $2 == */cancel-in-offer ]] || until [[ -e $2/triggers/m14-bye ]]; do /bin/sleep 0.05; done
  [[ $2 != */held ]] || until [[ -e $2/triggers/m13-bye ]]; do /bin/sleep 0.05; done
  [[ $BESIDE_EXIT != stuck ]] || { kill "$PPID"; for _ in {1..200}; do /bin/sleep 0.05; done; }
  exit "$BESIDE_EXIT"
fi
trap 'echo "sipcase lab stopped" >>"$CALLS"; exit 1' TERM
mkdir -p "$OUT/live/ua-a"
mkdir "$OUT/triggers" || exit 1
echo run-1 >"$OUT/run-id"
echo '{"Network": "dravoip-g0b", "Relays": null}' >"$OUT/topology.json"
echo "{\"id\": \"call\", \"end\": \"$END\", \"callID\": \"call-1\"}" >"$OUT/live/ua-a/steps.jsonl"
for _ in {1..200}; do
  ! ls "$OUT"/triggers/*-bye >/dev/null 2>&1 || exit "$LAB_EXIT"
  /bin/sleep 0.05
done
`})
	out = t.TempDir()
	if slices.Contains(env, "USED=1") {
		if err := os.Mkdir(filepath.Join(out, "scripts"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(out, "images-worker-a.txt"):   "localhost/dra-voip/rtpengine:mr26.0.1.33 sha256:e0\nlocalhost/dra-voip/rtpengine-26.3:mr26.3.1.8 sha256:e3\n",
		filepath.Join(state, "stage", "images.env"): "RTPENGINE_ROLLBACK=localhost/dra-voip/rtpengine-26.3:mr26.3.1.8\n"})
	cmd := exec.CommandContext(t.Context(), filepath.Join("..", "sipcaselab.sh"), out)
	cmd.Env = slices.Concat(os.Environ(), lenv, []string{"CALLS=" + log, "OUT=" + out, "SIPCASE_VARIANT=" + variant,
		"END=2026-12-25T00:00:00Z", "NOW=2026-12-25T00:00:00Z", "JOURNAL=journal-1", "LABCAP_EXIT=0", "LABCAP_DIES=", "PROBE_DIES=", "LAB_EXIT=0", "QUERY_EXIT=0", "BESIDE_EXIT=0", "NO_COUNTS=", "HELM_FAILS=none", "HELM_HANGS=none", "RELAY_1_LOG=call-1"}, env)
	lock, err := os.Create(filepath.Join(t.TempDir(), "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	cmd.ExtraFiles = []*os.File{lock} // fd 3, as the runner's lab lock
	msg, err := cmd.CombinedOutput()
	if werr := os.WriteFile(filepath.Join(out, "driver.log"), msg, 0o644); werr != nil {
		t.Fatal(werr)
	}
	if err != nil {
		err = fmt.Errorf("%w: %s", err, msg)
	}
	b, _ := os.ReadFile(log)
	return out, string(b), err
}

// sameScripts checks that ua-a and ua-b got sipua's scripts a and b.
func sameScripts(t *testing.T, variant, out, a, b string) {
	t.Helper()
	for ua, script := range map[string]string{"ua-a": a, "ua-b": b} {
		want, err := os.ReadFile(filepath.Join("..", "..", "..", "media", "sipua", "testdata", script))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(out, "scripts", ua+".json"))
		if err != nil {
			t.Errorf("%s: %v", variant, err)
		} else if !bytes.Equal(got, want) {
			t.Errorf("%s: scripts/%s.json is not %s:\n%s", variant, ua, script, got)
		}
	}
}

// sleeps returns how long the driver waited before each trigger and query,
// without the whole seconds between two samples of the host's load.
func sleeps(calls string) (got []string) {
	for _, m := range regexp.MustCompile(`sleep (\d+\.\d{3})\n`).FindAllStringSubmatch(calls, -1) {
		got = append(got, m[1])
	}
	return got
}

// ua-a's clock does not move the triggers.
func TestSipcaseLabClock(t *testing.T) {
	for _, end := range []string{"2026-12-24T23:00:00Z", "2026-12-24T23:59:58Z", "2026-12-25T00:00:02Z", "2026-12-25T01:00:00Z"} {
		_, calls, err := sipcaseLab(t, "ng13-refused", "END="+end)
		if got, want := sleeps(calls), []string{"10.000", "20.000", "30.000"}; err != nil || !slices.Equal(got, want) {
			t.Errorf("ua-a's call step ended at %s by its clock: %v, waits %q, want %q", end, err, got, want)
		}
	}
}

func TestSipcaseLab(t *testing.T) {
	for _, c := range []struct {
		variant, limit, scripts string
		triggers, waits         []string
	}{
		{"m06-long", "65m", " -a OUT/scripts/ua-a.json", []string{"m06-bye"}, []string{"3700.000"}},
		{"m06-hold", "15m", " -a OUT/scripts/ua-a.json", []string{"m06-bye", "m06-hold", "m06-resume"},
			[]string{"10.000", "305.000", "340.000", "600.000"}},
		{"m09", "3m", " -a OUT/scripts/ua-a.json", []string{"m09-bye", "m09-hold", "m09-reinvite-1", "m09-reinvite-2", "m09-resume"},
			[]string{"10.000", "20.000", "30.000", "40.000", "50.000"}},
		{"m13-refuse", "3m", " -a OUT/scripts/ua-a.json -b OUT/scripts/ua-b.json", []string{"m13-bye", "m13-reinvite-1", "m13-reinvite-2"}, []string{"10.000", "20.000", "25.000", "30.000"}},
		{"m19-refuse", "3m", " -a OUT/scripts/ua-a.json -b OUT/scripts/ua-b.json", []string{"m13-bye", "m13-reinvite-1", "m13-reinvite-2"},
			[]string{"8.000", "10.000", "15.000", "20.000", "25.000", "26.000", "30.000"}},
		{"ng15-untracked", "3m", " -a OUT/scripts/ua-a.json -b OUT/scripts/ua-b.json", []string{"m13-bye", "m13-reinvite-1", "m13-reinvite-2"},
			[]string{"8.000", "10.000", "15.000", "20.000", "25.000", "26.000", "30.000"}},
		{"ng14-cancel", "3m", " -a OUT/scripts/ua-a.json -b OUT/scripts/ua-b.json", []string{"ng14-bye", "ng14-reinvite-1", "ng14-reinvite-2"}, []string{"10.000", "20.000", "25.000", "30.000"}},
		{"ng13-refused", "3m", " -a OUT/scripts/ua-a.json", []string{"ng13-bye", "ng13-reinvite-1", "ng13-reinvite-2"}, []string{"10.000", "20.000", "30.000"}},
		{"m09-change", "3m", " -a OUT/scripts/ua-a.json", []string{"m09-change-bye", "m09-change-reinvite-1", "m09-change-reinvite-2"},
			[]string{"5.000", "13.000", "15.000", "27.000", "30.000"}},
		{"m09-refused", "3m", " -a OUT/scripts/ua-a.json -b OUT/scripts/ua-b.json",
			[]string{"m09-refused-bye", "m09-refused-refuse", "m09-refused-reinvite-1", "m09-refused-reinvite-2", "m09-refused-reinvite-3", "m09-refused-reinvite-4"},
			[]string{"5.000", "13.000", "14.000", "16.000", "18.000", "20.000", "22.000", "25.000", "28.000", "30.000"}},
		{"m09-restart", "3m", " -a OUT/scripts/ua-a.json -b OUT/scripts/ua-b.json",
			[]string{"m09-restart-bye", "m09-restart-refuse", "m09-restart-reinvite-1", "m09-restart-reinvite-2"},
			[]string{"5.000", "13.000", "14.000", "15.000", "82.000", "85.000", "90.000"}},
	} {
		t.Run(c.variant, func(t *testing.T) {
			out, calls, err := sipcaseLab(t, c.variant)
			if err != nil {
				t.Fatal(err)
			}
			calls = strings.ReplaceAll(calls, out, "OUT")
			state := calls[strings.Index(calls, "labcap -state ")+len("labcap -state "):]
			state, _, _ = strings.Cut(state, " ")
			calls = strings.ReplaceAll(calls, state, "STATE")
			want := []string{"labcap -state STATE -out OUT -relays OUT/endpointownerships.json -ssh STATE/builds/b1/ssh\n", "relay voip-ns1/relay-1 on [\"worker-a\"]\n",
				"sipcase lab -ssh STATE/builds/b1/ssh -sipua STATE/stage/bin/sipua -out OUT -limit " + c.limit + c.scripts + "\n",
				"labcap stopped\n", "ssh dravoip@10.78.0.11 cat /var/lib/dra-voip/journal/claim-relay-1/ng.journal\n"}
			if !labfake.InOrder(calls, want) {
				t.Errorf("calls\n%s\nwant in order %q", calls, want)
			}
			if strings.Contains(calls, "probe has the lock\n") {
				t.Errorf("calls\n%s\nwant no probe with the lab lock", calls)
			}
			for vm, ip := range map[string]string{"worker-a": "10.78.0.11", "ua-1": "10.78.0.21", "ua-2": "10.78.0.22"} {
				file := "clock/probe-" + vm + ".txt"
				b, err := os.ReadFile(filepath.Join(out, file))
				if !strings.Contains(calls, "probe "+ip+" 9500 2000 OUT/"+file+"\n") || string(b) != "final\n" {
					t.Errorf("%s = %q, %v; calls\n%s\nwant the clock of %s probed until the call's end", file, b, err, calls, vm)
				}
			}
			query := "sipcase query -capture OUT/capture/bridge.pcap -relay 10.77.0.11:25101 -claim claim-relay-1 -epoch e1 -call call-1 -out OUT ssh "
			put := "scp STATE/stage/bin/ngquery dravoip@10.78.0.10:/tmp/ngquery\n"
			queries := len(c.waits) - len(c.triggers)
			if c.variant == "m19-refuse" || c.variant == "ng15-untracked" {
				queries -= 3 // its counts of sockets
			}
			if c.variant == "m06-hold" {
				queries-- // its second call
			}
			if c.variant == "m09-restart" {
				queries--
				const stop = "ssh dravoip@10.78.0.10 crictl stop --timeout 10 "
				b, err := os.ReadFile(filepath.Join(out, "restart.json"))
				if strings.Count(calls, stop) != 1 || err != nil || !strings.Contains(string(b), `"after": "2-b"`) {
					t.Errorf("restart.json = %s, %v; calls\n%s\nwant Kamailio's container stopped once on cp and its new incarnation", b, err, calls)
				}
			}
			boots := map[string]string{"before": "1-a", "after": "1-a"}
			switch {
			case c.variant == "m09-restart":
				boots["after"] = "2-b"
			case !strings.HasPrefix(c.variant, "m09-"):
				clear(boots)
			}
			const read = "kamcmd htable.get tok boot\n"
			if strings.Count(calls, read) != len(boots) || len(boots) > 0 && !labfake.InOrder(calls, []string{read, "sipcase lab ", read, "labcap stopped\n"}) {
				t.Errorf("calls\n%s\nwant Kamailio's incarnation read %d times, before and after the call", calls, len(boots))
			}
			for when, inc := range boots {
				if b, err := os.ReadFile(filepath.Join(out, "kamailio-boot-"+when+".txt")); err != nil || !strings.Contains(string(b), "value: "+inc+"\n") {
					t.Errorf("kamailio-boot-%s.txt = %q, %v; want %s", when, b, err, inc)
				}
				n := `"restartCount": ` + map[string]string{"1-a": "0", "2-b": "1"}[inc] + "}"
				if b, err := os.ReadFile(filepath.Join(out, "kamailio-pods-"+when+".json")); err != nil || !strings.Contains(string(b), n) {
					t.Errorf("kamailio-pods-%s.json = %q, %v; want %s", when, b, err, n)
				}
			}
			queried := queries > 0
			if strings.Count(calls, query) != queries || strings.Contains(calls, " dravoip@10.78.0.10 /tmp/ngquery\n") != queried || strings.Contains(calls, put) != queried {
				t.Errorf("calls\n%s\nwant ngquery put on cp if the relay is queried, and %d queries of relay-1 from there", calls, queries)
			}
			if c.variant == "m19-refuse" || c.variant == "ng15-untracked" {
				for f, want := range map[string]string{"relay-pod.json": `{"kind": "Pod"}`, "relay.log": "holding an epoch", "sockets/after-2.txt": "10.77.0.11:30100",
					"steps.txt": "media sockets of the relay before: 2\nmedia sockets of the relay after-1: 2\n"} {
					if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || !strings.Contains(string(b), want) {
						t.Errorf("%s = %q, %v; want %q in it", f, b, err, want)
					}
				}
			}
			if got := sleeps(calls); !slices.Equal(got, c.waits) {
				t.Errorf("waits %q, want %q", got, c.waits)
			}
			var got []string
			ents, _ := os.ReadDir(filepath.Join(out, "triggers"))
			for _, e := range ents {
				got = append(got, e.Name())
			}
			if !slices.Equal(got, c.triggers) {
				t.Errorf("triggers %q, want %q", got, c.triggers)
			}
			// A second stop could signal another process.
			if b, err := os.ReadFile(filepath.Join(out, "driver.log")); err != nil || strings.Contains(string(b), "No such process") {
				t.Errorf("the driver printed %q, %v; want no signal to a process that ended", b, err)
			}
			if strings.Count(calls, "labcap stopped\n") != 1 || strings.Contains(calls, "relay-2") {
				t.Errorf("calls\n%s\nwant labcap stopped once and no relay-2", calls)
			}
			var top topology.Topology
			b, _ := os.ReadFile(filepath.Join(out, "topology.json"))
			if err := json.Unmarshal(b, &top); err != nil || !top.G2 || top.Sets["ua-a"] != 7 || len(top.Relays) != 1 || top.Relays[0].Name != "relay-1" || top.Relays[0].SetID != 7 {
				t.Errorf("topology.json = %s, %v; want the G2 path with relay-1 alone", b, err)
			}
			for f, want := range map[string]string{"journals/relay-1.journal": "journal-1\n", "kamailio-resf.txt": "", "kamailio-resu.txt": "", "capture/bridge.stderr": "0 packets captured\n", "relayepochs.json": "claim-relay-1", "blockquarantines.json": "items", "labcap.exit": "0\n"} {
				if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || !strings.Contains(string(b), want) {
					t.Errorf("%s = %q, %v; want %q in it", f, b, err, want)
				}
			}
			if parts, _ := filepath.Glob(filepath.Join(out, "*.part")); len(parts) > 0 {
				t.Errorf("left %q", parts)
			}
		})
	}
}

// ng15-node, ng15-controller and ng15-pod restart their layer once, 2 s into
// the call, and keep its Pod from before and after.
func TestSipcaseLabRestart(t *testing.T) {
	for variant, l := range map[string]struct{ pods, name string }{
		"ng15-node":       {"app.kubernetes.io/name=dra-voip-node --field-selector spec.nodeName=worker-a -o json\n", "dra-voip-system layer-1"},
		"ng15-controller": {"app.kubernetes.io/name=voip-controller -o json\n", "dra-voip-system layer-1"},
		"ng15-pod":        {"get pod -n voip-ns1 --field-selector metadata.name=relay-1 -o json\n", "voip-ns1 relay-1"},
	} {
		_, name, _ := strings.Cut(l.name, " ")
		out, calls, err := sipcaseLab(t, variant)
		if want := []string{"sleep 2.000\n", l.pods, "delete pod -n " + l.name + " --wait=false\n", "sleep 10.000\n", l.pods}; err != nil || !labfake.InOrder(calls, want) {
			t.Errorf("%s: %v, calls\n%s\nwant in order %q", variant, err, calls, want)
		}
		// The relay's records come before the captures stop, as it may end soon.
		_, after, _ := strings.Cut(calls, "labcap stopped\n")
		if late := strings.Contains(after, l.pods) || strings.Contains(after, "logs -n voip-ns1 relay-1 "); late == (variant == "ng15-pod") {
			t.Errorf("%s: calls\n%s\nwant the Pod and the relay's log read after the captures only in the other variants", variant, calls)
		}
		if n := strings.Count(calls, "delete pod "); n != 1 {
			t.Errorf("%s: %d deletes of a Pod, want 1", variant, n)
		}
		for f, want := range map[string]string{"before.json": name, "after.json": name, "deleted-at.txt": "1798156800.000000000\n"} {
			if b, err := os.ReadFile(filepath.Join(out, "restart", f)); err != nil || !strings.Contains(string(b), want) {
				t.Errorf("%s: restart/%s = %q, %v; want %q in it", variant, f, b, err, want)
			}
		}
	}
}

// Without the layer's Pod nothing restarts, and the call and its evidence go on.
func TestSipcaseLabNoLayer(t *testing.T) {
	for _, answer := range []string{"error", "empty"} {
		out, calls, err := sipcaseLab(t, "ng15-node", "NO_LAYER="+answer)
		if want := []string{"sleep 2.000\n", "sleep 30.000\n", "/ng.journal\n"}; err != nil || !labfake.InOrder(calls, want) || strings.Contains(calls, "delete pod ") {
			t.Errorf("%s: %v, calls\n%s\nwant in order %q and no Pod deleted", answer, err, calls, want)
		}
		if b, _ := os.ReadFile(filepath.Join(out, "steps.txt")); !strings.Contains(string(b), "no Pod of the node, so no restart") || !strings.Contains(string(b), "done") {
			t.Errorf("%s: steps\n%s\nwant the missing Pod noted and the end", answer, b)
		}
	}
}

// ng15-kamailio ends Kamailio's first process, and the next steps wait until
// its container restarted: the sockets 3 s after that, the re-INVITE 5 s.
func TestSipcaseLabKamailio(t *testing.T) {
	out, calls, err := sipcaseLab(t, "ng15-kamailio")
	if want := []string{"2.000", "3.000", "5.000", "10.000", "15.000", "20.000", "21.000", "25.000"}; err != nil || !slices.Equal(sleeps(calls), want) {
		t.Errorf("%v, waits %q, want %q", err, sleeps(calls), want)
	}
	if n := strings.Count(calls, "ssh dravoip@10.78.0.10 p=$(pgrep -o -x kamailio) && kill -TERM "); n != 1 || strings.Contains(calls, "delete pod ") {
		t.Errorf("calls\n%s\nwant one signal to Kamailio and no Pod deleted", calls)
	}
	for f, want := range map[string]string{"before.json": `"restartCount": 0`, "after.json": `"restartCount": 1`, "deleted-at.txt": "1798156800.000000000\n"} {
		if b, err := os.ReadFile(filepath.Join(out, "restart", f)); err != nil || !strings.Contains(string(b), want) {
			t.Errorf("restart/%s = %q, %v; want %q in it", f, b, err, want)
		}
	}
}

// ng15-kamailio-lost ends Kamailio 1 s after the re-INVITE's trigger, while
// ua-b holds its refusal, and keeps the new Kamailio's log.
func TestSipcaseLabKamailioLost(t *testing.T) {
	out, calls, err := sipcaseLab(t, "ng15-kamailio-lost")
	want := []string{"sleep 10.000\n", "sleep 11.000\n", "ssh dravoip@10.78.0.10 p=$(pgrep -o -x kamailio) && kill -TERM ", "sleep 25.000\n"}
	if err != nil || !labfake.InOrder(calls, want) || strings.Contains(calls, "sipcase query") {
		t.Errorf("%v, calls\n%s\nwant in order %q and no query", err, calls, want)
	}
	sameScripts(t, "ng15-kamailio-lost", out, "ng15-killed-ua-a.json", "ng15-killed-ua-b.json")
	for f, want := range map[string]string{"restart/after.json": `"restartCount": 1`, "restart/ended-at.txt": "1798156800.000000000\n", "kamailio.log": "G2-READY\n"} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s = %q, %v; want %q in it", f, b, err, want)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(out, "steps.txt")); strings.Contains(string(b), "BlockQuarantine") {
		t.Errorf("steps\n%s\nwant no wait for a quarantine", b)
	}
	out, _, err = sipcaseLab(t, "ng15-kamailio-lost", "END_EXIT=1")
	if _, serr := os.Stat(filepath.Join(out, "restart", "ended-at.txt")); err != nil || !os.IsNotExist(serr) {
		t.Errorf("Kamailio did not end: %v, ended-at.txt: %v; want no such file and no error", err, serr)
	}
}

// ng15-late, ng15-race and ng15-past-drain arm the gate before the call and keep its
// hits. Past the drain no relay is left to ask, and the quarantine is due.
func TestSipcaseLabHeldRollback(t *testing.T) {
	for variant, tc := range map[string]struct {
		waits            []string
		scriptA, scriptB string
	}{
		"ng15-late":       {[]string{"8.000", "10.000", "15.000", "20.000", "25.000", "26.000", "30.000"}, "ng15-late-ua-a.json", "m13-refuse-ua-b.json"},
		"ng15-race":       {[]string{"8.000", "10.000", "15.000", "20.000", "25.000", "26.000", "30.000"}, "ng15-late-ua-a.json", "ng15-race-ua-b.json"},
		"ng15-past-drain": {[]string{"10.000", "30.000"}, "ng15-past-drain-ua-a.json", "ng15-killed-ua-b.json"},
	} {
		out, calls, err := sipcaseLab(t, variant, `QUARANTINE={"spec": {}}`)
		if got := sleeps(calls); err != nil || !slices.Equal(got, tc.waits) {
			t.Errorf("%s: %v, waits %q, want %q", variant, err, got, tc.waits)
		}
		sameScripts(t, variant, out, tc.scriptA, tc.scriptB)
		arm := "printf %s 'faults NG15/" + strings.TrimPrefix(variant, "ng15-") + "' >faults.json.tmp"
		if want := []string{arm, "sipcase lab ", "sleep 10.000\n", "/fault-hits.log\n"}; !labfake.InOrder(calls, want) || strings.Contains(calls, "sipcase query") == (variant == "ng15-past-drain") {
			t.Errorf("%s: calls\n%s\nwant in order %q, and no query past the drain", variant, calls, want)
		}
		if _, err := os.Stat(filepath.Join(out, "capture", "backend.pcap.stderr")); (err == nil) != (variant == "ng15-race") {
			t.Errorf("%s: backend.pcap.stderr: %v, want RTPengine's connection captured only in ng15-race", variant, err)
		}
		if _, err := os.Stat(filepath.Join(out, "kamailio.log")); (err == nil) != (variant == "ng15-past-drain") {
			t.Errorf("%s: kamailio.log: %v, want it kept only past the drain", variant, err)
		}
		if b, err := os.ReadFile(filepath.Join(out, "blockquarantines.json")); err != nil || strings.Contains(string(b), "spec") != (variant == "ng15-past-drain") {
			t.Errorf("%s: blockquarantines.json = %q, %v; want the quarantine waited for only past the drain", variant, b, err)
		}
	}
}

// ng15-resend sends the call's rollbacks again from cp, 27 s into the call,
// and captures the gate's connection to RTPengine.
func TestSipcaseLabResend(t *testing.T) {
	out, calls, err := sipcaseLab(t, "ng15-resend")
	calls = strings.ReplaceAll(calls, out, "OUT")
	want := []string{"/stage/bin/ngsend dravoip@10.78.0.10:/tmp/ngsend\n", "exec tcpdump -i lo ", "sleep 27.000\n",
		"scp OUT/resend.pcap dravoip@10.78.0.10:/tmp/ng15-resend.pcap\n",
		"ssh dravoip@10.78.0.10 /tmp/ngsend -ng 10.77.0.11:25101 -replay /tmp/ng15-resend.pcap -claim claim-relay-1 -epoch e1 -call dra-rollback:call-1\n",
		"sleep 30.000\n"}
	if err != nil || !labfake.InOrder(calls, want) || strings.Count(calls, "/tmp/ngsend -ng ") != 1 {
		t.Errorf("%v, calls\n%s\nwant in order %q, and one resend", err, calls, want)
	}
	if b, err := os.ReadFile(filepath.Join(out, "capture", "backend.pcap.stderr")); err != nil || !strings.Contains(string(b), "5 packets captured") {
		t.Errorf("capture/backend.pcap.stderr = %q, %v; want its counts", b, err)
	}
}

// ng15-rtpengine and ng15-gate kill that process of the relay once, 1 s
// after the re-INVITE's trigger, and keep the quarantine and Kamailio's log.
func TestSipcaseLabKill(t *testing.T) {
	for variant, pid := range map[string]int{"ng15-rtpengine": 42, "ng15-gate": 41} {
		out, calls, err := sipcaseLab(t, variant, `QUARANTINE={"spec": {}}`)
		if got, want := sleeps(calls), []string{"8.000", "10.000", "11.000", "30.000"}; err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v, waits %q, want %q", variant, err, got, want)
		}
		if want := []string{"sleep 8.000\n", "ssh dravoip@10.78.0.11 procs() {\n", "sleep 11.000\n", "ssh dravoip@10.78.0.11 read -r up _ ", "sleep 30.000\n"}; !labfake.InOrder(calls, want) || strings.Count(calls, "read -r up _ ") != 1 || strings.Contains(calls, "sipcase query") {
			t.Errorf("%s: calls\n%s\nwant in order %q, one kill and no query", variant, calls, want)
		}
		sameScripts(t, variant, out, "ng15-killed-ua-a.json", "ng15-killed-ua-b.json")
		var k struct {
			PID   int
			Alive bool
		}
		b, _ := os.ReadFile(filepath.Join(out, "kill.json"))
		if err := json.Unmarshal(b, &k); err != nil || k.PID != pid || !k.Alive {
			t.Errorf("%s: kill.json = %s, %v; want PID %d alive", variant, b, err, pid)
		}
		for f, want := range map[string]string{"kill-times.txt": "1798156800.000000000 1798156800.000000000\n", "kamailio.log": "G2-READY\n", "blockquarantines.json": "spec"} {
			if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || !strings.Contains(string(b), want) {
				t.Errorf("%s: %s = %q, %v; want %q in it", variant, f, b, err, want)
			}
		}
	}
}

// Only a formal run, or a check that asks for it, has netem on the UAs.
func TestSipcaseLabNetem(t *testing.T) {
	for _, tc := range []struct {
		env  []string
		want bool
	}{
		{[]string{"G3_PURPOSE=formal"}, true},
		{[]string{"G3_PURPOSE=check"}, false},
		{[]string{"G3_PURPOSE=check", "SIPCASE_NETEM=1"}, true},
	} {
		_, calls, err := sipcaseLab(t, "ng13-refused", tc.env...)
		if err != nil || !strings.Contains(calls, "labcap -state ") || strings.Contains(calls, "/ssh -netem ua-a,ua-b\n") != tc.want || strings.Contains(calls, "-netem") != tc.want {
			t.Errorf("%q: %v, calls\n%s\nwant netem from labcap: %v", tc.env, err, calls, tc.want)
		}
	}
}

// The second call of M06's variant hold comes between the hold and the
// resume, with a count of Kamailio's entries before and after it.
func TestSipcaseLabM06Hold(t *testing.T) {
	out, calls, err := sipcaseLab(t, "m06-hold")
	if err != nil {
		t.Fatal(err)
	}
	calls = regexp.MustCompile(` -ssh \S+ -sipua \S+`).ReplaceAllString(strings.ReplaceAll(calls, out, "OUT"), "")
	want := []string{"sleep 305.000\n", "sipcase lab -out OUT/second -a-ua ua-c -b-ua ua-d -beside run-1 -a OUT/scripts/second.json\n", "sleep 340.000\n"}
	if !labfake.InOrder(calls, want) {
		t.Errorf("calls\n%s\nwant in order %q", calls, want)
	}
	for f, want := range map[string]string{"total-before.txt": "1\n", "total-after.txt": "0\n", "kamailio-pods.json": `"nodeName": "cp"`, "scripts/second.json": "m06-second-"} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s = %q, %v; want %q in it", f, b, err, want)
		}
	}
	out, _, err = sipcaseLab(t, "m06-hold", "BESIDE_EXIT=1")
	steps, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
	if want := "sipcase lab of second exited with 1; see "; err != nil || !strings.Contains(string(steps), want) {
		t.Errorf("%v, steps\n%s\nwant %q in them and no error", err, steps, want)
	}
}

// m19-mixed holds ua-c's call through relay-2 while the chart's image goes to
// 26.0 for relay-1 and, from ua-a's call on, back for relay-3.
func TestSipcaseLabMixed(t *testing.T) {
	const old, back = "localhost/dra-voip/rtpengine@sha256:e0", "localhost/dra-voip/rtpengine-26.3@sha256:e3"
	out, calls, err := sipcaseLab(t, "m19-mixed")
	if err != nil {
		t.Fatal(err)
	}
	calls = regexp.MustCompile(` -ssh \S+ -sipua \S+`).ReplaceAllString(strings.ReplaceAll(calls, out, "OUT"), "")
	query := "sipcase query -capture OUT/capture/bridge.pcap -relay "
	want := []string{"relay voip-ns2/relay-2 on [\"worker-b\"]\n", "sipcase lab -out OUT/held -a-ua ua-c -b-ua ua-d -limit 30m -a OUT/scripts/ua-c.json -b OUT/scripts/ua-b.json\n",
		"helm " + old + "\n", "relay voip-ns1/relay-1 on [\"worker-a\"]\n",
		"sipcase lab -out OUT -limit 3m -a OUT/scripts/ua-a.json -b OUT/scripts/ua-b.json -beside run-beside\n", "sleep 5.000\n", "sleep 11.000\n",
		query + "10.77.0.11:25101 -claim claim-relay-1 -epoch e1 -call call-1 -out OUT ssh ", "relay voip-ns1/relay-3 on [\"worker-a\"]\n",
		query + "10.77.0.12:25202 -claim claim-relay-2 -epoch e2 -call held -out OUT/held ssh ", "labcap stopped\n"}
	if !labfake.InOrder(calls, want) || strings.Count(calls, "helm "+back+"\n") != 1 {
		t.Errorf("calls\n%s\nwant in order %q, and helm with %s once", calls, want, back)
	}
	// ua-a's Call-ID starts at the first set, 7, which is relay-1's.
	const at = "\t1798156800.000000000\n"
	files := map[string]string{"images.tsv": "relay-2\tfirst" + at + "relay-1\t" + old + at + "relay-3\t" + back + at, "marks.tsv": "reinvite-1" + at + "reinvite-2" + at + "bye" + at,
		"scripts/ua-a.json": `"callID": "m19-mixed-1"`, "scripts/ua-c.json": `"timeout": "20m"`, "held/relay-pod.json": `"Pod"`, "held/relay.log": "epoch e2",
		"journals/relay-1.journal": "journal-1", "journals/relay-2.journal": "journal-2", "held/triggers/m13-reinvite-1": "", "held/triggers/m13-reinvite-2": ""}
	for _, relay := range []string{"relay-1", "relay-2", "relay-3"} {
		files["pods/"+relay+"-ready.json"], files["pods/"+relay+"-end.json"] = `"Pod"`, `"Pod"`
	}
	for f, want := range files {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s = %q, %v; want %q in it", f, b, err, want)
		}
	}
	var top topology.Topology
	b, _ := os.ReadFile(filepath.Join(out, "topology.json"))
	if err := json.Unmarshal(b, &top); err != nil || len(top.Relays) != 2 || top.Relays[0].Name != "relay-1" || top.Relays[1].Name != "relay-2" ||
		top.Relays[1].SetID != 8 || top.Relays[1].MediaMin != 31000 || top.Sets["ua-a"] != 7 || top.Sets["ua-c"] != 8 {
		t.Errorf("topology.json = %s, %v; want relay-1 for ua-a and relay-2 for ua-c", b, err)
	}
}

// A driver that cannot go on stops the calls, each once, and helm.
func TestSipcaseLabMixedFails(t *testing.T) {
	for _, tc := range []struct{ env, want, stopped string }{
		{"HELM_FAILS=:e0", "the chart did not take RTPengine 26.0", "call beside stopped\n"},
		{"HELM_FAILS=:e3", "the chart did not take RTPengine 26.3 again", "call beside stopped\n"},
		{"HELM_HANGS=:e3", "", "helm stopped\n"},
		{"RELAY_1_LOG=call-2", "no sign of ua-a's call on relay-1 within 10 s", "call beside stopped\n"},
	} {
		if _, calls, err := sipcaseLab(t, "m19-mixed", tc.env); err == nil || !strings.Contains(err.Error(), tc.want) ||
			strings.Contains(err.Error(), "No such process") || !strings.Contains(calls, tc.stopped) {
			t.Errorf("%s: %v, calls\n%s\nwant the error %q and %q", tc.env, err, calls, tc.want, tc.stopped)
		}
	}
}

// The calls beside ua-a's follow each other, and the relay is asked about all
// after the last.
func TestSipcaseLabM08(t *testing.T) {
	out, calls, err := sipcaseLab(t, "m08")
	if err != nil {
		t.Fatal(err)
	}
	calls = regexp.MustCompile(` -ssh \S+ -sipua \S+`).ReplaceAllString(strings.ReplaceAll(calls, out, "OUT"), "")
	query := "sipcase query -capture OUT/capture/bridge.pcap -relay 10.77.0.11:25101 -claim claim-relay-1 -epoch e1 -call "
	want := []string{"ssh dravoip@10.78.0.11 echo $$ >/run/capture-backend.pcap.pid; exec tcpdump -i lo -l -U --immediate-mode -B 16384 -s 0 -w - tcp port 25111\n",
		"sipcase lab -out OUT -limit 6m -a OUT/scripts/ua-a.json\n"}
	for _, c := range [][2]string{{"ringing", "ring"}, {"busy", "busy"}, {"early", "ring"}, {"timeout", "timeout"}} {
		want = append(want, fmt.Sprintf("sipcase lab -out OUT/calls/%s -a-ua ua-c -b-ua ua-d -beside run-1 -a OUT/scripts/m08-%[1]s-ua-a.json -b OUT/scripts/m08-%s-ua-b.json\n", c[0], c[1]))
	}
	want = append(want, "sleep 45\n", query+"ringing ", query+"busy ", query+"early ", query+"timeout ", query+"call-1 ", "sleep 125.000\n", "tcpdump stopped\n")
	if !labfake.InOrder(calls, want) {
		t.Errorf("calls\n%s\nwant in order %q", calls, want)
	}
	if b, err := os.ReadFile(filepath.Join(out, "capture", "backend.pcap.stderr")); err != nil || !strings.Contains(string(b), "packets captured") {
		t.Errorf("the backend capture's stderr is %q, %v; want its counts", b, err)
	}
	for env, want := range map[string]string{"BESIDE_EXIT=1": "sipcase lab of busy exited with 1; see ", "NO_COUNTS=1": "no the end of capture capture/backend.pcap within 10 s"} {
		out, _, err := sipcaseLab(t, "m08", env)
		steps, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
		if err != nil || !strings.Contains(string(steps), want) || !strings.Contains(string(steps), "done") {
			t.Errorf("%s: %v, steps\n%s\nwant %q in them and no error", env, err, steps, want)
		}
	}
}

// Only the variants whose offer the gate holds arm it, before the call.
func TestSipcaseLabM14(t *testing.T) {
	for _, c := range []struct {
		variant, limit string
		held           bool
		waits          []string
	}{
		{"retransmit", "3m", true, []string{"5.000", "10.000", "45.000"}},
		{"cancel-in-offer", "30s", true, []string{"5.000", "45.000"}},
		{"crossing-cancel-first", "3m", false, []string{"5.000", "10.000", "45.000"}},
		{"crossing-200-first", "3m", false, []string{"5.000", "10.000", "45.000"}},
		{"reinvite-cancel", "3m", false, []string{"5.000", "5.000", "15.000", "45.000"}},
	} {
		t.Run(c.variant, func(t *testing.T) {
			t.Parallel()
			out, calls, err := sipcaseLab(t, "m14-"+c.variant, "BESIDE_EXIT=1")
			if err != nil {
				t.Fatal(err)
			}
			calls = regexp.MustCompile(` -ssh \S+ -sipua \S+`).ReplaceAllString(strings.ReplaceAll(calls, out, "OUT"), "")
			arm := "cd /var/lib/dra-voip/journal/claim-relay-1 && printf %s 'faults M14' >faults.json.tmp"
			want := []string{"-w - tcp port 25111\n", "exec tcpdump -i any -l -U --immediate-mode -B 16384 -s 0 -w - " + `udp\ and\ host\ 10.77.0.11\ and\ \(port\ 25101\ or\ ip\[6:2\]\ \&\ 0x1fff\ \!=\ 0\)` + "\n",
				"sipcase lab -out OUT -limit 6m -a OUT/scripts/ua-a.json\n", "sleep 5.000\n",
				"sipcase lab -out OUT/calls/" + c.variant + " -a-ua ua-c -b-ua ua-d -beside run-1 -limit " + c.limit + " -a OUT/scripts/ua-c.json -b OUT/scripts/ua-d.json\n",
				"sleep 10\n", " -call call-1 ", "sleep 45.000\n"}
			if c.held {
				want = append([]string{arm}, want...)
			}
			if !labfake.InOrder(calls, want) || strings.Contains(calls, arm) != c.held {
				t.Errorf("calls\n%s\nwant in order %q, and the gate armed: %t", calls, want, c.held)
			}
			if got := sleeps(calls); !slices.Equal(got, c.waits) {
				t.Errorf("waits %q, want %q", got, c.waits)
			}
			if _, err := os.Stat(filepath.Join(out, "fault-hits.log")); (err == nil) != c.held {
				t.Errorf("fault-hits.log: %v, want it kept: %t", err, c.held)
			}
			steps, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
			if want := "sipcase lab of " + c.variant + " exited with 1; see "; !strings.Contains(string(steps), want) {
				t.Errorf("steps\n%s\nwant %q in them", steps, want)
			}
		})
	}
}

// A driver that is stopped ends the call beside ua-a's too, and both before
// the captures and the clock probes that they are judged with.
func TestSipcaseLabStopped(t *testing.T) {
	_, calls, err := sipcaseLab(t, "m14-retransmit", "BESIDE_EXIT=stuck")
	for _, after := range []string{"tcpdump stopped\n", "probe stopped\n", "labcap stopped\n"} {
		if want := []string{"call beside stopped\n", "sipcase lab stopped\n", after}; err == nil || !labfake.InOrder(calls, want) {
			t.Errorf("stopped in the call beside: %v, calls\n%s\nwant an error and %q in order", err, calls, want)
		}
	}
	// The held call of m19-mixed stands before ua-a's is placed.
	_, calls, err = sipcaseLab(t, "m19-mixed", "HELM_FAILS=:e0")
	for _, after := range []string{"probe stopped\n", "labcap stopped\n"} {
		if want := []string{"call beside stopped\n", after}; err == nil || !labfake.InOrder(calls, want) {
			t.Errorf("stopped before ua-a's call: %v, calls\n%s\nwant an error and %q in order", err, calls, want)
		}
	}
}

func TestSipcaseLabFails(t *testing.T) {
	// The judges read these from what the run kept.
	for env, want := range map[string]string{"LAB_EXIT=1": "sipcase lab exited with 1; see ", "QUERY_EXIT=1": "the relay did not answer the query", "JOURNAL=": "no journal of relay-1", "PROBE_DIES=10.78.0.21": "a clock probe failed"} {
		out, _, err := sipcaseLab(t, "m13-refuse", env)
		steps, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
		if err != nil || !strings.Contains(string(steps), want) {
			t.Errorf("%s: %v, steps\n%s\nwant %q in them and no error", env, err, steps, want)
		}
	}
	// What was only partly read is not the relay's Pod or log.
	for env, f := range map[string]string{"POD_EXIT=1": "relay-pod.json", "LOG_EXIT=1": "relay.log"} {
		out, _, err := sipcaseLab(t, "m19-refuse", env)
		if _, serr := os.Stat(filepath.Join(out, f)); err != nil || !os.IsNotExist(serr) {
			t.Errorf("%s: %v, %s: %v; want no such file and no error", env, err, f, serr)
		}
	}
	for _, c := range []struct {
		name, env, err string
		calls          []string
	}{
		{"a used OUT_DIR", "USED=1", "holds an earlier run", nil},
		{"labcap ends before the call", "LABCAP_DIES=1", "labcap failed; see ", nil},
		{"labcap fails", "LABCAP_EXIT=1", "labcap failed; see ", []string{"labcap stopped"}},
		{"no time from the host", "NOW=none", "invalid date", []string{"sipcase lab stopped", "labcap stopped"}},
	} {
		if _, calls, err := sipcaseLab(t, "m13-refuse", c.env); err == nil || !strings.Contains(err.Error(), c.err) || !labfake.InOrder(calls, c.calls) {
			t.Errorf("%s: error %v, calls\n%s\nwant %q and in order %q", c.name, err, calls, c.err, c.calls)
		}
	}
	// What the run did is kept whatever a capture or a query of the API met.
	for _, c := range []struct{ env, lost string }{
		{"LABCAP_EXIT=1", ""},
		{"LABCAP_DIES=1", ""},
		{"NO_KIND=relayepochs", "relayepochs.json"},
	} {
		out, _, err := sipcaseLab(t, "m13-refuse", c.env)
		if (err == nil) != (c.lost != "") {
			t.Errorf("%s: error %v", c.env, err)
		}
		for f, want := range map[string]string{"capture/bridge.pcap": "", "capture/bridge.stderr": "0 packets", "relayepochs.json": "claim-relay-1", "blockquarantines.json": "items", "journals/relay-1.journal": "journal-1", "topology.json": "relay-1"} {
			b, err := os.ReadFile(filepath.Join(out, f))
			if (err != nil) != (f == c.lost) || err == nil && !strings.Contains(string(b), want) {
				t.Errorf("%s: %s = %q, %v; want %q in it, or only %q lost", c.env, f, b, err, want, c.lost)
			}
		}
	}
	if _, _, err := sipcaseLab(t, "m13"); err == nil || !strings.Contains(err.Error(), "SIPCASE_VARIANT is") {
		t.Errorf("variant m13: %v, want the variants named", err)
	}
}
