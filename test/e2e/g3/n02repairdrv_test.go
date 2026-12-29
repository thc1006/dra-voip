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
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// repairKubectl answers n02repair.sh's reads on a lab whose records keep
// what the fake dra-voip-plan did: added-BLOCK and retired-BLOCK in RUN. A
// retired block is clean from the second read on. worker-a's block pa has a
// taint from relay-1's creation until the third read after its deletion.
const repairKubectl = `eo() {
  b='{"name": "'$2'", "mediaLast": 20003, "gateIngress": {"port": 20008}, "relayBackend": {"port": 1}}' r=
  [ ! -e "$RUN/added-$3" ] || b="$b"', {"name": "'$3'"}'
  for x in $2 $3; do
    [ -e "$RUN/retired-$x" ] || continue
    c=false
    if [ -e "$RUN/clean-$x" ]; then c=true; echo "clean $x" >>"$RUN/log"; else touch "$RUN/clean-$x"; fi
    r="$r${r:+, }"'{"name": "'$x'", "clean": '$c'}'
  done
  echo '{"metadata": {"name": "rec-'$1'"}, "spec": {"owners": [{"nodeName": "worker-'$1'"}], "blocks": ['"$b"']}, "status": {"retiredBlocks": ['"$r"']}}'
}
case "$*" in
*"create -f -")
  r=$(cat)
  case $r in *relay-1*) touch "$RUN/relay-1" ;; *) [ -z "$NO_RELAY_2" ] || exit 1 ;; esac ;;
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
  if [ -e "$RUN/deleted" ] && [ -z "$t" ]; then echo cooled >>"$RUN/log"; fi
  [ ! -e "$RUN/added-pa" ] || d='{"name": "pa", "taints": ['"$t"']}'
  [ ! -e "$RUN/added-pb" ] || d="$d"', {"name": "pb"}'
  echo '{"items": [{"spec": {"nodeName": "x", "devices": ['"$d"']}}]}' ;;
*) echo '{"items": []}' ;;
esac
`

// n02RepairCmd is n02repair.sh on a fake lab where dra-voip-plan refuses
// the step stop, given as its first words, and the fakes' log. more adds to
// its environment.
func n02RepairCmd(t *testing.T, stop string, more ...string) (cmd *exec.Cmd, out, log string) {
	t.Helper()
	env, _ := labfake.Lab(t, repairKubectl)
	run := t.TempDir()
	bin, stage := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH="), strings.TrimPrefix(env[2], "STAGE=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(stage, "bin", "injector"): "",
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
mkdir -p "$4/capture" && touch "$4/capture/bridge.pcap" "$4/capture/ready"
trap 'echo "labcap stopped" >>"$RUN/log"; exit 0' TERM
while :; do /usr/bin/sleep 0.05; done
`,
		filepath.Join(stage, "bin", "sipcase"): `#!/bin/bash
echo "sipcase $*" >>"$RUN/log"
while (($#)); do
  case $1 in -out) out=$2 ;; esac
  shift
done
mkdir -p "$out/ua-a/out"
printf 't\t10.77.0.21:4000\t10.77.0.9:20016\n' >"$out/ua-a/out/rtp-out.tsv"
[[ $out != */new ]] || exit 1
`,
		filepath.Join(bin, "scp"): "#!/bin/bash\necho \"scp ${*: -2}\" >>\"$RUN/log\"\n",
		filepath.Join(bin, "sudo"): `#!/bin/sh
echo "sudo $*" >>"$RUN/log"
[ ! -e /proc/self/fd/3 ] || echo "a replay has fd 3" >>"$RUN/log"
[ -z "$REPLAY_FAILS" ] || [ ! -e "$RUN/out/revoked.json" ] || exit 1
/usr/bin/sleep 0.02
echo sent
`,
		filepath.Join(bin, "sleep"): "#!/bin/sh\nexec /usr/bin/sleep 0.05\n",
		filepath.Join(bin, "ssh"): `#!/bin/bash
in=$(cat)
case $in in
*"/tmp/ingress -public"*)
  echo "$in" >>"$RUN/log"
  echo "marks:" $(cut -f 1 "$RUN/out/marks.tsv" 2>/dev/null) "." >>"$RUN/log"
  [[ -z $LEFT || $in == *" -to "* ]] || exit 1; echo '{"Left": null}' ;;
*"ip route"* | *"ip addr"*) echo "${*: -3:1} $in" >>"$RUN/log" ;;
esac
`,
	})
	out = filepath.Join(run, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("./n02repair.sh", out)
	cmd.Env = append(append(append(os.Environ(), env...), "RUN="+run), more...)
	return cmd, out, filepath.Join(run, "log")
}

// runN02Repair runs n02RepairCmd to its end.
func runN02Repair(t *testing.T, stop string, more ...string) (out, log string, err error) {
	t.Helper()
	cmd, out, file := n02RepairCmd(t, stop, more...)
	b, err := cmd.CombinedOutput()
	t.Logf("n02repair.sh:\n%s", b)
	l, _ := os.ReadFile(file)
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
	if want := []string{"/bin/ingress dravoip@10.78.0.10:/tmp/ingress\n", "ip addr add 10.77.0.9/24 dev media0", "net.ipv4.ip_forward=1 ", "via 10.77.0.10 dev media0", "via 10.77.0.10 dev media0",
		"plan retire -record rec-a -block b0a ", "plan retire -record rec-b -block b0b ",
		"m04 plan rec-a 10.77.0.9:20016\n", "-record rec-a -witness-source kamailio -address-partitions -kubeconfig", ingress + "-to 10.77.0.11\n",
		"/first -a-ua ua-a -b-ua ua-b ", "delete-relay-1\n", "cooled\n", "plan retire -record rec-a -block pa ", "clean pa\n", "plan retire -record rec-a -block pa ",
		"plan release-range -record rec-a -advertised-ip 10.77.0.9 -first 20016 ",
		"-from 10.77.0.21:4000 -to 10.77.0.9:20016 -first 0 -count 500\n", ingress + "-to 10.77.0.12\n", ingress + "\n",
		"m04 plan rec-b 10.77.0.9:20016\n", " -address-partitions -revocation-ref " + ref + " ", ingress + "-to 10.77.0.12\n",
		"/new -a-ua ua-c -b-ua ua-d ", "labcap stopped"}; !labfake.InOrder(log, want) {
		t.Fatalf("n02repair.sh ran\n%s\nwant %q in order", log, want)
	}
	// A packet that comes before the block has cooled quarantines it.
	if early, _, _ := strings.Cut(log, "plan release-range "); strings.Contains(early, "injector replay") {
		t.Errorf("the old flow was sent before the range was released:\n%s", early)
	}
	if after := log[strings.Index(log, "/new "):]; strings.Contains(after, "injector replay") {
		t.Errorf("the old flow was sent in the call through relay-2:\n%s", after)
	}
	// The marks that each change of the ingress finds.
	if want := []string{"marks: .\n", "marks: .\n", "marks: rule-only revoke .\n", "marks: rule-only revoke revoked .\n"}; !labfake.InOrder(log, want) {
		t.Errorf("n02repair.sh ran\n%s\nwant %q in order", log, want)
	}
	b, _ = os.ReadFile(filepath.Join(out, "marks.tsv"))
	if want := []string{"rule-only\t", "revoke\t", "revoked\t", "forwarded\t", "late-end\t"}; !labfake.InOrder(string(b), want) {
		t.Errorf("marks.tsv has\n%s\nwant %q in order", b, want)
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

// A step that the product refuses is named, and no call goes through
// relay-2 after it.
func TestN02RepairDriverStops(t *testing.T) {
	for step, tc := range map[string]struct{ stop, env string }{
		"retire":        {"retire -record rec-a -block pa", "NO_RELAY_2="},
		"release-range": {"release-range", "NO_RELAY_2="},
		"add-block":     {`add-block -plan "*" -record rec-b`, "NO_RELAY_2="},
		"relay":         {"none", "NO_RELAY_2=1"},
	} {
		out, log, err := runN02Repair(t, tc.stop, tc.env)
		if b, rerr := os.ReadFile(filepath.Join(out, "stopped-at")); err != nil || string(b) != step+"\n" {
			t.Errorf("%s refused: %v, stopped-at %q, %v", step, err, b, rerr)
		}
		if strings.Contains(log, "/new ") {
			t.Errorf("%s refused: a call through relay-2:\n%s", step, log)
		}
	}
}

// What the lab does not do ends the run without the call through relay-2,
// and is no step of the product.
func TestN02RepairDriverFails(t *testing.T) {
	for name, env := range map[string]string{"a flow is left at the ingress": "LEFT=1", "a replay of the old flow fails": "REPLAY_FAILS=1"} {
		out, log, err := runN02Repair(t, "none", env)
		if _, serr := os.Stat(filepath.Join(out, "stopped-at")); err == nil || serr == nil || strings.Contains(log, "/new ") {
			t.Errorf("%s: %v, stopped-at %v:\n%s", name, err, serr, log)
		}
	}
}

// The old flow does not hold the lab lock, the runner's fd 3, and ends when
// the driver is killed.
func TestN02RepairDriverKilled(t *testing.T) {
	cmd, out, file := n02RepairCmd(t, "none")
	lock, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	cmd.ExtraFiles = []*os.File{lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// What else is left of the run, labcap among it, ends with the test.
	defer func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }()
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(300 * time.Millisecond) { //nolint:forbidigo // poll interval
			if time.Now().After(end) {
				t.Fatalf("not within 20 s: %s", what)
			}
		}
	}
	until("the old flow", func() bool { st, err := os.Stat(filepath.Join(out, "late.txt")); return err == nil && st.Size() > 0 })
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	var last string
	until("the end of the old flow", func() bool {
		b, err := os.ReadFile(file)
		same := err == nil && string(b) == last
		last = string(b)
		return same
	})
	if strings.Contains(last, "a replay has fd 3") {
		t.Errorf("a replay holds the lab lock:\n%s", last)
	}
}
