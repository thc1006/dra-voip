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

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// f01Kubectl answers f01lab.sh's reads on a lab where relay-b has media
// of an earlier call and of the second run of ua-c's calls, and where relay-a's set leaves the
// candidates and its block is Quarantined after the kill.
const f01Kubectl = `case "$*" in
*--watch*) echo '{"type": "ADDED"}'; exec /usr/bin/sleep 60 ;;
*"create -f -") cat >/dev/null ;;
*resourceClaimStatuses*) echo claim ;;
*"-n voip-ns1 resourceclaim -o json"*) echo '{"metadata": {"uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}' ;;
*"-n voip-ns2 resourceclaim -o json"*) echo '{"metadata": {"uid": "u2"}, "status": {"allocation": {"devices": {"results": [{"device": "b2"}]}}}}' ;;
*"get endpointownerships"*) echo '{"items": [{"spec": {"blocks": [{"name": "b2", "advertisedIP": "10.77.0.12", "kamailioSetID": 2, "gateIngress": {"port": 25001}, "mediaFirst": 30000, "mediaLast": 30063},
  {"name": "b1", "advertisedIP": "10.77.0.11", "kamailioSetID": 1, "gateIngress": {"port": 25001}, "mediaFirst": 30000, "mediaLast": 30063}]}}]}' ;;
*"get setauthorities"*)
  c=true
  [ ! -e "$RUN/killed" ] || c=false
  echo '{"items": [{"spec": {"claimUID": "u1", "candidate": '$c', "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}},
    {"spec": {"claimUID": "u2", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*"get blockquarantines"*) echo '{"kind": "List", "items": [{"spec": {"node": "worker-a", "block": "b1", "reason": "UnplannedEnd"}}]}' ;;
*"logs -n voip-ns2 relay-b"*) echo 'Confirmed peer address'; [ ! -e "$RUN/out/other-1" ] || [ ! -e "$RUN/out/other" ] || printf 'Confirmed peer address\n%.0s' 1 2 ;;
*"logs -n voip-ns1 relay-a"*) printf 'Confirmed peer address\n%.0s' 1 2 3 4 ;;
*"get pods -n kamailio"*) echo cp ;;
*) echo '{"items": []}' ;;
esac
`

// f01Files are the stage's labcap and sipcase, and an ssh that plays the
// nodes; sleep is short. sipcase answers its calls and runs until the
// trigger end, then exits with 1 as a UA whose call failed.
var f01Files = map[string]string{
	"stage/bin/labcap": `#!/bin/bash
mkdir -p "$4/capture" && touch "$4/capture/ready" "$4/capture/tcpdump.stderr"
trap 'exit 0' TERM
while :; do /usr/bin/sleep 0.05; done
`,
	"stage/bin/probe": "#!/bin/sh\nexec /usr/bin/sleep 60\n",
	"stage/bin/sipcase": `#!/bin/bash
echo "sipcase $*" >>"$RUN/log"
while (($#)); do
  case $1 in -out) out=$2 ;; -a-ua) ua=$2 ;; -calls) calls=$2 ;; esac
  shift
done
mkdir "$out" && mkdir -p "$out/triggers" "$out/live/$ua" && echo "id-${out##*/}" >"$out/run-id"
echo '{"Network": "dravoip-g0b"}' >"$out/topology.json"
steps=$out/live/$ua/steps.jsonl
echo '{"id":"call","result":"SIP/2.0 200 OK"}' >>"$steps"
[[ $calls != */held.json ]] || echo '{"id":"call","result":"SIP/2.0 200 OK"}' >>"$steps"
until [[ -e $out/triggers/end ]]; do /usr/bin/sleep 0.05; done
echo '{"id":"bye","result":"SIP/2.0 200 OK"}' >>"$steps"
exit 1
`,
	"bin/ssh": `#!/bin/bash
in=$(cat)
case $in in
*"kamcmd dlg.list"*)
  echo "# pid 7 8" >&2
  until [[ -e $RUN/sampled ]]; do printf 'at %s\nend\n' "$(date +%s%N)"; /usr/bin/sleep 0.05; done ;;
*"kill 7") touch "$RUN/sampled" ;;
*"kill -9 11"*) touch "$RUN/killed"; echo "$ALIVE 1766275200000000000 99" ;;
*"procs sb1") printf '10 5 voip-relay\n11 6 rtpengine\n' ;;
*"crictl pods --name relay-a"*) echo sb1 ;;
esac
`,
	"bin/sleep": "#!/bin/sh\nexec /usr/bin/sleep 0.05\n",
}

// runF01Lab runs f01lab.sh with two new calls on a fake lab, where the
// kill says whether RTPengine was alive.
func runF01Lab(t *testing.T, alive string) (out, sipcase string, err error) {
	t.Helper()
	env, _ := labfake.Lab(t, f01Kubectl)
	run := t.TempDir()
	dirs := map[string]string{"bin": strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH="), "stage": strings.TrimPrefix(env[2], "STAGE=")}
	files := map[string]string{}
	for name, b := range f01Files {
		dir, rest, _ := strings.Cut(name, "/")
		files[filepath.Join(dirs[dir], rest)] = b
	}
	labfake.WriteFiles(t, files)
	out = filepath.Join(run, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("./f01lab.sh", out)
	cmd.Env = append(append(os.Environ(), env...), "RUN="+run, "ALIVE="+alive, "F01_CALLS=2")
	b, err := cmd.CombinedOutput()
	t.Logf("f01lab.sh:\n%s", b)
	log, _ := os.ReadFile(filepath.Join(run, "log"))
	return out, string(log), err
}

func TestF01Lab(t *testing.T) {
	t.Parallel()
	out, sipcase, err := runF01Lab(t, "true")
	if err != nil {
		t.Fatalf("f01lab.sh: %v", err)
	}
	if want := []string{"-calls " + out + "/held.json -a-ua ua-a -b-ua ua-b", "-calls " + out + "/other.json -a-ua ua-c -b-ua ua-d", "-beside id-held", "-beside id-held"}; !labfake.InOrder(sipcase, want) {
		t.Errorf("sipcase ran\n%s\nwant %q in order", sipcase, want)
	}
	for f, want := range map[string][]string{
		"held.exit": {"1\n"}, "other.exit": {"1\n"}, "marks.tsv": {"other-1\t", "kill\t", "killed\t", "hangup\t"}, "kill.json": {`"alive": true`},
		"dialogs.log": {"at ", "end\n"}, "labcap.exit": {"0\n"}, "claim-a.json": {`"u1"`}, "claim-b.json": {`"u2"`},
		"setauthorities-watch.json": {"Z {", "\n"}, "blockquarantines.json": {"UnplannedEnd"},
		"topology.json": {`"Network": "dravoip-g0b"`, `"Name": "relay-1"`, `"10.77.0.11"`, `"Name": "relay-2"`, `"10.77.0.12"`, `"ua-c": 2`}, "capture/bridge.stderr": nil,
		"other.json": {`"file": "/triggers/end"`, `"new-0"`, `"file": "/triggers/kill"`, `"delay": "0s"`, `"new-1"`, `"delay": "1s"`, `"delay": "2s"`},
	} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || !labfake.InOrder(string(b), want) {
			t.Errorf("%s = %q, %v; want %q in order", f, b, err, want)
		}
	}
	for _, f := range []string{"watch-whole", "other-1/triggers/end", "other/triggers/kill"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Error(err)
		}
	}
	// The calls are placed from the kill on, not in a run that was given up.
	if _, err := os.Stat(filepath.Join(out, "other-1", "triggers", "kill")); err == nil {
		t.Error("the run whose call landed on relay-a got the trigger of the new calls")
	}
}

// A run whose kill found no RTPengine fails, and ends its calls.
func TestF01LabNoKill(t *testing.T) {
	t.Parallel()
	out, _, err := runF01Lab(t, "false")
	if err == nil {
		t.Error("f01lab.sh passed without a kill")
	}
	for _, f := range []string{"held.exit", "other.exit"} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || string(b) != "143\n" {
			t.Errorf("%s = %q, %v; want a run that was stopped", f, b, err)
		}
	}
}
