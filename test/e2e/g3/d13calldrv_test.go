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
	"github.com/thc1006/dra-voip/test/media/oracle"
)

// runD13Call runs d13call.sh on a fake lab where the step stop does not
// succeed, and returns the output directory, the lab's calls and the
// driver's error. The clock of the driver's shell moves only when it sleeps.
// The transfer is refused until the driver has read worker-c's conflict,
// which with stop conflict never comes.
func runD13Call(t *testing.T, stop string) (string, string, error) {
	t.Helper()
	fake, out := t.TempDir(), filepath.Join(t.TempDir(), "first-call")
	joined, moved, again := filepath.Join(fake, "joined"), filepath.Join(fake, "moved"), filepath.Join(fake, "again")
	started, conflicted := filepath.Join(fake, "started"), filepath.Join(fake, "conflicted")
	kubectl := `case "$*" in
*"create -f -"*) if grep -q relay-2; then touch ` + again + `; fi ;;
*"get node worker-a -o json")
  r=Unknown && [ ! -e ` + joined + ` ] || r=True
  echo "{\"status\": {\"nodeInfo\": {\"systemUUID\": \"c\"}, \"conditions\": [{\"type\": \"Ready\", \"status\": \"$r\"}]}}" ;;
*"pod relay-1 -o name --ignore-not-found"*) ;;
*setauthorities*)
  c=true && [ "` + stop + `" != relay ] || [ ! -e ` + again + ` ] || c=false
  echo "{\"items\": [{\"spec\": {\"claimUID\": \"u1\", \"candidate\": $c, \"revision\": 1}, \"status\": {\"revision\": 1, \"readBack\": \"Matched\"}}]}" ;;
*resourceClaimStatuses*) echo claim ;;
*"resourceclaim -o json claim"*) echo '{"metadata": {"uid": "u1"}}' ;;
*"pod relay-2 -o json") echo '{"metadata": {"uid": "p2"}}' ;;
*relayepochs*) echo '{"items": [{"spec": {"block": "b1", "podUID": "p2"}}]}' ;;
*blockquarantines*)
  if [ "` + stop + `" = takeover ]; then echo '{"kind": "List", "items": []}'; else echo '{"kind": "List", "items": [{"spec": {"node": "worker-a", "block": "b0", "reason": "TransferInit"}}]}'; fi ;;
*resourceslices*)
  b=b1 && [ "` + stop + `" != slice ] || b=b0
  echo "{\"items\": [{\"spec\": {\"nodeName\": \"worker-a\", \"devices\": [{\"name\": \"$b\"}]}}]}" ;;
*endpointownership*)
  b1= && [ ! -e ` + moved + ` ] || b1=', {"name": "b1"}'
  eo='{"metadata": {"name": "demo.ip"}, "spec": {"realm": "demo", "localIP": "10.77.0.11", "blocks": [{"name": "b0"}'"$b1"'], "owners": [{"incarnation": 1, "machineUUID": "a"}'
  if [ -e ` + moved + ` ]; then
    eo="$eo"', {"incarnation": 2, "machineUUID": "c"}]}, "status": {"writerIncarnation": 2, "retiredBlocks": [{"name": "b0"}]}}'
  elif [ -e ` + started + ` ] && [ "` + stop + `" != conflict ]; then
    touch ` + conflicted + `
    eo="$eo"']}, "status": {"writerIncarnation": 1, "conflicts": [{"machineUUID": "c", "reason": "ForeignMachine"}]}}'
  else
    [ ! -e ` + joined + ` ] || touch ` + started + `
    eo="$eo"']}, "status": {"writerIncarnation": 1}}'
  fi
  case "$*" in *endpointownerships*) echo "{\"items\": [$eo]}" ;; *) echo "$eo" ;; esac ;;
*) echo '{}' ;;
esac
`
	env, calls := labfake.Lab(t, kubectl)
	state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
	clock := filepath.Join(fake, "clock.sh")
	bin, _, _ := strings.Cut(strings.TrimPrefix(env[0], "PATH="), string(os.PathListSeparator))
	const rtpengine = "localhost/dra-voip/rtpengine:mr26.0.1.33 sha256:"
	digest := "1"
	if stop == "image" {
		digest = "2"
	}
	labfake.WriteFiles(t, map[string]string{
		clock: "unset SECONDS\nSECONDS=0\nsleep() { SECONDS=$((SECONDS + $1)); }\n",
		filepath.Join(out, "images-worker-a.txt"): rtpengine + "1\n",
		filepath.Join(bin, "ssh"): "#!/bin/sh\nshift $(($# - 1))\necho \"ssh $1\" >>" + calls + `
cat >/dev/null
case "$1" in *"images ls"*) echo "` + rtpengine + digest + `" ;; esac
`,
		filepath.Join(state, "builds", "b1", "needs-revert"): `{"schema": 1, "runID": "g3-first-call"}`,
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"labctl $*\" >>" + calls + `
case $1 in
create-worker-c) mkdir -p "$3/lab-build/b1" && echo '[{"name": "worker-c", "uuid": "C"}]' >"$3/lab-build/b1/worker-c.json" ;;
join-worker-c) touch ` + joined + ` ;;
esac
`,
		filepath.Join(stage, "bin", "g0run"): "#!/bin/sh\necho \"g0run $*\" >>" + calls + `
[ "$1" != fence ] || echo '{"stopped": "2026-12-27T10:00:00Z"}' >` + out + `/fence.json
`,
		filepath.Join(stage, "bin", "dra-voip-plan"): "#!/bin/sh\necho \"plan $*\" >>" + calls + `
[ "$1" != "` + stop + `" ] || { echo "refused"; exit 1; }
[ "$1" != transfer ] || [ "` + stop + `" = conflict ] || [ -e ` + conflicted + ` ] || { echo "1 more conflicts"; exit 1; }
[ "$1" != transfer ] || { touch ` + moved + ` && echo "transferred demo.ip to worker-a"; }
`,
		filepath.Join(stage, "bin", "m04"):      "#!/bin/sh\necho '{\"records\": [{\"blocks\": [{\"name\": \"b0\"}, {\"name\": \"b1\"}]}]}'\n",
		filepath.Join(stage, "bin", "nftrules"): "#!/bin/sh\ncat >/dev/null\necho \"nftrules $*\" >>" + calls + "\n",
	})
	cmd := exec.Command("./d13call.sh", out)
	cmd.Env = append(append(os.Environ(), env...), "BASH_ENV="+clock)
	o, runErr := cmd.CombinedOutput()
	t.Logf("%s", o)
	b, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	return out, string(b), runErr
}

func TestD13CallDriver(t *testing.T) {
	out, calls, err := runD13Call(t, "")
	if err != nil {
		t.Fatal(err)
	}
	steps := []string{"labctl create-worker-c -evidence ", "g0run fence -vm worker-a -witness cp ", "delete -n voip-ns1 pod relay-1 ",
		"labctl join-worker-c -node worker-a ", "ssh sudo ip addr add 10.77.0.11/24 dev media0\n",
		"plan transfer -realm demo -ip 10.77.0.11 -node worker-a -machine-uuid C ", "plan retire -record demo.ip -block b0 ",
		"plan retire -record demo.ip -block b0 ", "plan add-block ", "nftrules -node worker-a\n", "ssh sudo nft -f -\n",
		"wait -n voip-ns1 --for=condition=Ready pod/relay-2 ", "g0run lab variant "}
	if !labfake.InOrder(calls, steps) {
		t.Errorf("the steps are not in the order %q:\n%s", steps, calls)
	}
	if b, err := os.ReadFile(filepath.Join(out, "steps.txt")); err != nil || strings.Contains(string(b), "not within") {
		t.Errorf("a wait ran out, or no steps.txt: %v\n%s", err, b)
	}
	if n := strings.Count(calls, "ip neigh flush to 10.77.0.11\n"); n != 4 {
		t.Errorf("%d VMs dropped their neighbor entry, want 4:\n%s", n, calls)
	}
	call := calls[strings.Index(calls, "g0run lab "):]
	for _, w := range []string{" -g2 " + out + " ", " -case M01 -purpose check -oracle ", " -worker-c " + out + "/worker-c.json"} {
		if !strings.Contains(call, w) {
			t.Errorf("the call lacks %q: %s", w, call)
		}
	}
	_, file, _ := strings.Cut(call, " -oracle ")
	file, _, _ = strings.Cut(file, " ")
	if _, _, err := oracle.LoadApproved(file); err != nil {
		t.Errorf("d13call.sh's oracle: %v", err)
	}
	obs, err := D13Call(out)
	if err != nil || len(obs) != 2 || obs[0].Result != "holds" || obs[1].Result != "void" {
		t.Errorf("judged %+v, %v; want a transfer that holds, and no run.json of the call", obs, err)
	}
}

// A step that does not succeed ends the run with its name, no call and the
// evidence for a verdict of FAIL.
func TestD13CallDriverStops(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"transfer", "takeover", "retire", "add-block", "slice", "relay"} {
		out, calls, rerr := runD13Call(t, stop)
		if b, err := os.ReadFile(filepath.Join(out, "stopped-at")); string(b) != stop+"\n" || rerr != nil {
			t.Errorf("%s: stopped-at has %q, %v; the driver ended with %v", stop, b, err, rerr)
		}
		if strings.Contains(calls, "g0run lab") {
			t.Errorf("%s: a call was placed:\n%s", stop, calls)
		}
		row := 0
		if stop == "relay" {
			row = 1
		}
		if obs, err := D13Call(out); err != nil || len(obs) != 2 || obs[row].Result != "fail" {
			t.Errorf("%s: judged %+v, %v; want row %d to fail", stop, obs, err, row)
		}
	}
}

// Without worker-c's conflict, which D13 judges, the transfer still runs.
func TestD13CallDriverNoConflict(t *testing.T) {
	t.Parallel()
	out, calls, err := runD13Call(t, "conflict")
	if _, serr := os.Stat(filepath.Join(out, "stopped-at")); err != nil || !os.IsNotExist(serr) || !strings.Contains(calls, "g0run lab variant ") {
		t.Errorf("the driver ended with %v, stopped-at %v:\n%s", err, serr, calls)
	}
}

// An RTPengine on worker-c that differs from worker-a's ends the run
// before the fence, and nothing fails.
func TestD13CallDriverImage(t *testing.T) {
	out, calls, err := runD13Call(t, "image")
	if err == nil || strings.Contains(calls, "g0run fence") {
		t.Errorf("the driver ended with %v:\n%s", err, calls)
	}
	obs, err := D13Call(out)
	if err != nil || len(obs) != 2 || obs[0].Result != "void" || obs[1].Result != "void" {
		t.Errorf("judged %+v, %v; want both void", obs, err)
	}
}
