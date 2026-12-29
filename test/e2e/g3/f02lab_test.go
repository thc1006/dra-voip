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
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// nodeCopy is the copy that the fake worker-a keeps of dra-voip-node's log,
// from before the cut until dra-voip-node stopped.
var nodeCopy = fmt.Sprintf(`dravoip-event {"seq":1,"process":"a","realtime":%d,"kind":"start"}
dravoip-event {"seq":2,"process":"a","boottime":1,"realtime":%d,"kind":"stop"}
`, time.Date(2026, 12, 21, 0, 9, 0, 0, time.UTC).UnixNano(), time.Date(2026, 12, 21, 0, 15, 0, 0, time.UTC).UnixNano())

// runF02Lab runs f02lab.sh with extra in its environment on a fake lab
// whose sleep returns at once and whose watches run 30 s unless stopped,
// or end at once with FAKE_WATCH_ENDS. g0run's cut holds and is released.
// The out-of-service taint evicts dra-voip-node, whose Pod the watch on
// worker-a sees deleted, and worker-a keeps a copy of its log. A deleted
// Node worker-a is not found until a lookup after kubelet's restart, and
// with FAKE_DELETE_TERM set its delete sends the driver TERM. Once
// relay-a's Pod is deleted without force, it is gone and its RelayEpoch
// has ended, unless FAKE_NO_END is set. relay-n's Pod is not found once deleted. With FAKE_SSH_FAILS
// set to N, ssh fails the first N times it runs true or restarts kubelet;
// a restart of kubelet first sends FAKE_SSH_SIGNAL, as INT for Ctrl-C, to
// the driver's process group, ssh included. crictl on
// worker-a lists FAKE_NODE_CONTAINERS when set, else c0ffee, and its
// kubelet.conf names the API server FAKE_API_SERVER, else
// 10.78.0.10:6443. With FAKE_COPY_FAILS set, the copy of the log ends in
// the middle of an event, with an error, and with FAKE_NOT_HELD set
// worker-a does not hold the log open. The serial log has one probe of it
// a second, with the statuses in FAKE_PROBES, or 0 124 124 0 1 when that
// is unset, and a NUL byte before the third. FAKE_API_SH names a file that
// gets the probe script sent to worker-a. The API server never answers the
// cleanup's taint and delete: kubectl gives up with its timeout flags, and
// without them it logs "kubectl hung". With FAKE_BINDER_DELETES set the
// delete works, and kubectl names each object after it is deleted. With
// FAKE_G0RUN_WAITS set, g0run logs each signal it gets and ends 5 s after
// the first. FAKE_GROUP_TERM does the same, and sleep 50 blocks, and g0run
// then sends TERM to the driver's process group. With FAKE_OUTPUT_GONE=1
// the driver's output goes to a pipe that no one reads. g0run makes
// finish.txt a directory with FAKE_FINISH_DIR set, and watch-whole a link
// to a missing directory with FAKE_TOUCH_FAILS. It returns the output
// directory, the lab's calls and the driver's error.
func runF02Lab(t *testing.T, extra ...string) (string, string, error) {
	t.Helper()
	evicted, gone := filepath.Join(t.TempDir(), "evicted"), filepath.Join(t.TempDir(), "gone")
	restarted, ended := filepath.Join(t.TempDir(), "restarted"), filepath.Join(t.TempDir(), "ended")
	unprobed := filepath.Join(t.TempDir(), "unprobed")
	kubectl := `case "$*" in
*"delete -n voip-ns1 pod relay-n "*) touch ` + unprobed + ` ;;
*"get -n voip-ns1 pod relay-n --ignore-not-found -o name"*) [ -e ` + unprobed + ` ] || echo pod/relay-n ;;
*"` + endRelayA + `") [ -n "${FAKE_NO_END:-}" ] || touch ` + ended + ` ;;
*"get -n voip-ns1 pod relay-a --ignore-not-found -o name"*) [ -e ` + ended + ` ] || echo pod/relay-a ;;
*"get relayepochs -o json") [ ! -e ` + ended + ` ] || echo '{"items": [{"spec": {"claimUID": "u1"}, "status": {"node": {"endReason": "Stopped"}}}]}' ;;
*"taint node worker-a node.kubernetes.io/out-of-service=nodeshutdown:NoExecute") touch ` + evicted + ` ;;
*"get pods -n dra-voip-system --field-selector spec.nodeName=worker-a --watch"*)
  echo '{"type": "DELETED", "object": {"metadata": {"labels": {"app.kubernetes.io/name": "dra-voip-node"}}, "spec": {"nodeName": "worker-a"}, "status": {"conditions": [{"type": "DisruptionTarget", "status": "True", "reason": "DeletionByTaintManager"}]}}}'
  [ -n "${FAKE_WATCH_ENDS:-}" ] || exec timeout 30 tail -f /dev/null ;;
*"delete node worker-a") touch ` + gone + `; [ -z "${FAKE_DELETE_TERM:-}" ] || kill -TERM "$PPID" ;;
*"get node worker-a") [ ! -e ` + gone + ` ] || { [ -e ` + restarted + ` ] && rm ` + gone + `; } ;;
*"node worker-a -o json") [ ! -e ` + gone + ` ] && echo '{"status": {"conditions": [{"type": "Ready", "status": "Unknown"}]}}' ;;
*"--watch"*) echo '{"type": "ADDED", "object": {}}'; [ -n "${FAKE_WATCH_ENDS:-}" ] || exec timeout 30 tail -f /dev/null ;;
*"pod relay-b -o json") echo '{"metadata": {"namespace": "voip-ns1"}, "spec": {"containers": [{"name": "relay"}]}}' ;;
*"create -f -") cat >/dev/null ;;
*"-o jsonpath"*) echo c1 ;;
*"resourceclaim -o json c1") echo '{"metadata": {"name": "c1", "uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"pool": "worker-a", "device": "b1"}]}}}}' ;;
*"get resourceslices -o json") echo '{"items": [{"spec": {"devices": [{"name": "b1", "taints": [{"key": "k"}]}]}}]}' ;;
*"pod relay-a -o json") echo '{"metadata": {"deletionTimestamp": "2026-12-21T00:00:00Z"}}' ;;
*"get pod -n dra-voip-system"*) [ -e ` + evicted + ` ] || echo pod/node-a ;;
*"logs -n dra-voip-system pod/node-a --all-containers") echo "log of pod/node-a" ;;
*" logs "*) exit 1 ;;
*"relay relay-n"*) ;;
*"out-of-service-"*) case "$*" in *--request-timeout=*) exit 1 ;; esac; echo "kubectl hung" >>"$LAB_STATE/calls" ;;
*" delete --ignore-not-found "*)
  case "$*" in *--request-timeout=*--timeout=*) ;; *) echo "kubectl hung" >>"$LAB_STATE/calls"; exit ;; esac
  [ -n "${FAKE_BINDER_DELETES:-}" ] || exit 1
  for o in namespace serviceaccount clusterrole clusterrolebinding; do echo "deleted $o" >>"$LAB_STATE/calls"; echo "$o/f02-binder deleted"; done ;;
*) echo '{}' ;;
esac
`
	env, calls := labfake.Lab(t, kubectl)
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	stage := strings.TrimPrefix(env[2], "STAGE=")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(bin, "sleep"): "#!/bin/sh\n[ -z \"${FAKE_GROUP_TERM:-}\" ] || [ \"$1\" != 50 ] || { echo \"sleep 50\" >>" + calls + "; exec /bin/sleep 60; }\n",
		filepath.Join(bin, "sudo"): "#!/bin/sh\necho \"sudo $*\" >>" + calls + "\n" +
			`echo 'g3-heartbeat 2026-12-21T00:09:59Z voip-relay=1 rtpengine=2'
echo 'g3-heartbeat 2026-12-21T00:10:01Z voip-relay=1 rtpengine=2'
echo 'g3-heartbeat 2026-12-21T00:10:03Z voip-relay= rtpengine='
[ "$(grep -c "^sudo -n cat" ` + calls + `)" -lt 2 ] && relay= || relay=3
echo "g3-heartbeat $(date -u +%FT%T.%NZ) voip-relay=$relay rtpengine=4"
i=0
for rc in ${FAKE_PROBES-0 124 124 0 1}; do
  [ $i != 2 ] || printf '[ 9.1]\000 '
  printf 'g3-api 2026-12-21T00:00:0%dZ 10.78.0.10:6443 %d\r\n' $i "$rc"
  i=$((i + 1))
done
`,
		filepath.Join(bin, "ssh"): "#!/bin/sh\nshift $(($# - 1))\necho \"ssh $1\" >>" + calls + `
case $1 in "cat >/tmp/g3-api.sh") cat >"${FAKE_API_SH:-/dev/null}" ;; *) cat >/dev/null ;; esac
case $1 in
*"crictl inspect c0ffee") echo '{"status": {"logPath": "'"${FAKE_LOG_PATH-/var/log/pods/p_node-a_u1/node/0.log}"'"}}' ;;
"sudo test -e /proc/7/fd/3") [ -z "${FAKE_NOT_HELD:-}" ] ;;
*MainPID*) echo 7 ;;
*"sudo readlink /proc/7/fd/3") printf '2026-12-21T00:16:00Z\n/var/log/pods/p_node-a_u1/node/0.log (deleted)\n' ;;
"sudo journalctl -u containerd"*) echo 'level=info msg="received container exit event container_id:\"c0ffee\" id:\"c0ffee\" pid:7 exit_status:137 exited_at:{seconds:1797812100 nanos:5}"' ;;
*"crictl ps -q"*) printf '%s\n' "${FAKE_NODE_CONTAINERS-c0ffee}" ;;
*kubelet.conf) printf '%s\n' "${FAKE_API_SERVER-10.78.0.10:6443}" ;;
"sudo cat /proc/7/fd/3") printf %s '` + strings.ReplaceAll("\n"+strings.TrimSuffix(nodeCopy, "\n"), "\n", "\n2026-12-21T00:09:00.1Z stdout F ")[1:] + `
2026-12-21T00:15:01Z stderr P two 
2026-12-21T00:15:02Z stderr F parts
'
  [ -z "${FAKE_COPY_FAILS:-}" ] || { printf %s '2026-12-21T00:15:03Z stdout F dravoip-event {"se'; exit 1; } ;;
true) [ "$(grep -cxF "ssh $1" ` + calls + `)" -gt "${FAKE_SSH_FAILS:-0}" ] ;;
"sudo systemctl restart kubelet")
  [ -z "${FAKE_SSH_SIGNAL:-}" ] || [ "$PPID" -le 1 ] || kill -"$FAKE_SSH_SIGNAL" -"$PPID"
  [ "$(grep -cxF "ssh $1" ` + calls + `)" -gt "${FAKE_SSH_FAILS:-0}" ] && touch ` + restarted + ` ;;
esac
`,
		filepath.Join(stage, "bin", "g0run"): "#!/bin/sh\necho \"g0run $*\" >>" + calls + `
mkdir -p "$5/injections" && echo '[{"id": "cut-worker-a", "kind": "port-block", "observed": true, "eMax": "2026-12-21T00:10:00Z", "nftCounter": {"after": 1}},
  {"id": "cut-worker-a-off", "kind": "unblock", "observed": true, "eMin": "2026-12-21T00:20:00Z"},
  {"id": "cut-worker-a-in", "kind": "port-block", "observed": true, "eMax": "2026-12-21T00:10:00Z", "nftCounter": {"after": 1}},
  {"id": "cut-worker-a-in-off", "kind": "unblock", "observed": true, "eMin": "2026-12-21T00:20:00Z"}]' >"$5/injections/faults.json"
[ -z "${FAKE_FINISH_DIR:-}" ] || mkdir "$5/finish.txt"
[ -z "${FAKE_TOUCH_FAILS:-}" ] || ln -s missing/watch-whole "$5/watch-whole"
if [ -n "${FAKE_GROUP_TERM:-}${FAKE_G0RUN_WAITS:-}" ]; then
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
  echo "g0run exits" >>` + calls + `
fi
exit ${FAKE_G0RUN_RC:-0}
`,
	})
	out := t.TempDir()
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "f02lab.sh"), out)
	cmd.Env = append(append(os.Environ(), env...), extra...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// The driver inherits a signal the test ignores, as under nohup, and
	// would ignore it with any exit trap.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sigs)
	var b []byte
	var err error
	if slices.Contains(extra, "FAKE_OUTPUT_GONE=1") {
		r, w, perr := os.Pipe()
		if perr != nil {
			t.Fatal(perr)
		}
		_ = r.Close()
		cmd.Stdout, cmd.Stderr = w, w
		err = cmd.Run()
		_ = w.Close()
	} else {
		b, err = cmd.CombinedOutput()
	}
	t.Logf("%s", b)
	c, _ := os.ReadFile(calls)
	return out, string(c), err
}

// atCommand returns a BASH_ENV setting under which a lab driver, before
// each command for which the bash test cond holds, waits until g0run
// waits and then runs act.
func atCommand(t *testing.T, cond, act string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "at-command.sh")
	labfake.WriteFiles(t, map[string]string{f: `at_command() {
  [[ ` + cond + ` ]] || return 0
  local i
  for i in {1..100}; do
    grep -qx "g0run waits" "$LAB_STATE/calls" && break
    /bin/sleep 0.1
  done
  ` + act + `
}
set -o functrace
trap at_command DEBUG
`})
	return "BASH_ENV=" + f
}

// signalAtCut makes a lab driver send itself sig just before it sets cut
// to g0run's pid.
func signalAtCut(t *testing.T, sig string) string {
	return atCommand(t, `$BASH_COMMAND == 'cut=$!'`, "kill -"+sig+" $$")
}

// finishInSubshell makes a lab driver, as it starts to wait for worker-a's
// NotReady inside the cut, run finish in a subshell and then send itself
// TERM.
func finishInSubshell(t *testing.T) string {
	return atCommand(t, `-n ${cut:-} && -z ${subshell_ran:-} && $BASH_COMMAND == 'wait_for 120 '* && $BASHPID == "$$"`,
		"subshell_ran=1; (finish); kill -TERM $$")
}

const serialLog = "sudo -n cat -- /var/lib/libvirt/images/dravoip-lab/worker-a-serial.log"

// f02lab.sh freezes kubelet for the control, waits until worker-a's
// serial log lists a voip-relay, cuts worker-a with one g0run faults run,
// makes the probes and f02-target inside the cut, and leaves what the F02
// judge reads.
func TestF02LabCut(t *testing.T) {
	out, calls, err := runF02Lab(t, "F02_WINDOW=0")
	if err != nil {
		t.Fatalf("f02lab.sh: %v\ncalls:\n%s", err, calls)
	}
	want := []string{"ssh sudo systemd-run --unit=g3-heartbeat", "ssh sudo systemd-run --unit=g3-api bash /tmp/g3-api.sh 10.78.0.10:6443\n",
		"ssh sudo systemd-run --unit=g3-node-log --collect sh -c 'exec 3</var/log/pods/p_node-a_u1/node/0.log && exec sleep infinity'",
		"ssh sudo systemctl kill --signal STOP kubelet", "ssh sudo systemctl kill --signal CONT kubelet",
		serialLog, serialLog, "get node worker-a -o json",
		"voip-controller create -f -", "get -n voip-ns1 pod relay-a -o json", "voip-controller create -f -", "delete -n voip-ns1 relay relay-n",
		"--as=system:serviceaccount:f02-binder:f02-binder", "ssh sudo journalctl -u kubelet", "ssh sudo systemctl stop g3-heartbeat g3-api\n",
		serialLog}
	// g0run runs in the background, so its line may come after later ones.
	faults := regexp.MustCompile(`(?m)^g0run faults -plan ` + regexp.QuoteMeta(out) + `/plan.json -out ` + regexp.QuoteMeta(out) + ` -state \S+ -lock-fd 3$`)
	if !labfake.InOrder(calls, want) || strings.Count(calls, "g0run faults") != 1 || !faults.MatchString(calls) || strings.Contains(calls, endRelayA) {
		t.Errorf("f02lab.sh's calls are not %q in order with one g0run faults under the lab lock and no %q:\n%s", want, endRelayA, calls)
	}
	// The fake lists relay-a in the second read of the serial log.
	if before, _, _ := strings.Cut(calls, "g0run faults"); strings.Count(before, serialLog) != 2 {
		t.Errorf("f02lab.sh made the cut before a heartbeat listed relay-a:\n%s", calls)
	}
	if n := strings.Count(calls, "get -n voip-ns1 pod relay-n --ignore-not-found -o name --request-timeout=30s\n"); n != 1 {
		t.Errorf("f02lab.sh looked for relay-n's Pod %d times after deleting it, want 1", n)
	}
	plan, err := os.ReadFile(filepath.Join(out, "plan.json"))
	if err != nil || !labfake.InOrder(string(plan), []string{`"iifname \"lg-worker-a\""`, `"off": "600s"`, `"oifname \"lg-worker-a\""`, `"off": "600s"`}) {
		t.Errorf("plan.json = %s, %v; want both ways of lg-worker-a cut for 600 s", plan, err)
	}
	if _, err := F02(out); err != nil {
		t.Errorf("F02() of f02lab.sh's run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "watch-whole")); err != nil {
		t.Errorf("f02lab.sh with every watch running: %v; want watch-whole", err)
	}
	probes := "g3-api 2026-12-21T00:00:00Z 10.78.0.10:6443 0\ng3-api 2026-12-21T00:00:01Z 10.78.0.10:6443 124\n" +
		"g3-api 2026-12-21T00:00:02Z 10.78.0.10:6443 124\ng3-api 2026-12-21T00:00:03Z 10.78.0.10:6443 0\n" +
		"g3-api 2026-12-21T00:00:04Z 10.78.0.10:6443 1\n"
	if b, err := os.ReadFile(filepath.Join(out, "api.txt")); err != nil || string(b) != probes {
		t.Errorf("api.txt = %q, %v; want %q", b, err, probes)
	}
}

// steps.txt has the longest run of probes that did not connect, whatever
// their status and wherever it is, and says so when there was none or no
// probe at all.
func TestF02LabProbes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, probes, want string }{
		{name: "longest first", probes: "0 124 124 0 1", want: "API server unreachable in 2 probes, 2026-12-21T00:00:01Z to 2026-12-21T00:00:02Z"},
		{name: "longest last", probes: "0 124 0 1 124", want: "API server unreachable in 2 probes, 2026-12-21T00:00:03Z to 2026-12-21T00:00:04Z"},
		{name: "none connected", probes: "124 1 124", want: "API server unreachable in 3 probes, 2026-12-21T00:00:00Z to 2026-12-21T00:00:02Z"},
		{name: "all connected", probes: "0 0", want: "API server reachable in every probe"},
		{name: "no probes", want: "no API server probes in the serial log"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_PROBES="+tc.probes)
			if err != nil {
				t.Fatalf("f02lab.sh: %v\ncalls:\n%s", err, calls)
			}
			steps, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
			if !strings.Contains(string(steps), " "+tc.want+"\n") || strings.Count(string(steps), "API server") != 1 {
				t.Errorf("steps.txt =\n%s\nwant one line on the API server, ending %q", steps, tc.want)
			}
		})
	}
}

// What f02lab.sh sends worker-a reads the API server from a kubelet.conf
// and writes a probe's status to the console: 0 when it connected, 124
// when nothing answered, as in the cut, and another when it was refused.
func TestF02LabProbeScript(t *testing.T) {
	dir := t.TempDir()
	script, console, conf := filepath.Join(dir, "g3-api.sh"), filepath.Join(dir, "console"), filepath.Join(dir, "kubelet.conf")
	_, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_API_SH="+script)
	if err != nil {
		t.Fatalf("f02lab.sh: %v\ncalls:\n%s", err, calls)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	// With this backlog, and nothing accepted, the kernel completes the
	// first connect and drops the SYNs after it.
	raw, err := l.(*net.TCPListener).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var lerr error
	err = raw.Control(func(fd uintptr) { lerr = syscall.Listen(int(fd), 0) })
	if err := errors.Join(err, lerr); err != nil {
		t.Fatal(err)
	}
	server := l.Addr().String()

	labfake.WriteFiles(t, map[string]string{conf: "clusters:\n- cluster:\n    server: https://" + server + "\n  name: kubernetes\n"})
	read := regexp.MustCompile(`(?m)^ssh sudo (sed .*) /etc/kubernetes/kubelet\.conf$`).FindStringSubmatch(calls)
	if read == nil {
		t.Fatalf("f02lab.sh did not read kubelet.conf with sed, calls\n%s", calls)
	}
	if b, err := exec.Command("sh", "-c", read[1]+" "+conf).CombinedOutput(); err != nil || string(b) != server+"\n" {
		t.Errorf("%s printed %q, %v; want %s", read[1], b, err, server)
	}

	b, err := os.ReadFile(script)
	if err != nil || strings.Count(string(b), " >/dev/ttyS0") != 1 {
		t.Fatalf("the probe script = %q, %v; want one write to /dev/ttyS0", b, err)
	}
	labfake.WriteFiles(t, map[string]string{script: strings.Replace(string(b), " >/dev/ttyS0", " >>"+console, 1)})
	cmd := exec.Command("bash", script, server)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	wait := func(status string) {
		t.Helper()
		want := regexp.MustCompile(`(?m)^g3-api \d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d+Z ` + regexp.QuoteMeta(server) + " " + status + "$")
		var got []byte
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) { //nolint:forbidigo // poll interval
			if got, _ = os.ReadFile(console); want.Match(got) {
				return
			}
		}
		t.Fatalf("the console has\n%s\nwant a line %s", got, want)
	}
	wait("0")
	wait("124")
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	wait("1")
}

// f02lab.sh stops before the cut when kubelet's kubeconfig on worker-a
// names no API server to probe.
func TestF02LabNoAPIServer(t *testing.T) {
	out, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_API_SERVER=")
	steps, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
	if err == nil || !strings.Contains(string(steps), "no API server in worker-a's kubelet.conf") || strings.Contains(calls, "g0run faults") {
		t.Errorf("f02lab.sh without an API server: error %v, steps\n%s\ncalls\n%s\nwant an error naming it and no g0run faults", err, steps, calls)
	}
}

// In force-delete and out-of-service f02lab.sh cuts worker-a for 300 s,
// makes the variant's API step inside the cut, and probes once. It keeps
// dra-voip-node's log from its Pod, or from worker-a's copy once the
// out-of-service taint evicted it; F02's driver layer then holds as a
// declared limit.
func TestF02LabVariants(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ variant, step, nodeLog string }{
		{variant: "force-delete", step: "delete -n voip-ns1 pod relay-a --grace-period=0 --force", nodeLog: "log of pod/node-a\n"},
		{variant: "out-of-service", step: "taint node worker-a node.kubernetes.io/out-of-service=nodeshutdown:NoExecute", nodeLog: nodeCopy + "two parts\n"},
	} {
		t.Run(tc.variant, func(t *testing.T) {
			out, calls, err := runF02Lab(t, "F02_WINDOW=0", "F02_VARIANT="+tc.variant)
			if err != nil {
				t.Fatalf("f02lab.sh: %v\ncalls:\n%s", err, calls)
			}
			want := []string{"get node worker-a -o json", tc.step, "get -n voip-ns1 pod f02-probe -o json", "--as=system:serviceaccount:f02-binder:f02-binder"}
			if !labfake.InOrder(calls, want) || strings.Contains(calls, "f02-probe2 -o json") || strings.Contains(calls, endRelayA) {
				t.Errorf("f02lab.sh's calls are not %q in order with one probe and no %q:\n%s", want, endRelayA, calls)
			}
			plan, err := os.ReadFile(filepath.Join(out, "plan.json"))
			if err != nil || strings.Count(string(plan), `"off": "300s"`) != 2 {
				t.Errorf("plan.json = %s, %v; want both ways of lg-worker-a cut for 300 s", plan, err)
			}
			if b, err := os.ReadFile(filepath.Join(out, "variant")); err != nil || string(b) != tc.variant+"\n" {
				t.Errorf("variant = %q, %v; want %s", b, err, tc.variant)
			}
			if b, err := os.ReadFile(filepath.Join(out, "node-after.log")); err != nil || string(b) != tc.nodeLog {
				t.Errorf("node-after.log = %q, %v; want %q", b, err, tc.nodeLog)
			}
			for _, f := range []string{"serial-worker-a.log", "node-pods-watch.json", "node-stream.log"} {
				if b, err := os.ReadFile(filepath.Join(out, f)); err != nil || len(b) == 0 {
					t.Errorf("%s = %q, %v; want it written", f, b, err)
				}
			}
			if _, err := F02(out); err != nil {
				t.Errorf("F02() of f02lab.sh's run: %v", err)
			}
			const held = "c0ffee 2026-12-21T00:16:00Z /var/log/pods/p_node-a_u1/node/0.log (deleted)\n"
			if b, err := os.ReadFile(filepath.Join(out, "node-stream.txt")); err != nil || string(b) != held {
				t.Errorf("node-stream.txt = %q, %v; want %q", b, err, held)
			}
			if b, err := os.ReadFile(filepath.Join(out, "containerd-worker-a.log")); err != nil || !strings.Contains(string(b), "container exit event") {
				t.Errorf("containerd-worker-a.log = %q, %v; want the container's exit", b, err)
			}
			if tc.variant != "out-of-service" {
				return
			}
			c, err := readCut(out)
			if got := DriverLayer("f02-driver-layer", c); err != nil || got.Result != "holds" || len(got.Reasons) != 1 ||
				!strings.HasPrefix(string(got.Reasons[0]), "declared-limit/f02-driver-layer: dra-voip-node was evicted") {
				t.Errorf("DriverLayer() of f02lab.sh's run = %+v, %v; want it to hold as dra-voip-node was evicted", got, err)
			}
		})
	}
}

// A watch that ended early leaves no watch-whole, also after the exit
// trap stops the watches a second time.
func TestF02LabWatchEnded(t *testing.T) {
	out, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_WATCH_ENDS=1")
	if err != nil {
		t.Fatalf("f02lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if _, err := os.Stat(filepath.Join(out, "watch-whole")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("f02lab.sh with every watch ended: stat watch-whole = %v, want it missing", err)
	}
}

// f02lab.sh holds the log's file of the one dra-voip-node container on
// worker-a, and stops before the cut when it finds none or two, no file, or
// a file that worker-a does not hold open.
func TestF02LabNodeContainer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, env, want string }{
		{"none", "FAKE_NODE_CONTAINERS=", "not one dra-voip-node container on worker-a"},
		{"two", "FAKE_NODE_CONTAINERS=c0ffee\nbeef", "not one dra-voip-node container on worker-a"},
		{"no file", "FAKE_LOG_PATH=", "no log file of container c0ffee"},
		{"not held open", "FAKE_NOT_HELD=1", "worker-a does not hold /var/log/pods/p_node-a_u1/node/0.log open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, calls, err := runF02Lab(t, "F02_WINDOW=0", tc.env)
			steps, _ := os.ReadFile(filepath.Join(out, "steps.txt"))
			if err == nil || !strings.Contains(string(steps), tc.want) || strings.Contains(calls, "g0run faults") {
				t.Errorf("f02lab.sh with %q: error %v, steps\n%s\ncalls\n%s\nwant %q and no g0run faults", tc.env, err, steps, calls, tc.want)
			}
		})
	}
}

// node-stream.txt is written only when all of the log was read, and a run
// whose copy ends in the middle of an event is judged.
func TestF02LabCopyFails(t *testing.T) {
	out, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_COPY_FAILS=1")
	if err != nil {
		t.Fatalf("f02lab.sh: %v\ncalls:\n%s", err, calls)
	}
	if b, err := os.ReadFile(filepath.Join(out, "node-stream.log")); err != nil || !strings.HasSuffix(string(b), "parts\ndravoip-event {\"se") {
		t.Errorf("node-stream.log = %q, %v; want what was read, its last line without an end", b, err)
	}
	if _, err := F02(out); err != nil {
		t.Errorf("F02() of f02lab.sh's run: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "node-stream.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("node-stream.txt = %q, %v; want none", b, err)
	}
}

// A cut that g0run did not finish fails the run, kubelet goes on and the
// run's units on worker-a stop, the API probe too. In node-deleted kubelet
// restarts first, once ssh reaches worker-a, which registers the deleted
// Node worker-a again. A failed restart and an INT, TERM or HUP during it
// stop neither, nor does an API server that no longer answers.
func TestF02LabCutFailed(t *testing.T) {
	t.Parallel()
	stop := "ssh sudo systemctl stop g3-heartbeat g3-api; sudo systemctl stop g3-node-log\n"
	restarted := []string{"ssh true\n", "ssh true\n", "ssh sudo systemctl restart kubelet",
		"ssh sudo systemctl kill --signal CONT kubelet", "out-of-service-", "f02-binder.yaml", stop}
	for _, tc := range []struct {
		name, variant, signal string
		want                  []string
	}{
		{name: "cut", variant: "cut", want: []string{"ssh sudo systemctl kill --signal CONT kubelet", "out-of-service-", "f02-binder.yaml", stop}},
		{name: "node-deleted INT", variant: "node-deleted", signal: "INT", want: restarted},
		{name: "node-deleted TERM", variant: "node-deleted", signal: "TERM", want: restarted},
		{name: "node-deleted HUP", variant: "node-deleted", signal: "HUP", want: restarted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_G0RUN_RC=1", "F02_VARIANT="+tc.variant,
				"FAKE_SSH_FAILS=1", "FAKE_SSH_SIGNAL="+tc.signal)
			i := strings.LastIndex(calls, "g0run faults")
			if err == nil || i < 0 || !labfake.InOrder(calls[i:], tc.want) || strings.Contains(calls, "kubectl hung") {
				t.Errorf("f02lab.sh with g0run failing: error %v, calls\n%s\nwant an error, %q in order after g0run and no kubectl hung", err, calls, tc.want)
			}
		})
	}
}

// A run whose output no one reads any more, as after the reader of
// f02lab.sh | tee ended, still deletes every object of f02-binder.yaml,
// and keeps the cleanup's output in finish.txt.
func TestF02LabOutputGone(t *testing.T) {
	out, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_OUTPUT_GONE=1", "FAKE_BINDER_DELETES=1")
	b, _ := os.ReadFile(filepath.Join(out, "finish.txt"))
	if err == nil || !strings.Contains(calls, "deleted clusterrolebinding\n") || !strings.Contains(string(b), "clusterrolebinding/f02-binder deleted") {
		t.Errorf("f02lab.sh with its output gone: error %v, finish.txt\n%s\ncalls\n%s\nwant an error, every object deleted and named in finish.txt", err, b, calls)
	}
}

// A TERM to the run's process group, as the g3 runner sends, reaches
// g0run once, from finish, which waits for g0run before kubelet goes on.
func TestF02LabGroupTerm(t *testing.T) {
	t.Parallel()
	_, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_GROUP_TERM=1")
	want := []string{"g0run got a signal", "g0run exits", "ssh sudo systemctl kill --signal CONT kubelet"}
	if n := strings.Count(calls, "g0run got a signal"); err == nil || n != 1 || !labfake.InOrder(calls, want) {
		t.Errorf("f02lab.sh with a TERM to its group: error %v, g0run got %d signals, calls\n%s\nwant an error, one signal and %q in order", err, n, calls, want)
	}
}

// An INT, TERM or HUP that comes after g0run starts and before cut holds
// its pid still reaches g0run once, from finish.
func TestF02LabTermBeforeCut(t *testing.T) {
	t.Parallel()
	for _, sig := range []string{"INT", "TERM", "HUP"} {
		t.Run(sig, func(t *testing.T) {
			t.Parallel()
			_, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_G0RUN_WAITS=1", signalAtCut(t, sig))
			want := []string{"g0run got a signal", "g0run exits", "ssh sudo systemctl kill --signal CONT kubelet"}
			if n := strings.Count(calls, "g0run got a signal"); err == nil || n != 1 || !labfake.InOrder(calls, want) {
				t.Errorf("f02lab.sh with %s before cut is set: error %v, g0run got %d signals, calls\n%s\nwant an error, one signal and %q in order", sig, err, n, calls, want)
			}
		})
	}
}

// finish run by a subshell, as one forked as a signal came may, does
// nothing; g0run gets its one signal from the driver's own finish.
func TestF02LabSubshellFinish(t *testing.T) {
	t.Parallel()
	_, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_G0RUN_WAITS=1", finishInSubshell(t))
	want := []string{"g0run got a signal", "g0run exits", "ssh sudo systemctl kill --signal CONT kubelet"}
	if n := strings.Count(calls, "g0run got a signal"); err == nil || n != 1 || !labfake.InOrder(calls, want) {
		t.Errorf("f02lab.sh with finish run in a subshell: error %v, g0run got %d signals, calls\n%s\nwant an error, one signal and %q in order", err, n, calls, want)
	}
}

// finish goes on after a step that failed: finish.txt that does not
// open, or a watch-whole that touch cannot write.
func TestF02LabFinishFails(t *testing.T) {
	t.Parallel()
	for _, fake := range []string{"FAKE_FINISH_DIR=1", "FAKE_TOUCH_FAILS=1"} {
		t.Run(fake, func(t *testing.T) {
			t.Parallel()
			_, calls, err := runF02Lab(t, "F02_WINDOW=0", "FAKE_G0RUN_WAITS=1", signalAtCut(t, "TERM"), fake)
			want := []string{"g0run got a signal", "ssh sudo systemctl kill --signal CONT kubelet", "out-of-service-", "f02-binder.yaml",
				"sudo systemctl stop g3-node-log"}
			if err == nil || !labfake.InOrder(calls, want) {
				t.Errorf("f02lab.sh with %s: error %v, calls\n%s\nwant an error and %q in order", fake, err, calls, want)
			}
		})
	}
}

// In node-deleted f02lab.sh makes f02-target only after the cut, once a
// restart of kubelet brought Node worker-a back.
func TestF02LabNodeDeleted(t *testing.T) {
	out, calls, err := runF02Lab(t, "F02_WINDOW=0", "F02_VARIANT=node-deleted")
	if err != nil {
		t.Fatalf("f02lab.sh: %v\ncalls:\n%s", err, calls)
	}
	want := []string{"delete node worker-a", "get -n voip-ns1 pod f02-probe -o json", "ssh true", "ssh sudo systemctl restart kubelet",
		"get node worker-a -o json", "--as=system:serviceaccount:f02-binder:f02-binder"}
	if !labfake.InOrder(calls, want) || strings.Count(calls, "--as=system:serviceaccount:f02-binder:f02-binder") != 1 ||
		strings.Count(calls, "restart kubelet") != 1 {
		t.Errorf("f02lab.sh's calls are not %q in order with one f02-target and one restart:\n%s", want, calls)
	}
	m, err := marks(filepath.Join(out, "marks.tsv"))
	if err != nil || m["kubelet-restart"].Before(m["release"]) {
		t.Errorf("marks.tsv = %v, %v; want kubelet-restart after release", m, err)
	}
	if _, err := os.Stat(filepath.Join(out, "node-back.json")); err != nil {
		t.Errorf("f02lab.sh in node-deleted: %v; want node-back.json", err)
	}
}

// A node-deleted run that stops before it deletes Node worker-a neither
// restarts kubelet nor asks the API server for that Node.
func TestF02LabNodeNotDeleted(t *testing.T) {
	_, calls, err := runF02Lab(t, "F02_WINDOW=0", "F02_VARIANT=node-deleted", "FAKE_NODE_CONTAINERS=")
	if err == nil || strings.Contains(calls, "get node worker-a\n") || strings.Contains(calls, "restart kubelet") {
		t.Errorf("f02lab.sh in node-deleted stopping before the cut: error %v, calls\n%s\nwant an error, no get of Node worker-a and no kubelet restart", err, calls)
	}
}

// A TERM that comes as Node worker-a is deleted, before the run notes the
// delete's end, still has finish restart kubelet.
func TestF02LabTermAtNodeDelete(t *testing.T) {
	_, calls, err := runF02Lab(t, "F02_WINDOW=0", "F02_VARIANT=node-deleted", "FAKE_DELETE_TERM=1")
	want := []string{"delete node worker-a", "ssh true", "ssh sudo systemctl restart kubelet", "ssh sudo systemctl kill --signal CONT kubelet"}
	if err == nil || !labfake.InOrder(calls, want) || strings.Contains(calls, "f02-probe -o json") {
		t.Errorf("f02lab.sh with a TERM at the Node delete: error %v, calls\n%s\nwant an error, %q in order and no probe", err, calls, want)
	}
}

// endRelayA is the delete of relay-a's Pod that only claim makes, after
// the window.
const endRelayA = "delete -n voip-ns1 pod relay-a --wait=false"

// f02lab.sh runs F03's variants: in pod it deletes relay-a's Pod with
// force inside the cut, and in claim it deletes relay-a's claim there and
// its Pod after the window, and waits for relay-a's end.
func TestF03Lab(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		variant string
		want    []string
	}{
		{variant: "pod", want: []string{"get node worker-a -o json", "delete -n voip-ns1 pod relay-a --grace-period=0 --force", "get -n voip-ns1 pod f02-probe -o json"}},
		{variant: "claim", want: []string{"get node worker-a -o json", "delete -n voip-ns1 resourceclaim c1 --wait=false", "get -n voip-ns1 pod f02-probe -o json",
			"--as=system:serviceaccount:f02-binder:f02-binder", endRelayA, "get -n voip-ns1 pod relay-a --ignore-not-found -o name --request-timeout=30s\n", "get relayepochs -o json"}},
	} {
		t.Run(tc.variant, func(t *testing.T) {
			out, calls, err := runF02Lab(t, "F02_WINDOW=0", "F02_VARIANT="+tc.variant)
			if err != nil {
				t.Fatalf("f02lab.sh: %v\ncalls:\n%s", err, calls)
			}
			if !labfake.InOrder(calls, tc.want) || strings.Contains(calls, endRelayA) != (tc.variant == "claim") {
				t.Errorf("f02lab.sh's calls are not %q in order, with %q only in claim:\n%s", tc.want, endRelayA, calls)
			}
			if _, err := F03(out); err != nil {
				t.Errorf("F03() of f02lab.sh's run: %v", err)
			}
		})
	}
}

// f02lab.sh collects the evidence also when relay-a's end does not come.
// The waits for it run in subshells, where each sleep passes 100 s.
func TestF03LabNoEnd(t *testing.T) {
	env := filepath.Join(t.TempDir(), "sleep.sh")
	labfake.WriteFiles(t, map[string]string{env: "sleep() { ((!BASH_SUBSHELL)) || SECONDS=$((SECONDS + 100)); }\n"})
	out, calls, err := runF02Lab(t, "F02_WINDOW=0", "F02_VARIANT=claim", "FAKE_NO_END=1", "BASH_ENV="+env)
	if err != nil {
		t.Fatalf("f02lab.sh: %v\ncalls:\n%s", err, calls)
	}
	steps, err := os.ReadFile(filepath.Join(out, "steps.txt"))
	if err != nil || !strings.Contains(string(steps), "no relay-a's end on record within 660 s") {
		t.Errorf("steps.txt = %s, %v; want the wait that ran out", steps, err)
	}
	if _, err := F03(out); err != nil {
		t.Errorf("F03() of f02lab.sh's run: %v", err)
	}
}

func TestF02LabUnknownVariant(t *testing.T) {
	_, calls, err := runF02Lab(t, "F02_VARIANT=cut-off")
	if err == nil || calls != "" {
		t.Errorf("f02lab.sh with F02_VARIANT=cut-off: error %v, calls %q; want an error and no call", err, calls)
	}
}
