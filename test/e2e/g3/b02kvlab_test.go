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
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// b02kvlab.sh places its calls through KubeVoIP's gateway as the SIP
// users, adds replica 2 with the change of its arm, probes on and gives
// the judge where replica 2 takes media. When the gateway does not get
// replica 2, it notes when it stopped waiting, and probes on only if
// replica 2 is Ready.
func TestB02KubeVoIPLab(t *testing.T) {
	t.Parallel()
	const login = " -registrar 10.77.0.240 -realm home -password pw -number "
	for _, tc := range []struct {
		arm, patch string
		grown      bool // the gateway gets replica 2
		ready      bool
	}{
		{"kubevoip-widen", `{"spec": {"replicas": 3, "media": {"end": 22767}}}`, true, true},
		{"kubevoip-replicas", `{"spec": {"replicas": 3}}`, true, true},
		{"kubevoip-widen", `{"spec": {"replicas": 3, "media": {"end": 22767}}}`, false, false},
		{"kubevoip-widen", `{"spec": {"replicas": 3, "media": {"end": 22767}}}`, false, true},
	} {
		config, media := "relay-rtpengine-0. relay-rtpengine-1.", ""
		if tc.grown {
			config += " relay-rtpengine-2."
		}
		if tc.ready {
			media = `, {"replica": 2, "externalAddress": "10.77.0.243", "media": {"start": 22512, "end": 22767}}`
		}
		env, log := labfake.Lab(t, `case "$*" in
*"--watch --output-watch-events"*) echo '{"type": "ADDED", "object": {"metadata": {"name": "relay"}}}'; exec sleep 60 ;;
*"sipgateway home -o jsonpath="*) echo 10.77.0.240 ;;
*"secret sip -o jsonpath="*) printf cHc= ;;
*"configmap home-sip-gateway-config -o json") echo '{"data": {"kamailio.cfg": "`+config+`"}}' ;;
*"get -n kubevoip deployments -o json") jq -n '{items: [("home-sip-gateway", "relay-rtpengine-\(range(3))") | {metadata: {name: ., generation: 2}, spec: {replicas: 1},
  status: {observedGeneration: 2, replicas: 1, updatedReplicas: 1, availableReplicas: 1}}]}' ;;
*"-l app.kubernetes.io/instance=relay-2 -o json") echo '{"items": [{"status": {"conditions": [{"type": "Ready", "status": "`+map[bool]string{true: "True", false: "False"}[tc.ready]+`"}]}}]}' ;;
*"get -n kubevoip mediarelays,"*) echo '{"items": [{"kind": "Pod"}, {"kind": "MediaRelay", "status": {"relays": [{"replica": 0}`+media+`]}}]}' ;;
esac
`)
		bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
		stage := strings.TrimPrefix(env[2], "STAGE=")
		labfake.WriteFiles(t, map[string]string{
			filepath.Join(bin, "go"):               fakeGo(log),
			filepath.Join(stage, "bin", "sipcase"): fakeSipcase(log),
		})
		out := t.TempDir()
		cmd := exec.Command("./b02kvlab.sh", out)
		cmd.Env = append(append(os.Environ(), env...), "B02_ARM="+tc.arm, "B02_BEFORE=2", "B02_PERIOD=1", "B02_AFTER=2", "B02_WAIT=1", labfake.FastSleep(t))
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("b02kvlab.sh for %s: %v\n%s", tc.arm, err, b)
		}
		flags := "-kubevoip 2 "
		if tc.ready {
			flags += "-media 10.77.0.243:22512-22767 "
		}
		b, _ := os.ReadFile(log)
		want := []string{"-out " + out + "/call" + login + "102 -limit 30m\n", "-a-ua ua-c -b-ua ua-d", " -beside run-1" + login + "104 -limit 45s\n",
			"patch -n kubevoip mediarelay relay --type merge -p " + tc.patch + "\n", "-a-ua ua-c -b-ua ua-d", "sipcase ended the call\n",
			"go run ./test/e2e/g3/cmd/expansion " + flags + "-call call " + out + " relay\n"}
		if !labfake.InOrder(string(b), want) {
			t.Errorf("%s: b02kvlab.sh's calls are not %q in order:\n%s", tc.arm, want, b)
		}
		if n := strings.Count(string(b), "cmd/expansion"); n < 1 || (n > 1) != tc.ready {
			t.Errorf("%s, grown %v, ready %v: b02kvlab.sh ran expansion %d times", tc.arm, tc.grown, tc.ready, n)
		}
		at, err := os.ReadFile(filepath.Join(out, "gave-up"))
		if _, perr := time.Parse(time.RFC3339Nano+"\n", string(at)); tc.grown != os.IsNotExist(err) || !tc.grown && perr != nil {
			t.Errorf("%s, grown %v: gave-up is %q, %v", tc.arm, tc.grown, at, err)
		}
		if b, err := os.ReadFile(filepath.Join(out, "plan.json")); err != nil || !strings.Contains(string(b), `"arm": "`+tc.arm+`"`) {
			t.Errorf("plan.json is %q, %v, want the arm %s", b, err, tc.arm)
		}
		for _, f := range []string{"before.json", "after.json", "watch-whole", "expansion.json"} {
			if _, err := os.Stat(filepath.Join(out, f)); err != nil {
				t.Error(err)
			}
		}
	}
	cmd := exec.Command("./b02kvlab.sh", t.TempDir())
	cmd.Env = append(os.Environ(), "STAGE=/stage", "LAB_STATE=/state", "KUBECONFIG=/kc", "B02_ARM=dra")
	if b, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("b02kvlab.sh ran the arm dra:\n%s", b)
	}
}
