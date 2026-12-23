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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// runD13Lab runs d13lab.sh with extra in its environment on a fake lab
// whose sleep logs its seconds and returns at once, whose record has one
// conflict, and a second from its third read after worker-c joined unless
// FAKE_ONE_CONFLICT is set, and
// whose transfer is refused until relay-1's Pod is deleted. Its watches
// run until stopped, or end at once with FAKE_WATCH_ENDS; with
// FAKE_RELAY_GONE relay-1's Pod is gone after the fence, and with
// FAKE_RELAY_ERR its get fails then; with FAKE_DELETE_ERR its first get
// after its delete fails and the second finds it. FAKE_CRICTL_RC fails
// crictl's list of dra-voip-node containers, and FAKE_CRICTL_EMPTY
// empties it on one VM. FAKE_OLD_POD gone or err makes the old
// dra-voip-node Pod's get after T1 find no Pod or fail. Once Node
// worker-a is deleted, relay-1's Pod is gone, and so is the old
// dra-voip-node Pod from its second read unless FAKE_OLD_POD is stays.
// In node-deleted without FAKE_OLD_POD the Pod watch shows PodGC's
// delete of the old Pod. It returns the output directory, the lab's
// calls and the driver's error.
func runD13Lab(t *testing.T, extra ...string) (string, string, error) {
	t.Helper()
	fake := t.TempDir()
	joined, deleted, fenced := filepath.Join(fake, "joined"), filepath.Join(fake, "deleted"), filepath.Join(fake, "fenced")
	nodeGone := filepath.Join(fake, "node-gone")
	gone := `[ -e ` + deleted + ` ] || [ -e ` + nodeGone + ` ] || { [ -n "${FAKE_RELAY_GONE:-}" ] && [ -e ` + fenced + ` ]; }`
	kubectl := `case "$*" in
*"delete node worker-a"*) touch ` + nodeGone + ` ;;
*"delete -n voip-ns1 pod relay-1"*) touch ` + deleted + ` ;;
*"get -n voip-ns1 pod relay-1"*)
  if [ -n "${FAKE_RELAY_ERR:-}" ] && [ -e ` + fenced + ` ]; then exit 1; fi
  if [ -n "${FAKE_DELETE_ERR:-}" ] && [ -e ` + deleted + ` ]; then
    echo read >>` + deleted + `
    case $(wc -l <` + deleted + `) in 1) exit 1 ;; 2) echo pod/relay-1 && exit 0 ;; esac
  fi
  if ` + gone + `; then case "$*" in *--ignore-not-found) exit 0 ;; esac; exit 1; fi
  case "$*" in *"-o name"*) echo pod/relay-1 ;; *) echo '{}' ;; esac ;;
*"--watch"*)
  echo '{"type": "ADDED", "object": {}}'
  case "$*:$D13_VARIANT:${FAKE_OLD_POD:-}" in *"pods -n dra-voip-system"*:node-deleted:)
    echo '{"type": "MODIFIED", "object": {"status": {"conditions": [{"type": "DisruptionTarget", "reason": "DeletionByPodGC", "lastTransitionTime": "2026-01-01T00:00:00Z"}]}}}' ;;
  esac
  [ -n "${FAKE_WATCH_ENDS:-}" ] || exec timeout 300 tail -f /dev/null ;;
*"get endpointownerships"*)
  c='[{}]'
  if [ -e ` + joined + ` ]; then
    echo read >>` + joined + `
    if [ "$(wc -l <` + joined + `)" -ge 3 ] && [ -z "${FAKE_ONE_CONFLICT:-}" ]; then c='[{}, {}]'; fi
  fi
  echo "{\"items\": [{\"spec\": {\"owners\": [{\"nodeName\": \"worker-a\"}]}, \"status\": {\"conflicts\": $c}}]}" ;;
*"get node worker-a -o json") echo '{"status": {"conditions": [{"type": "Ready", "status": "Unknown"}]}}' ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*"get -n dra-voip-system pod/node-a -o json") echo '{"metadata": {"name": "node-a"}}' ;;
*"get -n dra-voip-system pod node-a"*)
  [ "${FAKE_OLD_POD:-}" != err ] || exit 1
  [ ! -e ` + nodeGone + ` ] || echo read >>` + nodeGone + `
  if [ "${FAKE_OLD_POD:-}" = gone ] || { [ -e ` + nodeGone + ` ] && [ "${FAKE_OLD_POD:-}" != stays ] && [ "$(wc -l <` + nodeGone + `)" -ge 2 ]; }; then
    case "$*" in *--ignore-not-found) exit 0 ;; esac
    exit 1
  fi
  case "$*" in *"-o name"*) echo pod/node-a ;; *) echo '{}' ;; esac ;;
*) echo '{}' ;;
esac
`
	env, calls := labfake.Lab(t, kubectl)
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	state, stage := strings.TrimPrefix(env[1], "LAB_STATE="), strings.TrimPrefix(env[2], "STAGE=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(bin, "sleep"): "#!/bin/sh\necho \"sleep $1\" >>" + calls + "\n",
		filepath.Join(bin, "ssh"): `#!/bin/sh
for x; do [ "$x" = -- ] && break; h=$x; done
shift $(($# - 1))
echo "ssh $h $1" >>` + calls + `
cat >/dev/null
case "$1" in
*"crictl ps -a -o json"*)
  [ -z "${FAKE_CRICTL_RC:-}" ] || exit "$FAKE_CRICTL_RC"
  if [ "$h" = "dravoip@${FAKE_CRICTL_EMPTY:-}" ]; then echo '{"containers": []}'; else echo '{"containers": [{"id": "c1", "labels": {"io.kubernetes.pod.uid": "u1"}}]}'; fi ;;
*"crictl ps -a -q"*) [ -z "${FAKE_CRICTL_RC:-}" ] || exit "$FAKE_CRICTL_RC"; [ "$h" = "dravoip@${FAKE_CRICTL_EMPTY:-}" ] || echo c1 ;;
*"crictl logs"*) echo "log of ${1##* }" ;;
esac
`,
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"labctl $*\" >>" + calls + `
case $1 in
create-worker-c) mkdir -p "$3/lab-build/b1" && echo '[{"uuid": "C"}]' >"$3/lab-build/b1/worker-c.json" ;;
join-worker-c) touch ` + joined + ` ;;
esac
`,
		filepath.Join(stage, "bin", "g0run"): "#!/bin/sh\necho \"g0run $*\" >>" + calls + `
for x; do [ "$p" = -out ] && o=$x; p=$x; done
mkdir -p "$o/injections"
case $1 in
faults) echo '[]' >"$o/injections/faults.json" ;;
fence) echo '{"stopped": "2026-12-21T00:13:30Z"}' >"$o/fence.json" && touch ` + fenced + ` ;;
esac
`,
		filepath.Join(stage, "bin", "dra-voip-plan"): "#!/bin/sh\necho \"dra-voip-plan $*\" >>" + calls + `
if ` + gone + `; then echo "transferred x"; else echo "x: Pods still use the claims of node worker-a: voip-ns1/relay-1" >&2; exit 1; fi
`,
	})
	out := t.TempDir()
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "d13lab.sh"), out)
	cmd.Env = append(append(os.Environ(), env...), extra...)
	b, err := cmd.CombinedOutput()
	t.Logf("%s", b)
	c, _ := os.ReadFile(calls)
	return out, string(c), err
}

// d13lab.sh makes worker-c before the cuts, runs every cut of the run as
// one g0run faults plan, and joins worker-c as worker-a inside T1.
func TestD13LabJoin(t *testing.T) {
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	want := []string{"create -f", "wait -n voip-ns1 --for=condition=Ready pod/relay-1", "labctl create-worker-c -evidence " + out + "/evidence",
		"ssh dravoip@10.78.0.13 sudo install -d", "get node worker-a -o json", "labctl join-worker-c -node worker-a -state", "-lock-fd 3", "get endpointownerships"}
	// g0run faults runs in the background, so its line may come after later ones.
	faults := regexp.MustCompile(`(?m)^g0run faults -plan ` + regexp.QuoteMeta(out) + `/plan.json -out ` + regexp.QuoteMeta(out) + ` -start \S+ -state \S+ -lock-fd 3$`)
	if !labfake.InOrder(calls, want) || strings.Count(calls, "g0run faults") != 1 || !faults.MatchString(calls) {
		t.Errorf("d13lab.sh's calls are not %q in order with one g0run faults under the lab lock:\n%s", want, calls)
	}
	var plan struct {
		Steps []struct{ ID, Kind, Match, On, Off string }
	}
	if err := readJSON(filepath.Join(out, "plan.json"), &plan); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range plan.Steps {
		got = append(got, strings.Join([]string{s.ID, s.Kind, s.Match, s.On, s.Off}, " "))
	}
	wantPlan := []string{`media-worker-c port-block iifname "lm-worker-c" 0s 1500s`, `media-worker-c-in port-block oifname "lm-worker-c" 0s 1500s`,
		`t1-worker-a port-block iifname "lg-worker-a" 0s 600s`, `t1-worker-a-in port-block oifname "lg-worker-a" 0s 600s`,
		`t2-worker-a port-block iifname "lg-worker-a" 780s 1380s`, `t2-worker-a-in port-block oifname "lg-worker-a" 780s 1380s`}
	if !slices.Equal(got, wantPlan) {
		t.Errorf("plan.json steps = %q, want %q", got, wantPlan)
	}
	m, err := marks(filepath.Join(out, "marks.tsv"))
	if err != nil || m["join"].IsZero() || m["joined"].Before(m["join"]) {
		t.Errorf("marks.tsv = %v, %v; want join, then joined", m, err)
	}
	var eo struct{ Status struct{ Conflicts []any } }
	if err := readJSON(filepath.Join(out, "eo-after-join.json"), &eo); err != nil || len(eo.Status.Conflicts) != 2 {
		t.Errorf("eo-after-join.json has %d conflicts, %v; want 2 with the one that comes after the join", len(eo.Status.Conflicts), err)
	}
	for _, f := range []string{"worker-c.json", "node-before.json", "node-pod-before.json", "eo-applied.json", "node-after-join.json", "eo-after-join.json"} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || len(b) == 0 {
			t.Errorf("d13lab.sh left %s empty or missing: %v", f, err)
		}
	}
}

// After T1 d13lab.sh reads the old machine, fences it, transfers the
// record before and after relay-1's Pod is deleted with force, and leaves
// what the D13 judge reads.
func TestD13LabFence(t *testing.T) {
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	want := []string{"labctl join-worker-c", "ssh dravoip@10.78.0.11 true", "get -n dra-voip-system pod", "ssh dravoip@10.78.0.11 sudo crictl ps -a",
		"ssh dravoip@10.78.0.11 sudo crictl ps -a -o json", "ssh dravoip@10.78.0.11 sudo crictl logs c1",
		"g0run fence -vm worker-a -witness cp -after 15s -for 60s -out " + out + " -state", "-lock-fd 3",
		"get -n voip-ns1 pod relay-1 -o json", "dra-voip-plan transfer -realm", "-node worker-a -machine-uuid C -fencing-ref", "delete -n voip-ns1 pod relay-1 --grace-period=0 --force",
		"dra-voip-plan transfer", "get blockquarantines", "ssh dravoip@10.78.0.13 sudo crictl ps -a -q"}
	if !labfake.InOrder(calls, want) {
		t.Errorf("d13lab.sh's calls are not %q in order:\n%s", want, calls)
	}
	// The old machine is read at 720 s, the fence waits for T2 at 780 s,
	// and relay-1's delete for 300 s after the fence.
	for _, re := range []string{`(?s)ssh dravoip@10.78.0.11 true\n.*sleep 7[0-2]\d\n.*ssh dravoip@10.78.0.11 sudo crictl ps -a\n`,
		`(?s)sleep 7[6-8]\d\n.*g0run fence`, `(?s)g0run fence.*sleep (29\d|300)\n.*delete -n voip-ns1 pod relay-1`} {
		if !regexp.MustCompile(re).MatchString(calls) {
			t.Errorf("d13lab.sh's calls do not match %s:\n%s", re, calls)
		}
	}
	m, err := marks(filepath.Join(out, "marks.tsv"))
	if err != nil || m["transfer-after"].Before(m["joined"]) {
		t.Errorf("marks.tsv = %v, %v; want transfer-after after joined", m, err)
	}
	if obs, err := D13(out); err != nil || len(obs) != 6 || obs[5].Result != "holds" {
		t.Errorf("D13() of d13lab.sh's run = %v, %v; want 6 observations, d13-transfer holding", obs, err)
	}
	if _, err := os.Stat(filepath.Join(out, "watch-whole")); err != nil {
		t.Errorf("d13lab.sh with every watch running: %v; want watch-whole", err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "old-node-u1.log")); string(b) != "log of c1\n" {
		t.Errorf("old-node-u1.log = %q, %v; want the log of container c1 of Pod u1", b, err)
	}
}

// A watch that ended early leaves no watch-whole, also after the exit
// trap stops the watches a second time.
func TestD13LabWatchEnded(t *testing.T) {
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_WATCH_ENDS=1")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if _, err := os.Stat(filepath.Join(out, "watch-whole")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("d13lab.sh with every watch ended: stat watch-whole = %v, want it missing", err)
	}
}

// With relay-1's Pod gone after the fence, d13lab.sh transfers only once,
// and the D13 judge voids d13-transfer.
func TestD13LabRelayGone(t *testing.T) {
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_RELAY_GONE=1")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if n := strings.Count(calls, "dra-voip-plan transfer"); n != 1 || strings.Contains(calls, "delete -n voip-ns1 pod relay-1") {
		t.Errorf("d13lab.sh made %d transfers; want one and no delete of relay-1:\n%s", n, calls)
	}
	obs, err := D13(out)
	if err != nil || len(obs) != 6 || obs[5].Result != "void" || !strings.Contains(fmt.Sprint(obs[5].Reasons), "relay-1's Pod was gone") {
		t.Errorf("D13() of d13lab.sh's run = %v, %v; want d13-transfer void as relay-1's Pod was gone", obs, err)
	}
}

// d13lab.sh fails when it cannot tell whether relay-1's Pod is there
// after the fence.
func TestD13LabRelayUnread(t *testing.T) {
	_, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_RELAY_ERR=1")
	if err == nil || strings.Contains(calls, "dra-voip-plan transfer") {
		t.Errorf("d13lab.sh with relay-1's get failing after the fence: error %v, calls\n%s\nwant an error and no transfer", err, calls)
	}
}

// Without a second conflict after the join d13lab.sh goes on to the
// fence and the transfers, with one conflict in eo-after-join.json.
func TestD13LabOneConflict(t *testing.T) {
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_ONE_CONFLICT=1", "D13_CONFLICT_WAIT=3")
	if err != nil || strings.Count(calls, "dra-voip-plan transfer") != 2 {
		t.Fatalf("d13lab.sh: %v; want no error and two transfers\ncalls:\n%s", err, calls)
	}
	var eo struct{ Status struct{ Conflicts []any } }
	if err := readJSON(filepath.Join(out, "eo-after-join.json"), &eo); err != nil || len(eo.Status.Conflicts) != 1 {
		t.Errorf("eo-after-join.json has %d conflicts, %v; want 1", len(eo.Status.Conflicts), err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "conflict-wait")); string(b) != "3\n" {
		t.Errorf("conflict-wait = %q, %v; want 3", b, err)
	}
}

// d13lab.sh takes only a positive number of seconds for its waits.
func TestD13LabWaits(t *testing.T) {
	for _, env := range []string{"D13_CONFLICT_WAIT=0", "D13_CONFLICT_WAIT=abc", "D13_PODGC_WAIT=0"} {
		_, calls, err := runD13Lab(t, "D13_VARIANT=node-deleted", env)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || calls != "" {
			t.Errorf("d13lab.sh with %s: error %v, calls %q; want exit 2 and no call", env, err, calls)
		}
	}
}

// d13lab.sh transfers the second time only once a get of relay-1's Pod
// finds it gone after the delete, not when the get fails or finds it.
func TestD13LabDeleteErr(t *testing.T) {
	_, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_DELETE_ERR=1")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	_, after, _ := strings.Cut(calls, "delete -n voip-ns1 pod relay-1")
	before, _, _ := strings.Cut(after, "dra-voip-plan transfer")
	if n := strings.Count(before, "get -n voip-ns1 pod relay-1"); n != 3 {
		t.Errorf("d13lab.sh read relay-1's Pod %d times between its delete and the transfer, want 3:\n%s", n, calls)
	}
}

// After T1 d13lab.sh keeps an empty old-node-pod.json only when the old
// dra-voip-node Pod is gone, which the D13 judge reads as such, and fails
// when the get fails.
func TestD13LabOldPod(t *testing.T) {
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_OLD_POD=gone")
	if b, rerr := os.ReadFile(filepath.Join(out, "old-node-pod.json")); err != nil || rerr != nil || len(b) != 0 {
		t.Errorf("d13lab.sh with the old Pod gone: error %v, old-node-pod.json %q, %v; want no error and an empty file\ncalls:\n%s", err, b, rerr, calls)
	}
	// The fake's old dra-voip-node logs no 401 answer.
	if obs, err := D13(out); err != nil || !strings.Contains(fmt.Sprint(obs), "its Pod deleted, got no 401 answer") {
		t.Errorf("D13() of the run with the old Pod gone = %v, %v; want d13-old-side to fail for a deleted Pod", obs, err)
	}
	_, calls, err = runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_OLD_POD=err")
	if err == nil || strings.Contains(calls, "g0run fence") {
		t.Errorf("d13lab.sh with the old Pod's get failing: error %v, calls\n%s\nwant an error before the fence", err, calls)
	}
}

// d13lab.sh fails when ssh gives no list of dra-voip-node containers, on
// worker-a before the fence or on worker-c at the end.
func TestD13LabNoNodeLogs(t *testing.T) {
	for _, tc := range []struct {
		name, env string
		fenced    bool
	}{
		{name: "ssh failed", env: "FAKE_CRICTL_RC=255"},
		{name: "no container on worker-a", env: "FAKE_CRICTL_EMPTY=10.78.0.11"},
		{name: "no container on worker-c", env: "FAKE_CRICTL_EMPTY=10.78.0.13", fenced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", tc.env)
			if err == nil || strings.Contains(calls, "g0run fence") != tc.fenced {
				t.Errorf("d13lab.sh with %s: error %v, calls\n%s\nwant an error, g0run fence called %t", tc.env, err, calls, tc.fenced)
			}
		})
	}
}

// In node-deleted d13lab.sh deletes Node worker-a in T1 and waits for
// PodGC to delete the old dra-voip-node Pod before the join.
func TestD13LabNodeDeleted(t *testing.T) {
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-deleted")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	read := "get -n dra-voip-system pod node-a -o name --ignore-not-found"
	if want := []string{"delete node worker-a", read, read, "labctl join-worker-c"}; !labfake.InOrder(calls, want) {
		t.Errorf("d13lab.sh's calls are not %q in order:\n%s", want, calls)
	}
	// It reads the old machine's logs once worker-a is back, not at 720 s.
	if re := `(?s)ssh dravoip@10.78.0.11 true\n.*ssh dravoip@10.78.0.11 sudo crictl logs c1\n.*sleep 7[0-2]\d\n`; !regexp.MustCompile(re).MatchString(calls) {
		t.Errorf("d13lab.sh's calls do not match %s:\n%s", re, calls)
	}
	for _, f := range []string{"old-node-pod.json", "relay-1-before.json"} {
		if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || len(b) != 0 {
			t.Errorf("d13lab.sh in node-deleted left %s = %q, %v; want it empty", f, b, err)
		}
	}
	if obs, err := D13(out); err != nil || len(obs) != 6 || obs[5].Result == "void" {
		t.Errorf("D13() of d13lab.sh's node-deleted run = %v, %v; want d13-transfer not void", obs, err)
	}
}

// In node-deleted d13lab.sh joins worker-c and runs to its end when PodGC
// leaves the old dra-voip-node Pod past the wait.
func TestD13LabPodGCLate(t *testing.T) {
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-deleted", "FAKE_OLD_POD=stays", "D13_PODGC_WAIT=3")
	if err != nil || !labfake.InOrder(calls, []string{"delete node worker-a", "labctl join-worker-c", "g0run fence"}) {
		t.Fatalf("d13lab.sh: %v; want no error, and the join and the fence after Node worker-a's delete\ncalls:\n%s", err, calls)
	}
	if b, err := os.ReadFile(filepath.Join(out, "old-node-pod.json")); err != nil || len(b) == 0 {
		t.Errorf("d13lab.sh with the old Pod kept left old-node-pod.json = %q, %v; want the Pod", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "podgc-wait")); string(b) != "3\n" {
		t.Errorf("podgc-wait = %q, %v; want 3", b, err)
	}
}

func TestD13LabUnknownVariant(t *testing.T) {
	_, calls, err := runD13Lab(t, "D13_VARIANT=new-machine")
	if err == nil || calls != "" {
		t.Errorf("d13lab.sh with D13_VARIANT=new-machine: error %v, calls %q; want an error and no call", err, calls)
	}
}
