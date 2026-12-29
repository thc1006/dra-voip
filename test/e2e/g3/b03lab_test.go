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

// b03lab.sh deletes relay-1, then changes KubeVoIP's relays beside a call
// through our Kamailio, and our relays beside one through KubeVoIP. In the
// mode hostnetwork it keeps what the scheduler says of a third relay.
func TestB03Lab(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode      string
		had       string
		add, back []string // what asks KubeVoIP for more relays, and for as many as before
	}{
		{"service", "2", []string{`-p {"spec": {"replicas": 3, "media": {"end": 22767}}}` + "\n"}, []string{`-p {"spec": {"replicas": 2, "media": {"end": 22511}}}` + "\n",
			"delete -n kubevoip deployment/relay-rtpengine-2 service/relay-rtpengine-2\n"}},
		{"hostnetwork", "1", []string{
			`"end": 22511}, "network": {"replicaOverrides":[{"replica":0,"externalAddress":"10.78.0.11"},{"replica":1,"externalAddress":"10.78.0.12"}]}}}` + "\n",
			`"end": 22767}, "network": {"replicaOverrides":[{"replica":0,"externalAddress":"10.78.0.11"},{"replica":1,"externalAddress":"10.78.0.12"},{"replica":2,"externalAddress":"10.78.0.11"}]}}}` + "\n",
			"--field-selector reason=FailedScheduling"}, []string{"taint node worker-a dravoip.test/kubevoip:NoSchedule\n", `"end": 22255}, "network": {"replicaOverrides":[{"replica":0,"externalAddress":"10.78.0.11"}]}}}` + "\n",
			"delete -n kubevoip deployment/relay-rtpengine-1 service/relay-rtpengine-1\n",
			"delete -n kubevoip deployment/relay-rtpengine-2 service/relay-rtpengine-2\n"}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			env, log := labfake.Lab(t, `n=$(grep -o '"replicas": [0-9]' "$LAB_STATE/calls" | tail -1 | cut -d' ' -f2)
n=${n:-`+tc.had+`}
# KubeVoIP keeps the Deployment of a relay that it no longer has.
kept=$n i=$n most=$(grep -o '"replicas": [0-9]' "$LAB_STATE/calls" | cut -d' ' -f2 | sort | tail -1)
while [ $i -lt ${most:-$n} ]; do
  grep -q "delete -n kubevoip deployment/relay-rtpengine-$i service/relay-rtpengine-$i$" "$LAB_STATE/calls" || kept=$((kept + 1))
  i=$((i + 1))
done
case "$*" in
*"get pods -A"*) echo '{"items": []}' ;;
*"configmap home-sip-gateway-config -o json") jq -n --argjson n "$n" '{data: {"kamailio.cfg": ([range($n) | "relay-rtpengine-\(.)."] | join(" "))}}' ;;
*"get -n kubevoip deployments -o json") jq -n --argjson n "$kept" '{items: [range($n) | {metadata: {name: "relay-rtpengine-\(.)", generation: 1}, spec: {replicas: 1},
  status: {observedGeneration: 1, replicas: 1, updatedReplicas: 1, availableReplicas: 1}}]}' ;;
*"get -n kubevoip pods -o json") echo '{"items": [{"metadata": {"labels": {"app.kubernetes.io/instance": "relay-`+tc.had+`"}}, "spec": {"nodeName": "worker-b"}}]}' ;;
*"-o jsonpath={.items[*].metadata.name}") echo relay-rtpengine-9 ;;
*"get -n kubevoip pods -l app.kubernetes.io/name=kamailio -o json") echo '{"items": [{"metadata": {"name": "gateway-old", "deletionTimestamp": "t"}}, {"metadata": {"name": "gateway-new"}}]}' ;;
# The gateway starts again after each patch, in hostnetwork beside relay 0
# on worker-a unless that is tainted, and gets no reply from it there.
*"logs -n kubevoip gateway-new")
  t=$(grep -E "taint node worker-a|\"replicas\": [0-9]" "$LAB_STATE/calls" | grep -B1 replicas | tail -2 | head -1)
  case "`+tc.mode+` $t" in "hostnetwork "*NoSchedule | service*) i=0 ;; *) i=1 ;; esac
  while [ $i -lt $n ]; do echo "rtpengine instance <udp:relay-rtpengine-$i.kubevoip.svc.cluster.local:2223> found, support for it enabled"; i=$((i + 1)); done ;;
*"reason=FailedScheduling"*) echo '{"items": [{"involvedObject": {"name": "relay-rtpengine-2-x"}, "message": "no free ports"}, {"involvedObject": {"name": "other"}}]}' ;;
*"sipgateway home -o jsonpath="*) echo 10.77.0.240 ;;
*"secret sip -o jsonpath="*) printf cHc= ;;
*"create -f -") cat >/dev/null ;;
*resourceClaimStatuses*) echo claim ;;
*"resourceclaim -o json claim"*) echo '{"metadata": {"uid": "u1"}}' ;;
*annotations.dra*voip/grant*) echo u1 ;;
*setauthorities*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
# A deleted Relay leaves its Pod, so only the Pod's delete ends the epoch.
*relayepochs*) p=Registrable; ! grep -q "delete -n voip-ns1 pod relay-" "$LAB_STATE/calls" || p=Ended
  echo '{"items": [{"spec": {"claimUID": "u1"}, "status": {"node": {"phase": "'$p'"}}}]}' ;;
*) echo '{"items": []}' ;;
esac
`)
			bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
			stage := strings.TrimPrefix(env[2], "STAGE=")
			labfake.WriteFiles(t, map[string]string{
				filepath.Join(bin, "go"):               "#!/bin/sh\necho \"go $*\" >>" + log + "\necho '{}'\n",
				filepath.Join(stage, "bin", "sipcase"): fakeSipcase(log),
			})
			out := t.TempDir()
			// The install keeps its files of KubeVoIP there.
			if err := os.Mkdir(filepath.Join(out, "kubevoip"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("./b03lab.sh", out)
			cmd.Env = append(append(os.Environ(), env...), "B03_MODE="+tc.mode, "B03_BEFORE=1", "B03_AFTER=1", labfake.FastSleep(t))
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("b03lab.sh: %v\n%s", err, b)
			}
			b, _ := os.ReadFile(log)
			want := []string{"delete -n voip-ns1 pod relay-1 --wait=false\n", "-out " + out + "/ours/call -limit 30m\n", "taint node worker-a dravoip.test/kubevoip:NoSchedule\n"}
			want = append(want, tc.add...)
			want = append(want, tc.back...)
			want = append(want, "sipcase ended the call\n", "logs -n kubevoip gateway-new\n", "-out "+out+"/kubevoip/call -registrar 10.77.0.240 -realm home -password pw -number 102 -limit 30m\n",
				"create -f -\n", "create -f -\n", "delete -n voip-ns1 pod relay-3 relay-4 --wait=false\n", "sipcase ended the call\n",
				"cmd/expansion -since 20", " -call call "+out+"/ours\n", " -call call "+out+"/kubevoip\n")
			if !labfake.InOrder(string(b), want) {
				t.Errorf("b03lab.sh's calls are not %q in order:\n%s", want, b)
			}
			if on, off := strings.LastIndex(string(b), "taint node worker-a dravoip.test/kubevoip:NoSchedule\n"), strings.LastIndex(string(b), "taint node worker-a dravoip.test/kubevoip:NoSchedule-\n"); off < on {
				t.Errorf("b03lab.sh left worker-a tainted:\n%s", b)
			}
			for _, d := range []string{"ours", "kubevoip"} {
				if b, err := os.ReadFile(filepath.Join(out, d, "changes.tsv")); err != nil || !strings.HasSuffix(string(b), "\tremoved\n") {
					t.Errorf("%s/changes.tsv is %q, %v, want its last step removed", d, b, err)
				}
				for _, f := range []string{"sockets/worker-a-before.txt", "sockets/worker-b-added.txt"} {
					if b, err := os.ReadFile(filepath.Join(out, d, f)); err != nil || !strings.Contains(string(b), "# pod relay-rtpengine-9\n") {
						t.Errorf("%s/%s is %q, %v, want the relay's Pod in it", d, f, b, err)
					}
				}
			}
			s, err := os.ReadFile(filepath.Join(out, "scheduling.json"))
			if host := tc.mode == "hostnetwork"; host != (err == nil) || host && (!strings.Contains(string(s), "no free ports") || strings.Contains(string(s), "other")) {
				t.Errorf("scheduling.json is %q, %v, in the mode %s", s, err, tc.mode)
			}
		})
	}
}
