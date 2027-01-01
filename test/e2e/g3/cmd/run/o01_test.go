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
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// o01Kubectl answers for a cluster where relay-w gets worker-a once it is
// uncordoned or has a new block, worker-a boots again once it is asked to,
// and b1 leaves the slice once it is retired.
const o01Kubectl = `did() { grep -q "$1" "$LAB_STATE/calls"; }
pod() { echo '{"metadata": {"name": "relay-w"}, "spec": {'$1'}, "status": {"conditions": [{"type": "PodScheduled", "reason": "Unschedulable"}]}}'; }
retired() { grep -q "dra-voip-plan retire" "$LAB_STATE/calls"; }
record='{"metadata": {"name": "rec-a"}, "spec": {"owners": [{"nodeName": "worker-a"}], "blocks": [{"name": "b1", "retired": true, "kamailioSetID": 1}, {"name": "b3", "kamailioSetID": 2}]}, "status": {"retiredBlocks": [{"name": "b1"}]}}'
case "$*" in
*resourceslices*--watch*) echo '{"type": "ADDED", "object": {"spec": {"devices": [{"name": "b1"}]}}}'
  until retired; do sleep 0.1; done
  sleep 1 # later than the list
  echo '{"type": "MODIFIED", "object": {"spec": {"devices": []}}}'; exec sleep 60 ;;
*"create -f -"*) cat >/dev/null ;;
*--watch*) echo '{"type": "ADDED", "object": '"$(pod)"'}'
  until did "kubectl uncordon"; do sleep 0.1; done
  echo '{"type": "MODIFIED", "object": '"$(pod '"nodeName": "worker-a"')"'}'; exec sleep 60 ;;
*"pod relay-w -o json") if did "kubectl uncordon\|add-block"; then pod '"nodeName": "worker-a"'; else pod; fi ;;
*"-o jsonpath={.status.resourceClaimStatuses"*) echo claim ;;
*"resourceclaim -o json claim") b=b1; if did "add-block"; then b=b3; fi
  echo '{"metadata": {"uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"device": "'$b'"}]}}}}' ;;
*"get setauthorities -o json") echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}, {"spec": {"setID": 1, "disabled": true}}]}' ;;
*"logs -n voip-ns1 relay-1"*) [ ! -e "$LAB_STATE/answered" ] || yes "Confirmed peer address" | head -4 ;;
*"get endpointownerships -o json") echo '{"items": [{"metadata": {"name": "rec-a"}, "spec": {"owners": [{"nodeName": "worker-a"}]}, "status": {"retiredBlocks": [{"name": "` + o01Retired + `", "clean": true}]}}]}' ;;
*"get endpointownership rec-a -o json") echo "$record" ;;
*"get blockquarantines -o json") if did "force-stop"; then echo '{"kind": "List", "items": [{"spec": {"node": "worker-a", "block": "b1", "reason": "ForcedStop"}}]}'; else echo '{"kind": "List", "items": []}'; fi ;;
*unschedulable*) echo true ;;
*bootID*) echo boot-1 ;;
*"get node worker-a -o json") did "systemctl reboot" && echo '{"status": {"nodeInfo": {"bootID": "boot-2"}, "conditions": [{"type": "Ready", "status": "True"}]}}' ;;
*"get relayepochs -o json") echo '{"items": [{"metadata": {"name": "re-1"}, "spec": {"node": "worker-a", "claimUID": "u1", "setID": 1}, "status": {"node": {"phase": "Ended"}}}]}' ;;
*resourceslices*) if did "add-block"; then echo '{"items": [{"spec": {"driver": "dra.voip", "devices": [{"name": "b3"}]}}]}'; elif retired; then echo '{"items": []}'; else
  echo '{"items": [{"spec": {"driver": "dra.voip", "devices": [{"name": "b1"}, {"name": "b2"}]}}]}'; fi ;;
*relaydrains*) echo '{"items": [{"metadata": {"name": "rd-1"}, "spec": {"target": {"node": "worker-a"}}}]}' ;;
*"-o wide"*) echo "dra-voip-node-x 1/1 Running 0 1m" ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*) echo '{"kind": "List", "items": []}' ;;
esac
`

// o01Host is worker-a's host, whose values are not those of base-lab.json.
const o01Host = `case $1 in *"ip -4 -o addr show"*) cat <<'END'
1: lo    inet 127.0.0.1/8 scope host lo
2: enp1s0    inet 10.78.0.11/24 brd 10.78.0.255 scope global enp1s0
3: enp2s0    inet 10.77.0.11/24 scope global enp2s0
40000	60999
9100,9200-9210
1000
END
exit ;; esac
cat >/dev/null
`

// o01Retired is the planner's name for o01Planned's first block.
const o01Retired = "ep-0cb72c033ccec166614dd336"

// o01Planned is m04's plan: the record's retired block and one more, which
// m04 copies from it.
const o01Planned = `{"records": [{"name": "rec-a", "nodeName": "worker-a", "realm": "lab", "localIP": "10.77.0.11", "ipFamily": "IPv4", "blocks": [
{"name": "b1", "advertisedIP": "10.77.0.11", "mediaFirst": 20000, "mediaLast": 20255, "gateIngress": {"transport": "UDP", "bindIP": "10.77.0.11", "port": 25001}, "relayBackend": {"transport": "TCP", "bindIP": "127.0.0.1", "port": 26001}, "kamailioSetID": 1, "authority": "dra", "retired": true},
{"name": "b3", "advertisedIP": "10.77.0.11", "mediaFirst": 20256, "mediaLast": 20511, "gateIngress": {"transport": "UDP", "bindIP": "10.77.0.11", "port": 25002}, "relayBackend": {"transport": "TCP", "bindIP": "127.0.0.1", "port": 26002}, "kamailioSetID": 2, "authority": "dra", "retired": true}]}]}`

// o01Call is a g0run whose call-1 ends after the drain was asked for.
const o01Call = `#!/bin/bash
echo "g0run $*" >>"$LAB_STATE/calls"
while (($#)); do [[ $1 != -out ]] || o=$2; shift; done
mkdir -p "$o"; answer=$(date -u +%FT%T.%NZ); touch "$LAB_STATE/answered"
until grep -q "dra-voip-plan drain" "$LAB_STATE/calls"; do sleep 0.1; done
sleep 1
echo '{"Sets": {"ua-a": 1}}' >"$o/topology.json"
echo '{"start": "'$answer'", "smoke": [{"name": "tone", "ok": true}],
  "captureHealth": [{"capture": "bridge", "ready": {"ok": true}, "stop": {"ok": true}, "drops": {"ok": true}}],
  "ngRequests": [{"command": "answer", "at": "'$answer'"}, {"command": "delete", "at": "'$(date -u +%FT%T.%NZ)'"}],
  "directions": [{"loss": {"endToEnd": {"denominator": 10, "lost": 0}}}, {"loss": {"endToEnd": {"denominator": 10, "lost": 0}}}]}' >"$o/run.json"
`

// o01Lab runs o01lab.sh as variant against the fake cluster kubectl. It
// returns the run's directory, the file of the calls and what it printed.
func o01Lab(t *testing.T, variant, kubectl string, more ...string) (out, calls string, printed []byte, err error) {
	t.Helper()
	env, calls := labfake.Lab(t, kubectl)
	state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
	bin, _, _ := strings.Cut(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator))
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(bin, "ssh"):                            "#!/bin/sh\nshift $(($# - 1))\necho \"ssh $1\" >>" + calls + "\n" + o01Host,
		filepath.Join(state, "builds", "b1", "needs-revert"): `{"schema": 1, "runID": "g3-o01"}`,
		filepath.Join(stage, "bin", "g0run"):                 o01Call,
		filepath.Join(stage, "bin", "dra-voip-plan"):         "#!/bin/sh\necho \"dra-voip-plan $*\" >>" + calls + "\n[ \"$1\" != plan ] || echo '{\"records\": [{\"blocks\": [{\"name\": \"b3\"}]}]}' >\"$5\"\n",
		filepath.Join(stage, "bin", "m04"):                   "#!/bin/sh\necho \"m04 $*\" >>" + calls + "\n[ -z \"$NO_PLAN\" ] || exit 1\necho '" + o01Planned + "'\n",
		filepath.Join(stage, "bin", "nftrules"):              "#!/bin/sh\ncat >/dev/null\necho \"nftrules $*\" >>" + calls + "\n",
	})
	out = filepath.Join(t.TempDir(), variant)
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "test", "e2e", "g3", "o01lab.sh"), out)
	cmd.Env = append(append(append(os.Environ(), env...), "O01_VARIANT="+variant, "O01_POLL=1"), more...)
	cmd.WaitDelay = 5 * time.Second
	printed, err = cmd.CombinedOutput()
	return out, calls, printed, err
}

// o01lab.sh runs the guide's commands in the guide's order, each as the guide
// has it, and leaves a run that the judge holds. Only reboot reboots
// worker-a. The access rules are loaded before the first relay and after each
// load of the counters.
func TestO01LabDriver(t *testing.T) {
	for _, variant := range []string{"maintenance", "reboot", "retire"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			out, calls, b, err := o01Lab(t, variant, o01Kubectl)
			if err != nil {
				t.Fatalf("o01lab.sh: %v\n%s", err, b)
			}
			b, _ = os.ReadFile(calls)
			access := []string{"nftrules -node worker-a -access 10.77.0.10", "sudo nft -f -"}
			want := []string{"-duration 120s\n", "kubectl cordon worker-a", "dra-voip-plan drain -node worker-a", "get relayepochs", "kubectl drain worker-a --ignore-daemonsets"}
			reboot := []string{"sudo systemctl reboot", "get endpointownership rec-a", "nftrules -node worker-a", "sudo nft -f -"}
			switch {
			case variant == "reboot":
				want = slices.Concat(want, reboot, access)
			case strings.Contains(string(b), "systemctl reboot"):
				t.Errorf("o01lab.sh rebooted worker-a in %s", variant)
			}
			want = append(want, "delete relaydrain rd-1", "kubectl uncordon worker-a")
			if variant == "retire" {
				want = []string{"dra-voip-plan drain -relay voip-ns1/relay-1", "dra-voip-plan force-stop -relay voip-ns1/relay-1", "delete pod -n voip-ns1 relay-1",
					"dra-voip-plan retire -record rec-a -block b1 -witness-source kamailio", "dra-voip-plan retire -record rec-a -block b1 -witness-source kamailio",
					"ip -4 -o addr show", "m04 plan", "dra-voip-plan plan -inventory " + out + "/inventory.json -o " + out + "/plan.json", "dra-voip-plan add-block -plan " + out + "/plan.json -record rec-a -witness-source kamailio", "nftrules -node worker-a", "sudo nft -f -"}
				want = append(want, access...)
			}
			want = slices.Concat(access, want, []string{"-duration 20s\n"})
			if !labfake.InOrder(string(b), want) {
				t.Errorf("o01lab.sh's steps are not in the order %q:\n%s", want, b)
			}
			if strings.Contains(string(b), "nft insert rule") {
				t.Errorf("o01lab.sh loads a rule that the guide does not have:\n%s", b)
			}
			if variant == "retire" {
				checkO01Inventory(t, filepath.Join(out, "inventory.json"))
			}
			// g0run reads there which retired relays still have a Pod.
			if _, err := os.Stat(filepath.Join(out, "relaypods.json")); err != nil {
				t.Error(err)
			}
			obs, err := g3.O01(out)
			if err != nil || len(obs) != 7 {
				t.Fatalf("O01() = %+v, %v; want 7 observations", obs, err)
			}
			for _, o := range obs {
				if o.Result != "holds" {
					t.Errorf("%s is %s: %q", o.Kind, o.Result, o.Reasons)
				}
			}
		})
	}
}

// checkO01Inventory checks that the planner takes the inventory in file, that
// it has worker-a alone with the values of o01Host and the clean value of the
// retired block, and that the plan keeps the record's first block retired, the
// new one not.
func checkO01Inventory(t *testing.T, file string) {
	t.Helper()
	inv, err := plan.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := json.Marshal(inv.Nodes)
	const want = `{"worker-a":{"addresses":["10.78.0.11","10.77.0.11"],"ipLocalPortRange":{"first":40000,"last":60999},` +
		`"ipLocalReservedPorts":[{"first":9100,"last":9100},{"first":9200,"last":9210}],"ipUnprivilegedPortStart":1000}}`
	if err != nil || string(nodes) != want {
		t.Errorf("nodes of %s are %s, %v; want %s", file, nodes, err, want)
	}
	if c := inv.RetiredStatus[o01Retired]; len(inv.RetiredStatus) != 1 || c == nil || !*c {
		t.Errorf("retiredStatus of %s is %v, want %s clean", file, inv.RetiredStatus, o01Retired)
	}
	p, err := plan.Plan(inv)
	if err != nil {
		t.Fatal(err)
	}
	if b := p.Records[0].Blocks; len(b) != 2 || !b[0].Retired || b[1].Retired {
		t.Errorf("the plan of %s has the blocks %+v, want the retired one and a new one", file, b)
	}
}

// A set-up that does not come, a worker-a that stays down after its reboot,
// a block that the forced stop does not quarantine or a plan that m04 does
// not write, ends the run, which is then void and not a fail of the guide.
func TestO01LabSetup(t *testing.T) {
	for _, tt := range []struct{ name, variant, never, env string }{
		{"no reboot", "reboot", `did "systemctl reboot"`, "O01_SETUP=1"},
		{"no quarantine", "retire", `did "force-stop"`, "O01_SETUP=1"},
		{"no plan", "retire", "", "NO_PLAN=1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			kubectl := o01Kubectl
			if tt.never != "" {
				kubectl = strings.Replace(kubectl, tt.never, "false", 1)
			}
			out, _, b, err := o01Lab(t, tt.variant, kubectl, tt.env)
			if err == nil {
				t.Fatalf("o01lab.sh ended well without its set-up:\n%s", b)
			}
			obs, err := g3.O01(out)
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range obs {
				if o.Result == "fail" || o.Kind == "o01-guide" && o.Result != "void" {
					t.Errorf("%s is %s: %q", o.Kind, o.Result, o.Reasons)
				}
			}
		})
	}
}

func TestO01LabDriverUsage(t *testing.T) {
	env, _ := labfake.Lab(t, "")
	cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "test", "e2e", "g3", "o01lab.sh"), t.TempDir())
	cmd.Env = append(append(os.Environ(), env...), "O01_VARIANT=x")
	if err := cmd.Run(); err == nil || cmd.ProcessState.ExitCode() != 2 {
		t.Errorf("o01lab.sh with O01_VARIANT=x ended with %v, want status 2", err)
	}
}
