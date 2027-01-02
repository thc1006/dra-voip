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
	"fmt"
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
// and b1 leaves the slice once it is retired. The first list of a node's blocks
// after a drain of its relays has one that cools, and calls gets "cooled NODE"
// at the next. Kamailio's Pod is on worker-a and, once deleted, waits for the
// uncordon; its incarnation is i2, no longer i1, from the third read after that.
// Once voip-controller is scaled to 0, b1 is the only block, and it cools once
// relay-1 is deleted.
const o01Kubectl = `did() { grep -q "$1" "$LAB_STATE/calls"; }
pod() { echo '{"metadata": {"name": "relay-w"}, "spec": {'$1'}, "status": {"conditions": [{"type": "PodScheduled", "reason": "Unschedulable"}]}}'; }
alone() { did "replicas=0"; }
ended() { did "kubectl delete pod -n voip-ns1 relay-1"; }
retired() { grep -q "dra-voip-plan retire" "$LAB_STATE/calls"; }
since() { sed "1,/$1/d" "$LAB_STATE/calls" | grep -c "$2"; } # the calls $2 after $1
record='{"metadata": {"name": "rec-a"}, "spec": {"owners": [{"nodeName": "worker-a"}], "blocks": [{"name": "b1", "advertisedIP": "10.77.0.11", "mediaFirst": 20000, "mediaLast": 20255, "retired": true, "kamailioSetID": 1}, {"name": "b3", "kamailioSetID": 2}]}, "status": {"retiredBlocks": [{"name": "b1"}]}}'
cooling='{"name": "b1", "taints": [{"key": "dra.voip/state", "value": "Cooling"}]}'
phase=Ended; if alone && ! ended; then phase=Registrable; fi
inc=i1; if did "kubectl uncordon" && [ "$(since "kubectl uncordon" "get controlterm kamailio-0")" -gt 2 ]; then inc=i2; fi
case "$*" in
*resourceslices*--watch*) echo '{"type": "ADDED", "object": {"spec": {"devices": [{"name": "b1"}]}}}'
  if alone; then until ended; do sleep 0.1; done; echo '{"type": "MODIFIED", "object": {"spec": {"devices": ['"$cooling"']}}}'; fi
  until retired; do sleep 0.1; done
  sleep 1 # later than the list
  echo '{"type": "MODIFIED", "object": {"spec": {"devices": []}}}'; exec sleep 60 ;;
*"create -f -"*) cat >/dev/null ;;
*--watch*) echo '{"type": "ADDED", "object": '"$(pod)"'}'
  until did "kubectl uncordon"; do sleep 0.1; done
  echo '{"type": "MODIFIED", "object": '"$(pod '"nodeName": "worker-a"')"'}'; exec sleep 60 ;;
*"pod relay-w -o json") if did "kubectl uncordon\|add-block"; then pod '"nodeName": "worker-a"'; else pod; fi ;;
*"get pods -n kamailio -l"*"-o json") u=k1; if did "delete pod -n kamailio kam-1"; then u=k2; fi
  echo '{"items": [{"metadata": {"uid": "'$u'"}, "status": {"containerStatuses": [{"name": "kamailio", "restartCount": 0, "containerID": "c1"}]}}]}' ;;
*"get pods -n kamailio -l"*) echo kam-1 ;;
*"logs -n kamailio kam-1 -c kamailio -f") echo "log of k1"; until did "delete pod -n kamailio kam-1"; do sleep 0.1; done ;;
*"get pod -n kamailio kam-1 --ignore-not-found"*) ;;
*"get -n kamailio pods -l"*) w='"nodeName": "worker-a"'; if did "delete pod -n kamailio kam-1" && ! did "kubectl uncordon"; then w=; fi
  echo '{"kind": "List", "items": ['"$(pod "$w" | sed 's/"relay-w"/"kam-1", "uid": "k1"/')"']}' ;;
*"get controlterm kamailio-0"*) echo "$inc"; [ "$inc" = i1 ] || echo "read i2" >>"$LAB_STATE/calls" ;;
*"get controlterms -o json") echo '{"kind": "List", "items": [{"metadata": {"name": "kamailio-0"}, "status": {"admission": "Open", "admissionReason": "2 of 2 sets are applied in incarnation '$inc'", "fenceAck": {"incarnation": "'$inc'"}}}]}' ;;
*"pod relay-2"*"-o jsonpath={.status.resourceClaimStatuses"*) echo claim-2 ;;
*"resourceclaim -o json claim-2") echo '{"metadata": {"uid": "u2"}}' ;;
*"-o jsonpath={.status.resourceClaimStatuses"*) echo claim ;;
*"resourceclaim -o json claim") b=b1; if did "add-block"; then b=b3; fi
  echo '{"metadata": {"uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"device": "'$b'"}]}}}}' ;;
*"get setauthorities -o json") echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}},
  {"spec": {"claimUID": "u2", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}, {"spec": {"setID": 1, "disabled": true}}]}' ;;
*"logs -n voip-ns1 relay-1"*) [ ! -e "$LAB_STATE/answered" ] || yes "Confirmed peer address" | head -4 ;;
*"get endpointownerships -o json") echo '{"items": [{"metadata": {"name": "rec-a"}, "spec": {"owners": [{"nodeName": "worker-a"}]}, "status": {"retiredBlocks": [{"name": "` + o01Retired + `", "clean": true}]}},
  {"metadata": {"name": "rec-b"}, "spec": {"owners": [{"nodeName": "worker-b"}]}}]}' ;;
*"get endpointownership rec-a -o json") echo "$record" ;;
*"get blockquarantines -o json") if did "force-stop"; then echo '{"kind": "List", "items": [{"spec": {"node": "worker-a", "block": "b1", "reason": "ForcedStop"}}]}'; else echo '{"kind": "List", "items": []}'; fi ;;
*unschedulable*) echo true ;;
*bootID*) echo boot-1 ;;
*"get node worker-a -o json") did "systemctl reboot" && echo '{"status": {"nodeInfo": {"bootID": "boot-2"}, "conditions": [{"type": "Ready", "status": "True"}]}}' ;;
*"get relayepoch re-1 -o json") echo '{"metadata": {"name": "re-1", "uid": "e1"}, "spec": {"block": "b1"}, "status": {"node": {"phase": "'$phase'"}}}' ;;
*"get relayepochs -o json") k='"registered": true, "token": "'$inc'"'; ! alone || k=
  echo '{"kind": "List", "items": [{"metadata": {"name": "re-1", "uid": "e1"}, "spec": {"node": "worker-a", "claimUID": "u1", "setID": 1, "block": "b1"}, "status": {"node": {"phase": "'$phase'"}, "kamailio": {'"$k"'}}},
  {"metadata": {"name": "re-2"}, "spec": {"node": "worker-b", "claimUID": "u2", "setID": 3}, "status": {"node": {"phase": "Ended"}, "kamailio": {"registered": true, "token": "'$inc'"}}}]}' ;;
*resourceslices*) n=$*; n=${n##*spec.nodeName=}; n=${n%% *}; lists=0
  if did "drain -node $n"; then lists=$(since "drain -node $n" "get resourceslices .*$n"); fi
  [ "$lists" != 2 ] || echo "cooled $n" >>"$LAB_STATE/calls"
  if [ "$lists" = 1 ]; then echo '{"items": [{"spec": {"driver": "dra.voip", "devices": ['"$cooling"']}}]}'; elif did "add-block"; then echo '{"items": [{"spec": {"driver": "dra.voip", "devices": [{"name": "b3"}]}}]}'; elif retired; then echo '{"items": []}'; elif alone && ended; then echo '{"items": [{"spec": {"driver": "dra.voip", "devices": ['"$cooling"']}}]}'; else
  echo '{"items": [{"spec": {"driver": "dra.voip", "devices": [{"name": "b1"}, {"name": "b2"}]}}]}'; fi ;;
*"get pods -A --field-selector"*) r=; if alone && ! ended; then r='{"metadata": {"namespace": "voip-ns1", "name": "relay-1"}, "spec": {"resourceClaims": [{"resourceClaimTemplateName": "relay-endpoint"}]}}'; fi
  echo '{"items": ['"$r"']}' ;;
*"logs -n dra-voip-system"*) ! alone || echo 'err="cooled block b1: its RelayEpoch does not exist"' ;;
*relaydrains*) if alone; then echo '{"items": []}'; exit; fi
  echo '{"items": [{"metadata": {"name": "rd-1"}, "spec": {"target": {"node": "worker-a"}}}, {"metadata": {"name": "rd-2"}, "spec": {"target": {"node": "worker-b"}}}]}' ;;
*"-o wide"*) echo "dra-voip-node-x 1/1 Running 0 1m" ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*) echo '{"kind": "List", "items": []}' ;;
esac
`

// o01Host is worker-a's host, whose values are not those of base-lab.json.
const o01Host = `case $1 in *"ip -4 -o addr show"*) [ -z "$LOST_SSH" ] || exit 255; cat <<'END'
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
until grep -q "dra-voip-plan drain\|replicas=0" "$LAB_STATE/calls"; do sleep 0.1; done
sleep 1
echo '{"Sets": {"ua-a": 1}}' >"$o/topology.json"
echo '{"start": "'$answer'", "smoke": [{"name": "tone", "ok": true}],
  "captureHealth": [{"capture": "bridge", "ready": {"ok": true}, "stop": {"ok": true}, "drops": {"ok": true}}],
  "ngRequests": [{"command": "answer", "at": "'$answer'"}, {"command": "delete", "at": "'$(date -u +%FT%T.%NZ)'"}],
  "directions": [{"loss": {"endToEnd": {"denominator": 10, "lost": 0}}}, {"loss": {"endToEnd": {"denominator": 10, "lost": 0}}}]}' >"$o/run.json"
`

// o01Sipcase is a sipcase lab that keeps when its call began and, for the
// call that runs on, waits for the driver's BYE.
const o01Sipcase = `#!/bin/bash
echo "sipcase $*" >>"$LAB_STATE/calls"
while (($#)); do [[ $1 != -out ]] || o=$2; shift; done
mkdir -p "$o/live/ua-a" "$o/triggers"; date -u +%FT%T.%NZ >"$o/began"
echo '{"id": "call", "result": "SIP/2.0 200 OK"}' >"$o/live/ua-a/steps.jsonl"
[[ $o == */call-after ]] || until [[ -e $o/triggers/bye ]]; do sleep 0.1; done
`

// o01Media writes the logs that caller and callee keep in dir of a call whose
// media go to relay, from the time in dir/began to until.
func o01Media(t *testing.T, dir, caller, callee, relay string, until time.Time) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "began"))
	if err != nil {
		t.Fatal(err)
	}
	from, err := time.Parse(time.RFC3339Nano+"\n", string(b))
	if err != nil {
		t.Fatal(err)
	}
	labfake.WriteFiles(t, map[string]string{filepath.Join(dir, caller, "out", "steps.jsonl"): fmt.Sprintf(`{"id": "call", "action": "invite", "start": %q}`+"\n", from.Format(time.RFC3339Nano))})
	for _, way := range [][2]string{{caller, callee}, {callee, caller}} {
		var s strings.Builder
		for i := 0; from.Add(time.Duration(i) * 20 * time.Millisecond).Before(until); i++ {
			_, _ = fmt.Fprintf(&s, "%s\t10.77.0.23:4000\t%s\t7\t%d\t%d\t0\tfalse\t%s%063d\n",
				from.Add(time.Duration(i)*20*time.Millisecond).Format(time.RFC3339Nano), relay, i, i*160, way[0][3:], i)
		}
		labfake.WriteFiles(t, map[string]string{filepath.Join(dir, way[0], "out", "rtp-out.tsv"): s.String(),
			filepath.Join(dir, way[1], "out", "rtp-in.tsv"): s.String(), filepath.Join(dir, way[0], "out", "exit-status"): "0\n"})
	}
}

// o01Lab runs o01lab.sh as variant against the fake cluster kubectl. It
// returns the run's directory, the file of the calls and what it printed.
func o01Lab(t *testing.T, variant, kubectl string, more ...string) (out, calls string, printed []byte, err error) {
	t.Helper()
	env, calls := labfake.Lab(t, kubectl)
	state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
	bin, _, _ := strings.Cut(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator))
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(bin, "ssh"):                            "#!/bin/sh\necho \"ssh $*\" >>" + calls + "\nshift $(($# - 1))\n" + o01Host,
		filepath.Join(state, "builds", "b1", "needs-revert"): `{"schema": 1, "runID": "g3-o01"}`,
		filepath.Join(stage, "bin", "g0run"):                 o01Call,
		filepath.Join(stage, "bin", "sipcase"):               o01Sipcase,
		filepath.Join(stage, "bin", "dra-voip-plan"):         "#!/bin/sh\necho \"dra-voip-plan $*\" >>" + calls + "\n[ \"$1\" != plan ] || echo '{\"records\": [{\"blocks\": [{\"name\": \"b3\"}]}]}' >\"$5\"\n",
		filepath.Join(stage, "bin", "m04"):                   "#!/bin/sh\necho \"m04 $*\" >>" + calls + "\n[ -z \"$NO_PLAN\" ] || exit 1\necho '" + o01Planned + "'\n",
		filepath.Join(stage, "bin", "nftrules"):              "#!/bin/sh\ncat >/dev/null\necho \"nftrules $*\" >>" + calls + "\n",
	})
	out = filepath.Join(t.TempDir(), variant)
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join("..", "..", "..", "..", "..", "test", "e2e", "g3", "o01lab.sh"), out)
	cmd.Env = append(append(append(os.Environ(), env...), "O01_VARIANT="+variant, "O01_POLL=1", "O01_HOLD=1"), more...)
	cmd.WaitDelay = 5 * time.Second
	printed, err = cmd.CombinedOutput()
	return out, calls, printed, err
}

// o01lab.sh runs the guide's commands in the guide's order, each as the guide
// has it, and leaves a run that the judge holds. Only reboot reboots
// worker-a. The access rules are loaded before the first relay and after each
// load of the counters.
func TestO01LabDriver(t *testing.T) {
	for _, variant := range []string{"maintenance", "reboot", "retire", "kamailio", "unregistered"} {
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
			held := 7
			if variant == "unregistered" {
				held = 8
				want = slices.Concat(access, []string{"cordon worker-a", "create -f -", "scale deployment -n dra-voip-system voip-controller --replicas=0", "uncordon worker-a",
					"kubectl cordon worker-a", "kubectl delete pod -n voip-ns1 relay-1", "delete relayepoch re-1", "voip-controller --replicas=1", "dra-voip-plan retire -record rec-a -block b1",
					"dra-voip-plan add-block"}, access, []string{"kubectl drain worker-a --ignore-daemonsets", "kubectl uncordon worker-a", "create -f -", "-duration 20s\n"})
			}
			if variant == "kamailio" {
				want = []string{"nftrules -node worker-b -access 10.77.0.11", "dravoip@10.78.0.12 -- sudo nft -f -", "nftrules -node worker-a -access 10.77.0.11", "dravoip@10.78.0.11 -- sudo nft -f -",
					"/call -kamailio 10.77.0.11 ", "kubectl cordon worker-a", "dra-voip-plan drain -node worker-a", "cooled worker-a",
					"kubectl cordon worker-b", "dra-voip-plan drain -node worker-b", "cooled worker-b", "delete pod -n kamailio kam-1", "kubectl drain worker-a --ignore-daemonsets", "delete relaydrain rd-1", "kubectl uncordon worker-a", "read i2", "get controlterms",
					"/call-after -kamailio 10.77.0.11 ", "delete relaydrain rd-2", "kubectl uncordon worker-b"}
				for f, want := range map[string]string{"kamailio-pods.txt": "k1 k2 whole\n", "kamailio-pods/k1.log": "log of k1\n"} {
					if b, err := os.ReadFile(filepath.Join(out, f)); string(b) != want {
						t.Errorf("%s is %q, %v; want %q", f, b, err, want)
					}
				}
				until, err := os.ReadFile(filepath.Join(out, "call", "until"))
				if err != nil {
					t.Fatal(err)
				}
				at, err := time.Parse(time.RFC3339Nano+"\n", string(until))
				if err != nil {
					t.Fatal(err)
				}
				o01Media(t, filepath.Join(out, "call"), "ua-a", "ua-b", "10.77.0.11:20000", at)
				o01Media(t, filepath.Join(out, "call-after"), "ua-c", "ua-d", "10.77.0.11:20000", time.Now().Add(20*time.Second))
			}
			if !labfake.InOrder(string(b), want) {
				t.Errorf("o01lab.sh's steps are not in the order %q:\n%s", want, b)
			}
			if strings.Contains(string(b), "nft insert rule") {
				t.Errorf("o01lab.sh loads a rule that the guide does not have:\n%s", b)
			}
			if variant == "retire" || variant == "unregistered" {
				checkO01Inventory(t, filepath.Join(out, "inventory.json"))
			}
			// g0run reads there which retired relays still have a Pod.
			if _, err := os.Stat(filepath.Join(out, "relaypods.json")); err != nil && variant != "kamailio" {
				t.Error(err)
			}
			obs, err := g3.O01(out)
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range obs {
				if o.Result == "holds" {
					held--
				} else if o.Kind != "o01-cooling" { // the judge wants a minute there
					t.Errorf("%s is %s: %q", o.Kind, o.Result, o.Reasons)
				}
			}
			if held != 0 {
				t.Errorf("O01() = %+v, with %d too few that hold", obs, held)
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
// a block that the forced stop does not quarantine, a plan that m04 does not
// write or an ssh that loses the host ends the run, which is then void and not
// a fail of the guide.
func TestO01LabSetup(t *testing.T) {
	for _, tt := range []struct{ name, variant, never, env string }{
		{"no reboot", "reboot", `did "systemctl reboot"`, "O01_SETUP=1"},
		{"no quarantine", "retire", `did "force-stop"`, "O01_SETUP=1"},
		{"no plan", "retire", "", "NO_PLAN=1"},
		{"lost ssh", "retire", "", "LOST_SSH=1"},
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
