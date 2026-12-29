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

// lateKubectl answers f04late.sh's reads on a lab where relay-1's block
// cools once its Pod is deleted and is then Available again, and where
// Kamailio asks for strict source.
const lateKubectl = `case "$*" in
*"create -f -") cat >/dev/null ;;
*resourceClaimStatuses*) echo claim ;;
*"resourceclaim -o json"*)
  u=u1
  [ ! -e "$RUN/deleted" ] || u=u2
  echo '{"metadata": {"uid": "'$u'"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}' ;;
*"get setauthorities"*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}},
  {"spec": {"claimUID": "u2", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*"get deployment -n kamailio"*) [ -z "$NO_DEPLOYMENT" ] || exit 1; echo '{"spec": {"template": {"spec": {"containers": [{"args": ["-A", "WITH_STRICT_SOURCE"]}]}}}}' ;;
*"delete -n voip-ns1 pod/relay-1"*) echo delete >>"$RUN/log"; touch "$RUN/deleted" ;;
*"get resourceslices"*)
  t='[{"key": "dra.voip/state", "value": "Serving"}]'
  if [ -e "$RUN/deleted" ]; then
    echo >>"$RUN/deleted"
    t='[{"key": "dra.voip/state", "value": "Cooling"}]'
    [ "$(wc -l <"$RUN/deleted")" -lt 3 ] || { t='[]'; echo available >>"$RUN/log"; }
  fi
  echo '{"items": [{"spec": {"nodeName": "worker-a", "devices": [{"name": "b1", "taints": '"$t"'}]}}]}' ;;
*) echo '{"items": []}' ;;
esac
`

// runF04LateLab runs f04late.sh on a fake lab whose install has media.
func runF04LateLab(t *testing.T, media string, more ...string) (out, log string, err error) {
	t.Helper()
	env, _ := labfake.Lab(t, lateKubectl)
	run := t.TempDir()
	bin, stage := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH="), strings.TrimPrefix(env[2], "STAGE=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(stage, "bin", "injector"): "",
		filepath.Join(stage, "bin", "labcap"): `#!/bin/bash
mkdir -p "$4/capture" && touch "$4/capture/ready"
trap 'echo "labcap stopped" >>"$RUN/log"; exit 0' TERM
while :; do /usr/bin/sleep 0.05; done
`,
		// The second call ends once its trigger is there, and fails.
		filepath.Join(stage, "bin", "sipcase"): `#!/bin/bash
echo "sipcase $*" >>"$RUN/log"
while (($#)); do
  case $1 in -out) out=$2 ;; -a-ua) ua=$2 ;; esac
  shift
done
mkdir -p "$out/triggers" "$out/ua-a/out" "$out/ua-b/out"
printf 't\t10.77.0.21:4000\t10.77.0.11:30000\n' >"$out/ua-a/out/rtp-out.tsv"
printf 't\t10.77.0.22:4000\t10.77.0.11:30002\n' >"$out/ua-b/out/rtp-out.tsv"
[[ $ua == ua-c ]] || exit 0
touch "$out/triggers.tsv"
trap '/usr/bin/sleep 0.2; echo "sipcase stopped" >>"$RUN/log"; exit 1' TERM
[[ -z $NO_TRIGGERS ]] || rmdir "$out/triggers"
until [[ -e $out/triggers/call ]]; do /usr/bin/sleep 0.05; done
exit 1
`,
		filepath.Join(bin, "sudo"):  "#!/bin/sh\necho \"sudo $*\" >>\"$RUN/log\"\necho 'sent 0 0 1766275200000000000'\n",
		filepath.Join(bin, "sleep"): "#!/bin/sh\nexec /usr/bin/sleep 0.05\n",
		filepath.Join(bin, "ssh"):   "#!/bin/bash\ncat >/dev/null\n[[ $* != *'pgrep -x rtpengine'*/exe* ]] || { [[ -z $NO_RTPENGINE ]] && if [[ -n $STOCK_RELAY2 && -e $RUN/deleted ]]; then LEARNING=; fi && echo \"git-$(printf 'a%.0s' {1..40})${LEARNING- endpoint-learning=delayed}\"; }\n",
	})
	out = filepath.Join(run, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("./f04late.sh", out)
	cmd.Env = append(append(os.Environ(), env...), "RUN="+run, "F04_MEDIA="+media)
	cmd.Env = append(cmd.Env, more...)
	b, err := cmd.CombinedOutput()
	t.Logf("f04late.sh:\n%s", b)
	l, _ := os.ReadFile(filepath.Join(run, "log"))
	return out, string(l), err
}

func TestF04LateLab(t *testing.T) {
	t.Parallel()
	out, log, err := runF04LateLab(t, "delayed strict")
	if err != nil {
		t.Fatalf("f04late.sh: %v", err)
	}
	if want := []string{out + "/first -a-ua ua-a -b-ua ua-b", "delete\n", "available\n", out + "/new -a-ua ua-c -b-ua ua-d"}; !labfake.InOrder(log, want) {
		t.Errorf("f04late.sh ran\n%s\nwant %q in order", log, want)
	}
	for _, ends := range []string{"-from 10.77.0.21:4000 -to 10.77.0.11:30000 ", "-from 10.77.0.22:4000 -to 10.77.0.11:30002 "} {
		if want := "injector replay -pcap " + out + "/capture/bridge.pcap " + ends + "-first 0 -count 2000\n"; !strings.Contains(log, want) {
			t.Errorf("no %q in\n%s", want, log)
		}
	}
	for f, want := range map[string]string{"media.txt": "delayed strict\n", "new.exit": "1\n", "labcap.exit": "0\n",
		"replay-ua-a.txt": "sent 0 0 1766275200000000000\n", "replay-ua-b.txt": "sent 0 0 1766275200000000000\n"} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", f, b, err, want)
		}
	}
	for f, want := range map[string]string{"claim-1.json": `"u1"`, "claim-2.json": `"u2"`} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s = %q, %v; want %s", f, b, err, want)
		}
	}
}

// An install with other media settings than the variant's ends the run
// before its first call.
func TestF04LateLabMedia(t *testing.T) {
	t.Parallel()
	if _, log, err := runF04LateLab(t, "delayed"); err == nil || strings.Contains(log, "sipcase") {
		t.Errorf("f04late.sh = %v on an install with strict source, want it to fail before a call:\n%s", err, log)
	}
	if _, log, err := runF04LateLab(t, "delayed strict", "LEARNING="); err == nil || strings.Contains(log, "sipcase") {
		t.Errorf("f04late.sh = %v on an install with default learning, want it to fail before a call:\n%s", err, log)
	}
	if _, log, err := runF04LateLab(t, "delayed strict", "STOCK_RELAY2=1"); err == nil || !strings.Contains(log, "available") || strings.Contains(log, "-a-ua ua-c") {
		t.Errorf("f04late.sh = %v with default learning in relay-2, want it to fail before the second call:\n%s", err, log)
	}
	// What cannot be read is not an install without strict source, or with
	// default learning.
	if _, log, err := runF04LateLab(t, "delayed", "NO_DEPLOYMENT=1"); err == nil || strings.Contains(log, "sipcase") {
		t.Errorf("f04late.sh = %v without Kamailio's Deployment, want it to fail before a call:\n%s", err, log)
	}
	if _, log, err := runF04LateLab(t, "heuristic strict", "NO_RTPENGINE=1"); err == nil || strings.Contains(log, "sipcase") {
		t.Errorf("f04late.sh = %v without RTPengine, want it to fail before a call:\n%s", err, log)
	}
}

// A run that fails during the second call has sipcase stop the UAs and waits
// for it.
func TestF04LateLabStops(t *testing.T) {
	t.Parallel()
	if _, log, err := runF04LateLab(t, "delayed strict", "NO_TRIGGERS=1"); err == nil || !labfake.InOrder(log, []string{"sipcase stopped\n", "labcap stopped\n"}) {
		t.Errorf("f04late.sh = %v without the second call's triggers, want it to fail and sipcase stopped before labcap:\n%s", err, log)
	}
}
