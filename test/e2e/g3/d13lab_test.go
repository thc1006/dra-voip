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
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// runD13Lab runs d13lab.sh with extra in its environment on a fake lab
// whose sleep logs its seconds and returns at once, or for wait_for's
// sleep 2 sleeps with FAKE_WAIT_SLEEPS set, whose record has one
// conflict, and a second from its third read after worker-c joined unless
// FAKE_ONE_CONFLICT is set, and
// whose transfer is refused until relay-1's Pod is deleted. Its watches
// run 30 s unless stopped, or end at once with FAKE_WATCH_ENDS; with
// FAKE_RELAY_GONE relay-1's Pod is gone after the fence, and with
// FAKE_RELAY_ERR its get fails then; with FAKE_DELETE_ERR its first get
// after its delete fails and the second finds it; a get of it without a
// request timeout, or of its name without --request-timeout=30s, logs
// "kubectl hung". FAKE_CRICTL_RC fails
// crictl's list of dra-voip-node containers, and FAKE_CRICTL_EMPTY
// empties it on one VM; FAKE_NEW_POD adds container c2 of Pod u2 from the
// second list. ssh passes a command's stderr on when the command exits,
// unless it ends in 2>&1. crictl logs without -f prints "stderr of ID"
// on stderr between two lines. crictl logs -f gives a 401 line, on stderr,
// and it ends 0.2 s
// later with "followed ID" in the calls. FAKE_FOLLOW drop, timeout,
// gone, removed or quoted ends it 255, 124 or 1, removed with a stop
// event and quoted with one inside a line; timeout ends with half a
// line, which crictl logs without -f then prints whole after the same
// lines, and timeout-readfail and timeout-short make crictl logs
// without -f fail or print less; two
// adds container c3 of Pod u1, whose follow writes an event line while
// c1's writes half of one; drop-c3 adds c3 and ends only its follow 255;
// late-c1 adds c3 and ends c1's follow 255 once the driver has reaped
// c3's, which ends 0, or 0 if that takes over 10 s;
// hang makes it stop the driver and run on. pgrep logs its arguments.
// With FAKE_LATE date +%s is 800 s ahead after the join. FAKE_OLD_POD
// gone or err makes the old dra-voip-node Pod's get after T1 find no Pod
// or fail. Once Node worker-a is deleted, relay-1's Pod is gone, and so
// is the old dra-voip-node Pod from its second read unless FAKE_OLD_POD
// is stays.
// In node-deleted without FAKE_OLD_POD the Pod watch shows PodGC's
// delete of the old Pod. With FAKE_G0RUN_WAITS set, g0run faults logs
// each signal it gets and ends 5 s after the first. FAKE_GROUP_TERM does
// the same, and sleep 50 blocks, and g0run then sends TERM to the
// driver's process group. With FAKE_TOUCH_FAILS g0run faults makes
// watch-whole a link to a missing directory, and with FAKE_FAULTS it
// writes that file as faults.json. sudo logs its arguments; the
// injector's foreign adds the 10 datagrams it sends to the counter of
// media-worker-c-in, or fails with FAKE_PROBE_FAILS, and worker-c's
// datagram adds 1 to that of media-worker-c. The lab's serial
// logs are the files of FAKE_SERIAL. The fence stops worker-a at
// FAKE_STOPPED when set, and with FAKE_FENCE_FAILS it exits 1 and
// writes nothing. With FAKE_NO_MAC worker-c.json has no mediaMAC.
// It returns the output directory, the lab's calls and the driver's
// error.
func runD13Lab(t *testing.T, extra ...string) (string, string, error) {
	t.Helper()
	fake := t.TempDir()
	joined, deleted, fenced := filepath.Join(fake, "joined"), filepath.Join(fake, "deleted"), filepath.Join(fake, "fenced")
	nodeGone, driver, faults := filepath.Join(fake, "node-gone"), filepath.Join(fake, "driver-pid"), filepath.Join(fake, "faults")
	gone := `[ -e ` + deleted + ` ] || [ -e ` + nodeGone + ` ] || { [ -n "${FAKE_RELAY_GONE:-}" ] && [ -e ` + fenced + ` ]; }`
	kubectl := `case "$*" in
*"delete node worker-a"*) touch ` + nodeGone + ` ;;
*"delete -n voip-ns1 pod relay-1"*) touch ` + deleted + ` ;;
*"get -n voip-ns1 pod relay-1"*)
  case "$*" in
  *--request-timeout=30s*) ;;
  *"-o name"*) echo "kubectl hung" >>"$LAB_STATE/calls" ;;
  *--request-timeout=*) ;;
  *) echo "kubectl hung" >>"$LAB_STATE/calls" ;;
  esac
  if [ -n "${FAKE_RELAY_ERR:-}" ] && [ -e ` + fenced + ` ]; then exit 1; fi
  if [ -n "${FAKE_DELETE_ERR:-}" ] && [ -e ` + deleted + ` ]; then
    echo read >>` + deleted + `
    case $(wc -l <` + deleted + `) in 1) exit 1 ;; 2) echo pod/relay-1 && exit 0 ;; esac
  fi
  if ` + gone + `; then case "$*" in *--ignore-not-found*) exit 0 ;; esac; exit 1; fi
  case "$*" in *"-o name"*) echo pod/relay-1 ;; *) echo '{}' ;; esac ;;
*"--watch"*)
  echo '{"type": "ADDED", "object": {}}'
  case "$*:$D13_VARIANT:${FAKE_OLD_POD:-}" in *"pods -n dra-voip-system"*:node-deleted:)
    echo '{"type": "MODIFIED", "object": {"metadata": {"uid": "u1"}, "status": {"conditions": [{"type": "DisruptionTarget", "reason": "DeletionByPodGC", "lastTransitionTime": "2026-01-01T00:00:00Z"}]}}}' ;;
  esac
  [ -n "${FAKE_WATCH_ENDS:-}" ] || exec timeout 30 tail -f /dev/null ;;
*"get endpointownerships"*)
  c='[{}]'
  if [ -e ` + joined + ` ]; then
    echo read >>` + joined + `
    if [ "$(wc -l <` + joined + `)" -ge 3 ] && [ -z "${FAKE_ONE_CONFLICT:-}" ]; then c='[{}, {}]'; fi
  fi
  echo "{\"items\": [{\"spec\": {\"owners\": [{\"nodeName\": \"worker-a\"}]}, \"status\": {\"conflicts\": $c}}]}" ;;
*"get blockquarantines"*) echo '{"kind": "List", "items": []}' ;;
*"get node worker-a -o json") echo '{"status": {"conditions": [{"type": "Ready", "status": "Unknown"}]}}' ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*"get -n dra-voip-system pod/node-a -o json") echo '{"metadata": {"name": "node-a", "uid": "u1"}}' ;;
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
		filepath.Join(bin, "sleep"): "#!/bin/sh\necho \"sleep $1\" >>" + calls + "\n" + `[ -z "${FAKE_WAIT_SLEEPS:-}" ] || [ "$1" != 2 ] || exec /bin/sleep 2` + "\n" +
			`[ -z "${FAKE_GROUP_TERM:-}" ] || [ "$1" != 50 ] || exec /bin/sleep 60` + "\n",
		filepath.Join(bin, "sudo"): "#!/bin/sh\necho \"sudo $*\" >>" + calls + `
case "$*" in
"-n ls -1A -- "*) [ -z "${FAKE_SERIAL:-}" ] || ls -1A "$FAKE_SERIAL" ;;
"-n cat -- "*) cat "$FAKE_SERIAL/${4##*/}" ;;
*" foreign "*)
  [ -z "${FAKE_PROBE_FAILS:-}" ] || exit 1
  i=0
  until [ -s ` + faults + ` ] || [ $i -ge 100 ]; do /bin/sleep 0.1; i=$((i + 1)); done
  f=$(cat ` + faults + `)/injections/faults.json
  jq '(.[] | select(.id == "media-worker-c-in") | .nftCounter.after) += 10' "$f" >"$f.new" && mv "$f.new" "$f"
  seq 10 | sed 's/.*/sent & & 0/' ;;
esac
`,
		filepath.Join(bin, "pgrep"): "#!/bin/sh\necho \"pgrep $*\" >>" + calls + "\nPATH=${PATH#*:} exec pgrep \"$@\"\n",
		filepath.Join(bin, "date"): `#!/bin/sh
if [ -n "${FAKE_LATE:-}" ] && [ "$*" = +%s ] && [ -e ` + joined + ` ]; then echo $(($(/bin/date +%s) + 800)); else exec /bin/date "$@"; fi
`,
		filepath.Join(bin, "ssh"): `#!/bin/sh
for x; do [ "$x" = -- ] && break; h=$x; done
shift $(($# - 1))
echo "ssh $h $1" >>` + calls + `
cat >/dev/null
case "$1" in
*" 2>&1") exec 2>&1 ;;
*) e=$(mktemp) && exec 9>&2 2>"$e" && trap 'cat "$e" >&9; rm -f "$e"' EXIT ;;
esac
case "$1" in
*"crictl ps -a -o json"*)
  [ -z "${FAKE_CRICTL_RC:-}" ] || exit "$FAKE_CRICTL_RC"
  c='{"id": "c1", "labels": {"io.kubernetes.pod.uid": "u1"}}'
  if [ -n "${FAKE_NEW_POD:-}" ] && [ "$(grep -c "crictl ps -a -o json" ` + calls + `)" -ge 2 ]; then c="$c"', {"id": "c2", "labels": {"io.kubernetes.pod.uid": "u2"}}'; fi
  case ${FAKE_FOLLOW:-} in two | drop-c3 | late-c1) c="$c"', {"id": "c3", "labels": {"io.kubernetes.pod.uid": "u1"}}' ;; esac
  if [ "$h" = "dravoip@${FAKE_CRICTL_EMPTY:-}" ]; then echo '{"containers": []}'; else echo "{\"containers\": [$c]}"; fi ;;
*"crictl ps -a -q"*) [ -z "${FAKE_CRICTL_RC:-}" ] || exit "$FAKE_CRICTL_RC"; [ "$h" = "dravoip@${FAKE_CRICTL_EMPTY:-}" ] || echo c1 ;;
*/dev/udp/*)
  f=$(cat ` + faults + `)/injections/faults.json
  jq '(.[] | select(.id == "media-worker-c") | .nftCounter.after) += 1' "$f" >"$f.new" && mv "$f.new" "$f" ;;
*"crictl logs -f"*)
  id=${1%" 2>&1"} && id=${id##* }
  echo "following $id $$ $PPID" >>` + calls + `
  case ${FAKE_FOLLOW:-}:$id in
  hang:*)
    until [ -s ` + driver + ` ]; do /bin/sleep 0.1; done
    kill -TERM "$(cat ` + driver + `)"
    exec /bin/sleep 300 ;;
  two:c1) printf 'dravoip-event {"seq":1,"process":"c1",' && /bin/sleep 1 && printf '"kind":"cas"}\n' ;;
  two:c3) /bin/sleep 0.5 && printf 'dravoip-event {"seq":1,"process":"c3","kind":"cas"}\n' ;;
  late-c1:c1)
    i=0
    until p=$(sed -n 's/^following c3 [0-9]* //p' ` + calls + `) && [ -n "$p" ] && ! kill -0 "$p" 2>/dev/null; do
      [ $((i += 1)) -le 100 ] || exit 0
      /bin/sleep 0.1
    done ;;
  esac
  printf 'log of %s\n' "$id" && echo 'E1223 reflector.go: Unauthorized' >&2
  case ${FAKE_FOLLOW:-} in timeout*) printf more ;; esac
  case ${FAKE_FOLLOW:-} in
  removed) echo 'dravoip-event {"seq":2,"process":"c1","kind":"stop"}' ;;
  quoted) echo 'I1224 read dravoip-event {"seq":2,"process":"c1","kind":"stop"}' ;;
  esac
  /bin/sleep 0.2
  echo "followed $id" >>` + calls + `
  case ${FAKE_FOLLOW:-}:$id in drop:* | drop-c3:c3 | late-c1:c1) exit 255 ;; timeout*:*) exit 124 ;; gone:* | removed:* | quoted:*) exit 1 ;; esac ;;
*"crictl logs"*)
  id=${1%" 2>&1"} && id=${id##* }
  case ${FAKE_FOLLOW:-} in
  timeout-readfail) exit 1 ;;
  timeout-short) echo log && exit 0 ;;
  timeout) printf 'log of %s\n' "$id" && echo 'E1223 reflector.go: Unauthorized' >&2 && echo 'more lines' && exit 0 ;;
  esac
  echo "log of $id" && echo "stderr of $id" >&2 && echo "end of $id" ;;
esac
`,
		filepath.Join(state, "bin", "current", "labctl"): "#!/bin/sh\necho \"labctl $*\" >>" + calls + `
case $1 in
create-worker-c)
  mkdir -p "$3/lab-build/b1"
  if [ -n "${FAKE_NO_MAC:-}" ]; then echo '[{"uuid": "C"}]'; else echo '[{"uuid": "C", "mediaMAC": "52:54:00:4d:00:0d"}]'; fi >"$3/lab-build/b1/worker-c.json" ;;
join-worker-c) touch ` + joined + ` ;;
esac
`,
		filepath.Join(stage, "bin", "g0run"): "#!/bin/sh\necho \"g0run $*\" >>" + calls + `
for x; do [ "$p" = -out ] && o=$x; p=$x; done
mkdir -p "$o/injections"
case $1 in
faults)
  if [ -n "${FAKE_FAULTS:-}" ]; then cp "$FAKE_FAULTS" "$o/injections/faults.json"; else echo '[]' >"$o/injections/faults.json"; fi
  echo "$o" >` + faults + `
  [ -z "${FAKE_TOUCH_FAILS:-}" ] || ln -s missing/watch-whole "$o/watch-whole"
  [ -n "${FAKE_GROUP_TERM:-}${FAKE_G0RUN_WAITS:-}" ] || exit 0
  trap 'got=1; echo "g0run got a signal" >>` + calls + `' INT TERM HUP
  echo "g0run waits" >>` + calls + `
  if [ -n "${FAKE_GROUP_TERM:-}" ]; then
    i=0
    until grep -qx "sleep 50" ` + calls + ` || [ $i -ge 600 ]; do /bin/sleep 0.1; i=$((i + 1)); done
    [ "$PPID" -gt 1 ] && kill -TERM -"$PPID"
  fi
  i=0
  while [ -z "${got:-}" ] && [ $i -lt 600 ]; do /bin/sleep 0.1; i=$((i + 1)); done
  /bin/sleep 5
  echo "g0run exits" >>` + calls + ` ;;
fence)
  if [ -n "${FAKE_FENCE_FAILS:-}" ]; then exit 1; fi
  echo "{\"stopped\": \"${FAKE_STOPPED:-2026-12-21T00:13:30Z}\"}" >"$o/fence.json" && touch ` + fenced + ` ;;
esac
`,
		filepath.Join(stage, "bin", "dra-voip-plan"): "#!/bin/sh\necho \"dra-voip-plan $*\" >>" + calls + `
if ` + gone + `; then echo "transferred x"; else echo "x: Pods still use the claims of node worker-a: voip-ns1/relay-1" >&2; exit 1; fi
`,
	})
	out := t.TempDir()
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "d13lab.sh"), out)
	cmd.Env = append(append(os.Environ(), env...), extra...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Without this the driver would inherit a signal the test ignores, as
	// under nohup.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sigs)
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The follow of FAKE_FOLLOW=hang stops the driver by this pid.
	if err := os.WriteFile(driver, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		_ = cmd.Process.Kill()
		t.Error(err)
	}
	err := cmd.Wait()
	t.Logf("%s", b.String())
	c, _ := os.ReadFile(calls)
	return out, string(c), err
}

// The drop out to lm-worker-c counted nothing in the lab run of
// testdata/d13lab-faults.json, and here the drop in from it counts
// nothing either. d13lab.sh sends worker-c 10 datagrams from the injection
// point once worker-a is not Ready, with worker-c's MAC, and removes that
// neighbor after, also when the send fails. worker-c then sends worker-a
// one. Without worker-c's MAC it stops before the cuts.
func TestD13LabProbe(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("testdata", "d13lab-faults.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Replace(string(b), `"after":3}`, `"after":0}`, 1)
	fixture := filepath.Join(t.TempDir(), "faults.json")
	if err := os.WriteFile(fixture, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_FAULTS="+fixture)
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	in := "sudo -n ip netns exec dravoip-lab-injector "
	neigh := []string{in + "ip neigh replace 10.77.0.13 lladdr 52:54:00:4d:00:0d dev media0 nud permanent\n",
		"/bin/injector foreign -to 10.77.0.13:9 -duration 200ms -unconnected\n", in + "ip neigh del 10.77.0.13 dev media0\n"}
	if !labfake.InOrder(calls, append(neigh, "ssh dravoip@10.78.0.13 bash -c 'echo d13 >/dev/udp/10.77.0.11/9'\n", "sleep 50\n", "labctl join-worker-c")) {
		t.Errorf("calls\n%s\nwant in order %q, worker-c's datagram, sleep 50 and the join", calls, neigh)
	}
	var r Rejoined
	if err := readJSON(filepath.Join(out, "injections", "faults.json"), &r.Injections); err != nil {
		t.Fatal(err)
	}
	if _, _, voids := span(r.drops("media-")); len(voids) > 0 {
		t.Errorf("the media cut voids %q, want none", voids)
	}
	if _, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_PROBE_FAILS=1"); err == nil || !labfake.InOrder(calls, neigh) {
		t.Errorf("d13lab.sh with a failed send: %v, calls\n%s\nwant a failure and the neighbor removed", err, calls)
	}
	if _, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_NO_MAC=1"); err == nil || strings.Contains(calls, "g0run faults") {
		t.Errorf("d13lab.sh without mediaMAC: %v, calls\n%s\nwant a failure before the cuts", err, calls)
	}
}

// d13lab.sh has both machines copy their logs to their consoles from
// before the cuts, and the D13 judge reads them: a grant on worker-a in
// T2, before the fence, fails the run.
func TestD13LabConsole(t *testing.T) {
	t.Parallel()
	fixture, err := filepath.Abs(filepath.Join("testdata", "d13lab-faults.json"))
	if err != nil {
		t.Fatal(err)
	}
	t1, stopped := time.Date(2026, 12, 24, 21, 19, 53, 0, time.UTC), time.Date(2026, 12, 24, 21, 33, 9, 0, time.UTC)
	relay1 := []string{eventLine("p", 1, t1.Add(-time.Minute), "prepare-result", `{"cdiID": "dra.voip/block=b1"}`), eventLine("p", 2, t1.Add(-time.Minute), "cas", `{"ok": true}`),
		eventLine("p", 3, t1.Add(-time.Minute), "authorize-result", `{"result": "OK"}`), eventLine("p", 4, stopped.Add(-20*time.Second), "external-lock", "{}")}
	grant := eventLine("p", 5, stopped.Add(-10*time.Second), "authorize-result", `{"claim": "c1", "result": "OK"}`)
	for want, log := range map[string][]string{"holds": relay1, "fail": append(slices.Clone(relay1), grant)} {
		serial := t.TempDir()
		// virtlogd began a new file in the middle of worker-a's log.
		selfCheck := eventLine("c", 1, stopped.Add(-time.Minute), "self-check", "{}")
		a, c := console(t1, stopped, log...), console(t1, stopped.Add(time.Minute), selfCheck)
		for name, s := range map[string]string{"worker-a-serial.log.0": a[:len(a)/2], "worker-a-serial.log": a[len(a)/2:], "worker-c-serial.log": c} {
			edit(t, serial, name, s)
		}
		out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_FAULTS="+fixture, "FAKE_SERIAL="+serial, "FAKE_STOPPED="+stopped.Format(time.RFC3339))
		if err != nil {
			t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
		}
		unit := " sudo dmesg -n 1 && sudo systemd-run --unit=g3-nodelog perl /tmp/g3-nodelog.pl /var/log/pods /dev/ttyS0\n"
		if order := []string{"scp", "ssh dravoip@10.78.0.11" + unit, "scp", "ssh dravoip@10.78.0.13" + unit, "get node worker-a", "g0run fence", "worker-a-serial.log.0\n", "worker-a-serial.log\n", "worker-c-serial.log\n"}; !labfake.InOrder(calls, order) {
			t.Errorf("calls\n%s\nwant in order %q", calls, order)
		}
		file := filepath.Join(out, "marks.tsv")
		m, err := marks(file)
		if err != nil || m["copy-worker-a"].IsZero() || m["copying-worker-a"].Before(m["copy-worker-a"]) || m["copy-worker-c"].Before(m["copying-worker-a"]) || m["copying-worker-c"].Before(m["copy-worker-c"]) {
			t.Errorf("marks.tsv = %v, %v; want the start of both copies", m, err)
		}
		// The copies on the consoles began at t1, and worker-c's goes on past the transfer.
		s := fmt.Sprintf("transfer-after\t%d\n", stopped.Add(30*time.Second).Unix())
		for _, n := range []string{"copy-worker-a", "copying-worker-a", "copy-worker-c", "copying-worker-c"} {
			s += fmt.Sprintf("%s\t%d\n", n, t1.Unix())
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		edit(t, out, "marks.tsv", string(b)+s)
		// The fake crictl's logs have no events.
		edit(t, out, "old-node-u1.c1.log", relay1[3]+"\n")
		edit(t, out, "node-c.c1.log", selfCheck+"\n")
		if obs, err := D13(out); err != nil || len(obs) != 6 || string(obs[4].Result) != want {
			t.Errorf("D13() with %q on worker-a's console = %v, %v; want d13-no-grant-before-fence %s", log, obs, err, want)
		}
	}
}

// d13lab.sh makes worker-c before the cuts, runs every cut of the run as
// one g0run faults plan, and joins worker-c as worker-a inside T1.
func TestD13LabJoin(t *testing.T) {
	t.Parallel()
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

// After a fence that g0run could not prove, d13lab.sh does not transfer
// the record or delete relay-1's Pod, and leaves what the judge reads.
func TestD13LabFenceFails(t *testing.T) {
	t.Parallel()
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_FENCE_FAILS=1")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	want := []string{"g0run fence", "get -n voip-ns1 pod relay-1 -o json", "get blockquarantines", "ssh dravoip@10.78.0.13 sudo crictl ps -a -q"}
	if !labfake.InOrder(calls, want) || strings.Contains(calls, "dra-voip-plan") || strings.Contains(calls, "delete -n voip-ns1 pod relay-1") {
		t.Errorf("calls\n%s\nwant in order %q, no transfer and relay-1 kept", calls, want)
	}
	if obs, err := D13(out); err != nil || obs[len(obs)-1].Kind != "d13-transfer" || obs[len(obs)-1].Result != "void" {
		t.Errorf("D13() = %v, %v; want d13-transfer void", obs, err)
	}
}

// After T1 d13lab.sh reads the old machine, fences it, transfers the
// record before and after relay-1's Pod is deleted with force, and leaves
// what the D13 judge reads.
func TestD13LabFence(t *testing.T) {
	t.Parallel()
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	want := []string{"labctl join-worker-c", "ssh dravoip@10.78.0.11 true", "get -n dra-voip-system pod",
		"ssh dravoip@10.78.0.11 sudo crictl ps -a -o json", "crictl logs -f c1", "ssh dravoip@10.78.0.11 sudo crictl ps -a\n",
		"ssh dravoip@10.78.0.11 sudo crictl ps -a -o json",
		"g0run fence -vm worker-a -witness cp -after 15s -for 60s -out " + out + " -state", "-lock-fd 3",
		"get -n voip-ns1 pod relay-1 -o json", "dra-voip-plan transfer -realm", "-node worker-a -machine-uuid C -fencing-ref", "delete -n voip-ns1 pod relay-1 --grace-period=0 --force",
		"dra-voip-plan transfer", "get blockquarantines", "ssh dravoip@10.78.0.13 sudo crictl ps -a -q"}
	if !labfake.InOrder(calls, want) || strings.Contains(calls, "kubectl hung") {
		t.Errorf("d13lab.sh's calls are not %q in order with no kubectl hung:\n%s", want, calls)
	}
	// The old machine's logs are followed until 720 s, the fence waits
	// for T2 at 780 s, and relay-1's delete for 300 s after the fence.
	for _, re := range []string{`(?s)ssh dravoip@10.78.0.11 true\n.*ssh dravoip@10.78.0.11 sudo timeout 7[0-2]\d crictl logs -f c1 2>&1\n.*sleep 7[0-2]\d\n.*ssh dravoip@10.78.0.11 sudo crictl ps -a\n`,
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
	if b, err := os.ReadFile(filepath.Join(out, "old-node-u1.c1.log")); string(b) != "log of c1\nE1223 reflector.go: Unauthorized\n" {
		t.Errorf("old-node-u1.c1.log = %q, %v; want the followed log of container c1 of Pod u1", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "node-c.c1.log")); string(b) != "log of c1\nstderr of c1\nend of c1\n" {
		t.Errorf("node-c.c1.log = %q, %v; want the log of container c1 on worker-c in order", b, err)
	}
}

// A watch that ended early leaves no watch-whole, also after the exit
// trap stops the watches a second time.
func TestD13LabWatchEnded(t *testing.T) {
	t.Parallel()
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_WATCH_ENDS=1")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if _, err := os.Stat(filepath.Join(out, "watch-whole")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("d13lab.sh with every watch ended: stat watch-whole = %v, want it missing", err)
	}
}

// A TERM to the run's process group reaches g0run faults once, from
// finish, which waits for it.
func TestD13LabGroupTerm(t *testing.T) {
	t.Parallel()
	_, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_GROUP_TERM=1")
	want := []string{"g0run got a signal", "g0run exits"}
	if n := strings.Count(calls, "g0run got a signal"); err == nil || n != 1 || !labfake.InOrder(calls, want) {
		t.Errorf("d13lab.sh with a TERM to its group: error %v, g0run got %d signals, calls\n%s\nwant an error, one signal and %q in order", err, n, calls, want)
	}
}

// An INT, TERM or HUP that comes after g0run faults starts and before cut
// holds its pid still reaches g0run once, from finish.
func TestD13LabTermBeforeCut(t *testing.T) {
	t.Parallel()
	for _, sig := range []string{"INT", "TERM", "HUP"} {
		t.Run(sig, func(t *testing.T) {
			t.Parallel()
			_, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_G0RUN_WAITS=1", signalAtCut(t, sig))
			want := []string{"g0run got a signal", "g0run exits"}
			if n := strings.Count(calls, "g0run got a signal"); err == nil || n != 1 || !labfake.InOrder(calls, want) {
				t.Errorf("d13lab.sh with %s before cut is set: error %v, g0run got %d signals, calls\n%s\nwant an error, one signal and %q in order", sig, err, n, calls, want)
			}
		})
	}
}

// finish run by a subshell does nothing; g0run faults gets its one signal
// from the driver's own finish.
func TestD13LabSubshellFinish(t *testing.T) {
	t.Parallel()
	_, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_G0RUN_WAITS=1", finishInSubshell(t))
	want := []string{"g0run got a signal", "g0run exits"}
	if n := strings.Count(calls, "g0run got a signal"); err == nil || n != 1 || !labfake.InOrder(calls, want) {
		t.Errorf("d13lab.sh with finish run in a subshell: error %v, g0run got %d signals, calls\n%s\nwant an error, one signal and %q in order", err, n, calls, want)
	}
}

// TERMs from the driver's subshells once cut is set, one of them as
// finish stops the watches, do not keep finish from stopping g0run
// faults.
func TestD13LabTermInFinish(t *testing.T) {
	t.Parallel()
	_, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_G0RUN_WAITS=1", atCommand(t, `-n ${cut:-} && $BASHPID != "$$"`, "kill -TERM $$"))
	want := []string{"g0run got a signal", "g0run exits"}
	if n := strings.Count(calls, "g0run got a signal"); err == nil || n != 1 || !labfake.InOrder(calls, want) {
		t.Errorf("d13lab.sh with TERMs from its subshells: error %v, g0run got %d signals, calls\n%s\nwant an error, one signal and %q in order", err, n, calls, want)
	}
}

// A watch-whole that touch cannot write does not keep finish from
// stopping g0run faults.
func TestD13LabTouchFails(t *testing.T) {
	t.Parallel()
	_, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_G0RUN_WAITS=1", "FAKE_TOUCH_FAILS=1", signalAtCut(t, "TERM"))
	if n := strings.Count(calls, "g0run got a signal"); err == nil || n != 1 {
		t.Errorf("d13lab.sh with watch-whole unwritable: error %v, g0run got %d signals, calls\n%s\nwant an error and one signal", err, n, calls)
	}
}

// With relay-1's Pod gone after the fence, d13lab.sh transfers only once,
// and the D13 judge voids d13-transfer.
func TestD13LabRelayGone(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_ONE_CONFLICT=1", "D13_CONFLICT_WAIT=3", "FAKE_WAIT_SLEEPS=1")
	if err != nil || strings.Count(calls, "dra-voip-plan transfer") != 2 {
		t.Fatalf("d13lab.sh: %v; want no error and two transfers\ncalls:\n%s", err, calls)
	}
	// 3 s of reads every 2 s, and eo-after-join.json's.
	if n := reads(calls, "labctl join-worker-c", "ssh dravoip@10.78.0.11 true", "get endpointownerships"); n > 4 {
		t.Errorf("d13lab.sh read the record %d times after the join, want at most 4:\n%s", n, calls)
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
	t.Parallel()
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
	t.Parallel()
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_OLD_POD=gone")
	if b, rerr := os.ReadFile(filepath.Join(out, "old-node-pod.json")); err != nil || rerr != nil || len(b) != 0 {
		t.Errorf("d13lab.sh with the old Pod gone: error %v, old-node-pod.json %q, %v; want no error and an empty file\ncalls:\n%s", err, b, rerr, calls)
	}
	oldSide := func() string {
		obs, err := D13(out)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(obs, func(o g1.Observation) bool { return o.Kind == "d13-old-side" })
		return string(obs[i].Result)
	}
	if got := oldSide(); got != "holds" {
		t.Errorf("d13-old-side with a 401 answer in the old Pod's log = %s, want holds", got)
	}
	edit(t, out, "old-node-u1.c1.log", "log of c1\n")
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
	t.Parallel()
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
	t.Parallel()
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-deleted")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	read := "get -n dra-voip-system pod node-a -o name --ignore-not-found"
	if want := []string{"delete node worker-a", read, read, "labctl join-worker-c"}; !labfake.InOrder(calls, want) {
		t.Errorf("d13lab.sh's calls are not %q in order:\n%s", want, calls)
	}
	// It follows the old machine's logs from when worker-a is back, waits
	// for the follow before 720 s, and does not read them again then.
	if re := `(?s)ssh dravoip@10.78.0.11 true\n.*ssh dravoip@10.78.0.11 sudo timeout 7[0-2]\d crictl logs -f c1 2>&1\n.*followed c1\n.*sleep 7[0-2]\d\n`; !regexp.MustCompile(re).MatchString(calls) {
		t.Errorf("d13lab.sh's calls do not match %s:\n%s", re, calls)
	}
	if n := len(regexp.MustCompile(`ssh dravoip@10.78.0.11 [^\n]*crictl logs`).FindAllString(calls, -1)); n != 1 {
		t.Errorf("d13lab.sh read the logs of worker-a %d times, want 1:\n%s", n, calls)
	}
	if b, err := os.ReadFile(filepath.Join(out, "old-node-u1.c1.log")); !strings.Contains(string(b), "Unauthorized") {
		t.Errorf("old-node-u1.c1.log = %q, %v; want the 401 line that only the follow gets", b, err)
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

// In fast-rejoin d13lab.sh deletes Node worker-a in T1 and worker-c joins
// at once.
func TestD13LabFastRejoin(t *testing.T) {
	t.Parallel()
	out, calls, err := runD13Lab(t, "D13_VARIANT=fast-rejoin")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if !labfake.InOrder(calls, []string{"sleep 50\n", "delete node worker-a", "labctl join-worker-c", "g0run fence"}) ||
		reads(calls, "delete node worker-a", "labctl join-worker-c", "pod node-a") != 0 {
		t.Errorf("d13lab.sh's calls have no delete of Node worker-a right before the join:\n%s", calls)
	}
	if obs, err := D13(out); err != nil || len(obs) != 6 || strings.Contains(fmt.Sprint(obs[0].Reasons), "variant") {
		t.Errorf("D13() of d13lab.sh's fast-rejoin run = %v, %v; want the variant known", obs, err)
	}
}

// In old-back d13lab.sh has no T2 and fences worker-a at 900 s.
func TestD13LabOldBack(t *testing.T) {
	t.Parallel()
	out, calls, err := runD13Lab(t, "D13_VARIANT=old-back")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if !regexp.MustCompile(`(?s)sleep (89\d|90\d)\n.*g0run fence`).MatchString(calls) || strings.Contains(calls, "delete node") {
		t.Errorf("d13lab.sh's calls have no wait until 900 s before the fence, or delete a Node:\n%s", calls)
	}
	var plan struct{ Steps []struct{ ID string } }
	if err := readJSON(filepath.Join(out, "plan.json"), &plan); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range plan.Steps {
		got = append(got, s.ID)
	}
	if want := []string{"media-worker-c", "media-worker-c-in", "t1-worker-a", "t1-worker-a-in"}; !slices.Equal(got, want) {
		t.Errorf("plan.json step IDs = %q, want %q", got, want)
	}
}

// In node-deleted d13lab.sh joins worker-c and runs to its end when PodGC
// leaves the old dra-voip-node Pod past the wait.
func TestD13LabPodGCLate(t *testing.T) {
	t.Parallel()
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-deleted", "FAKE_OLD_POD=stays", "D13_PODGC_WAIT=3", "FAKE_WAIT_SLEEPS=1")
	if err != nil || !labfake.InOrder(calls, []string{"delete node worker-a", "labctl join-worker-c", "g0run fence"}) {
		t.Fatalf("d13lab.sh: %v; want no error, and the join and the fence after Node worker-a's delete\ncalls:\n%s", err, calls)
	}
	if n := reads(calls, "delete node worker-a", "labctl join-worker-c", "pod node-a -o name"); n > 3 {
		t.Errorf("d13lab.sh read the old Pod %d times in 3 s of reads every 2 s, want at most 3:\n%s", n, calls)
	}
	if b, err := os.ReadFile(filepath.Join(out, "old-node-pod.json")); err != nil || len(b) == 0 {
		t.Errorf("d13lab.sh with the old Pod kept left old-node-pod.json = %q, %v; want the Pod", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "old-node-u1.c1.log")); !strings.Contains(string(b), "Unauthorized") {
		t.Errorf("old-node-u1.c1.log = %q, %v; want the line that only the follow gets", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "podgc-wait")); string(b) != "3\n" {
		t.Errorf("podgc-wait = %q, %v; want 3", b, err)
	}
}

// A dra-voip-node container that starts on the old machine after the
// follows began is read at 720 s.
func TestD13LabNewOldPod(t *testing.T) {
	t.Parallel()
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-deleted", "FAKE_NEW_POD=1")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if b, err := os.ReadFile(filepath.Join(out, "old-node-u2.c2.log")); string(b) != "log of c2\nstderr of c2\nend of c2\n" {
		t.Errorf("old-node-u2.c2.log = %q, %v; want the log of container c2 of Pod u2", b, err)
	}
}

// d13lab.sh goes on to the fence after a follow of the old machine's
// logs ends 0 or 124, or with dra-voip-node's stop event at a line's
// start, and fails otherwise, also when only the second follow fails, or
// when the read after a timeout fails or does not start with what the
// follow printed. Its exit trap then stops no follow that has ended.
func TestD13LabFollowDrop(t *testing.T) {
	for _, tc := range []struct {
		follow string
		fenced bool
	}{
		{follow: "drop"},
		{follow: "drop-c3"},
		{follow: "late-c1"},
		{follow: "gone"},
		{follow: "removed", fenced: true},
		{follow: "quoted"},
		{follow: "timeout", fenced: true},
		{follow: "timeout-readfail"},
		{follow: "timeout-short"},
	} {
		t.Run(tc.follow, func(t *testing.T) {
			t.Parallel()
			_, calls, err := runD13Lab(t, "D13_VARIANT=node-deleted", "FAKE_FOLLOW="+tc.follow)
			if (err == nil) != tc.fenced || strings.Contains(calls, "g0run fence") != tc.fenced {
				t.Errorf("d13lab.sh with FAKE_FOLLOW=%s: error %v, calls\n%s\nwant g0run fence called and no error %t", tc.follow, err, calls, tc.fenced)
			}
			for _, m := range regexp.MustCompile(`following (c\d) \d+ (\d+)`).FindAllStringSubmatch(calls, -1) {
				if strings.Contains(calls, "pgrep -P "+m[2]+"\n") {
					t.Errorf("d13lab.sh with FAKE_FOLLOW=%s: pgrep -P %s after the follow of %s ended, calls\n%s\nwant no signal to a follow that ended", tc.follow, m[2], m[1], calls)
				}
			}
		})
	}
}

// The follows of two containers of one Pod that write at once each go to
// that container's log.
func TestD13LabTwoContainers(t *testing.T) {
	t.Parallel()
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_FOLLOW=two")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	for _, c := range []string{"c1", "c3"} {
		b, err := os.ReadFile(filepath.Join(out, "old-node-u1."+c+".log"))
		if err != nil {
			t.Fatal(err)
		}
		if e, err := g1.ReadEvents(bytes.NewReader(b)); err != nil || len(e) != 1 {
			t.Errorf("events of container %s's log = %v, %v; want one\n%s", c, e, err, b)
		}
	}
}

// Stopped during a follow, d13lab.sh leaves no ssh of it running.
func TestD13LabFollowStopped(t *testing.T) {
	_, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_FOLLOW=hang")
	m := regexp.MustCompile(`following c1 (\d+)`).FindStringSubmatch(calls)
	if err == nil || m == nil {
		t.Fatalf("d13lab.sh: %v; want it stopped during the follow\ncalls:\n%s", err, calls)
	}
	pid, _ := strconv.Atoi(m[1])
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) { //nolint:forbidigo // poll interval
		// A zombie has ended; whoever adopted it may take long to reap it.
		b, err := os.ReadFile("/proc/" + m[1] + "/stat")
		if _, state, _ := strings.Cut(string(b), ") "); errors.Is(err, fs.ErrNotExist) || strings.HasPrefix(state, "Z") {
			break
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("ssh %d of the follow still runs 5 s after d13lab.sh ended", pid)
		}
	}
}

// After a follow that ended at its timeout, the Pod's log holds what
// crictl logs without -f printed.
func TestD13LabFollowTimeout(t *testing.T) {
	t.Parallel()
	out, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_FOLLOW=timeout")
	if err != nil {
		t.Fatalf("d13lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if b, err := os.ReadFile(filepath.Join(out, "old-node-u1.c1.log")); string(b) != "log of c1\nE1223 reflector.go: Unauthorized\nmore lines\n" {
		t.Errorf("old-node-u1.c1.log = %q, %v; want the log of c1 read after its follow", b, err)
	}
}

// When worker-a answers only after 720 s, d13lab.sh follows for 1 s.
func TestD13LabFollowLate(t *testing.T) {
	t.Parallel()
	_, calls, err := runD13Lab(t, "D13_VARIANT=node-kept", "FAKE_LATE=1")
	if err != nil || !strings.Contains(calls, "sudo timeout 1 crictl logs -f c1 2>&1\n") {
		t.Errorf("d13lab.sh after 720 s: error %v, calls\n%s\nwant no error and a follow of 1 s", err, calls)
	}
}

// reads counts read in calls after the first from, up to the next to.
func reads(calls, from, to, read string) int {
	_, s, _ := strings.Cut(calls, from)
	s, _, _ = strings.Cut(s, to)
	return strings.Count(s, read)
}

func TestD13LabUnknownVariant(t *testing.T) {
	_, calls, err := runD13Lab(t, "D13_VARIANT=new-machine")
	if err == nil || calls != "" {
		t.Errorf("d13lab.sh with D13_VARIANT=new-machine: error %v, calls %q; want an error and no call", err, calls)
	}
}
