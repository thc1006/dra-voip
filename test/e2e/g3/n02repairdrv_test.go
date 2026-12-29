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

// repairKubectl answers n02repair.sh's reads on a lab whose records keep
// what the fake dra-voip-plan did: added-BLOCK and retired-BLOCK in RUN.
// worker-a's block pa has a taint from relay-1's creation until the third
// read after its deletion.
const repairKubectl = `eo() {
  b='{"name": "'$2'", "mediaLast": 20003, "gateIngress": {"port": 20008}, "relayBackend": {"port": 1}}' r=
  [ ! -e "$RUN/added-$3" ] || b="$b"', {"name": "'$3'"}'
  for x in $2 $3; do [ ! -e "$RUN/retired-$x" ] || r="$r${r:+, }"'{"name": "'$x'", "clean": '"${CLEAN:-true}"'}'; done
  echo '{"metadata": {"name": "rec-'$1'"}, "spec": {"owners": [{"nodeName": "worker-'$1'"}], "blocks": ['"$b"']}, "status": {"retiredBlocks": ['"$r"']}}'
}
case "$*" in
*"create -f -") if grep -q relay-1; then touch "$RUN/relay-1"; fi ;;
*"delete -n voip-ns1 pod/relay-1"*) echo delete-relay-1 >>"$RUN/log"; touch "$RUN/deleted" ;;
*resourceClaimStatuses*) echo claim ;;
*"resourceclaim -o json"*) echo '{"metadata": {"uid": "u1"}}' ;;
*"get setauthorities"*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*"endpointownership rec-a"*) eo a b0a pa ;;
*"endpointownership rec-b"*) eo b b0b pb ;;
*endpointownerships*) echo "{\"items\": [$(eo a b0a pa), $(eo b b0b pb)]}" ;;
*resourceslices*)
  d= t=
  if [ -e "$RUN/deleted" ]; then echo >>"$RUN/deleted"; fi
  if [ -e "$RUN/relay-1" ] && { [ ! -e "$RUN/deleted" ] || [ "$(wc -l <"$RUN/deleted")" -lt 3 ]; }; then t='{"key": "dra.voip/state"}'; fi
  [ ! -e "$RUN/added-pa" ] || d='{"name": "pa", "taints": ['"$t"']}'
  [ ! -e "$RUN/added-pb" ] || d="$d"', {"name": "pb"}'
  echo '{"items": [{"spec": {"nodeName": "x", "devices": ['"$d"']}}]}' ;;
*) echo '{"items": []}' ;;
esac
`

// runN02Repair runs n02repair.sh on a fake lab where dra-voip-plan refuses
// the step stop, given as its first words.
func runN02Repair(t *testing.T, stop string, more ...string) (out, log string, err error) {
	t.Helper()
	env, _ := labfake.Lab(t, repairKubectl)
	run := t.TempDir()
	bin, stage := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH="), strings.TrimPrefix(env[2], "STAGE=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(stage, "bin", "ingress"):  "",
		filepath.Join(stage, "bin", "nftrules"): "#!/bin/sh\ncat >/dev/null\n",
		filepath.Join(stage, "bin", "m04"): `#!/bin/sh
n=${3#rec-}
echo '{"records": [{"blocks": [{"name": "b0'$n'"}, {"name": "p'$n'", "retired": true}]}]}'
echo "m04 plan $3 $4" >>"$RUN/log"
`,
		filepath.Join(stage, "bin", "dra-voip-plan"): `#!/bin/sh
case "$*" in "` + stop + `"*) echo refused; exit 1 ;; esac
echo "plan $*" >>"$RUN/log"
case $1 in
add-block) touch "$RUN/added-p${5#rec-}" ;;
retire) touch "$RUN/retired-$5" ;;
esac
`,
		filepath.Join(stage, "bin", "labcap"): `#!/bin/bash
mkdir -p "$4/capture" && touch "$4/capture/ready"
trap 'echo "labcap stopped" >>"$RUN/log"; exit 0' TERM
while :; do /usr/bin/sleep 0.05; done
`,
		filepath.Join(stage, "bin", "sipcase"): `#!/bin/bash
echo "sipcase $*" >>"$RUN/log"
while (($#)); do
  case $1 in -out) out=$2 ;; esac
  shift
done
[[ $out != */new ]] || exit 1
`,
		filepath.Join(bin, "sleep"): "#!/bin/sh\nexec /usr/bin/sleep 0.05\n",
		filepath.Join(bin, "ssh"): `#!/bin/bash
in=$(cat)
case $in in
*"/tmp/ingress -public"*) echo "$in" >>"$RUN/log"; [[ -z $LEFT || $in == *" -to "* ]] || exit 1; echo '{"Left": null}' ;;
*"ip route"* | *"ip addr"*) echo "${*: -3:1} $in" >>"$RUN/log" ;;
esac
`,
	})
	out = filepath.Join(run, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("./n02repair.sh", out)
	cmd.Env = append(append(append(os.Environ(), env...), "RUN="+run), more...)
	b, err := cmd.CombinedOutput()
	t.Logf("n02repair.sh:\n%s", b)
	l, _ := os.ReadFile(filepath.Join(run, "log"))
	return out, string(l), err
}

func TestN02RepairDriver(t *testing.T) {
	out, log, err := runN02Repair(t, "none")
	if err != nil {
		t.Fatalf("n02repair.sh: %v", err)
	}
	b, err := exec.Command("sha256sum", filepath.Join(out, "revoked.json")).Output()
	if err != nil {
		t.Fatal(err)
	}
	ref, _, _ := strings.Cut(string(b), " ")
	const ingress = "/tmp/ingress -public 10.77.0.9 -first 20016 -last 20019 "
	// Past gate port 20008 and the next block's.
	if want := []string{"ip addr add 10.77.0.9/24 dev media0", "via 10.77.0.10 dev media0", "via 10.77.0.10 dev media0",
		"plan retire -record rec-a -block b0a ", "plan retire -record rec-b -block b0b ",
		"m04 plan rec-a 10.77.0.9:20016\n", "-record rec-a -witness-source kamailio -address-partitions -kubeconfig", ingress + "-to 10.77.0.11\n",
		"/first -a-ua ua-a -b-ua ua-b ", "delete-relay-1\n", "plan retire -record rec-a -block pa ", "plan retire -record rec-a -block pa ",
		"plan release-range -record rec-a -advertised-ip 10.77.0.9 -first 20016 ",
		ingress + "\n",
		"m04 plan rec-b 10.77.0.9:20016\n", " -address-partitions -revocation-ref " + ref + " ", ingress + "-to 10.77.0.12\n",
		"/new -a-ua ua-c -b-ua ua-d ", "labcap stopped"}; !labfake.InOrder(log, want) {
		t.Fatalf("n02repair.sh ran\n%s\nwant %q in order", log, want)
	}
	b, _ = os.ReadFile(filepath.Join(out, "plan-worker-b.json"))
	if !strings.Contains(string(b), `"retired": false`) {
		t.Errorf("plan-worker-b.json adds a retired block:\n%s", b)
	}
	for f, want := range map[string]string{"first.exit": "0\n", "new.exit": "1\n", "labcap.exit": "0\n"} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", f, b, err, want)
		}
	}
	for _, f := range []string{"records-end.json", "partitions.json", "stopped-at"} {
		if _, err := os.Stat(filepath.Join(out, f)); (err != nil) != (f == "stopped-at") {
			t.Errorf("%s: %v", f, err)
		}
	}
}
