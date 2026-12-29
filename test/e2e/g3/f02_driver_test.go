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
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// driverShell runs script in bash after sourcing the F02 driver files,
// with fakes of podman and kubectl that log their arguments, and returns
// the log and whether the script succeeded. modules is the host's module
// list.
func driverShell(t *testing.T, script, modules string) (string, bool) {
	t.Helper()
	dir, bin := t.TempDir(), t.TempDir()
	calls := filepath.Join(dir, "calls")
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(bin, "podman"): "#!/bin/sh\necho \"podman $*\" >>" + calls + `
case "$*" in
  *GlobalIPv6Address*) echo fc00:f853::2 ;;
  inspect*) echo 172.18.0.2 ;;
  *"nft -f -") cat >>` + calls + ` ;;
  *"nft delete table"*) echo "deleted $(date -u +%FT%T.%NZ)" >>` + calls + ` ; exit "${FAKE_NFT_DELETE:-0}" ;;
  *"nft list table inet f02cut")
    for c in cut-output cut-input cut-output cut-input; do
      echo "		ip daddr 172.18.0.2 tcp dport 6443 counter packets 7 bytes 420 drop comment \"$c\""
    done ;;
esac
`,
		filepath.Join(bin, "kubectl"): "#!/bin/sh\necho \"kubectl $*\" >>" + calls + `
case "$*" in
  "get pods -n dra-voip-system -l"*) [ -e ` + filepath.Join(dir, "gone") + ` ] || echo pod/dra-voip-node-x ;;
  "logs -f "*) trap 'echo stream killed >>` + calls + `; exit' TERM; echo streamed; [ -z "${FAKE_STREAM_HOLD:-}" ] || { sleep 5 & wait; } ;;
  "logs "*) echo from-pod ;;
  *"pod relay-b -o json") echo '{"metadata":{"namespace":"voip-ns1"},"spec":{"volumes":[{"name":"kube-api-access-x"}],
    "initContainers":[{"name":"init","volumeMounts":[{"name":"kube-api-access-x"}]}],"containers":[{"name":"relay","volumeMounts":[{"name":"kube-api-access-x"}]}]}}' ;;
  *"create -f -") cat >>` + filepath.Join(dir, "created") + ` ;;
  *"get -n voip-ns1 pod relay-n --ignore-not-found -o name"*)
    case $(grep -c "pod relay-n --ignore-not-found" ` + calls + `) in
      1) echo pod/relay-n ;;
      2) echo "Error from server (InternalError): etcdserver: request timed out" >&2; exit 1 ;;
    esac ;;
  *"get -n voip-ns1 pod relay-a"*) [ -z "${FAKE_RELAY_A_ERR:-}" ] || exit 1 ;;
  *"get relayepochs -o json") echo '{"items":[{"spec":{"claimUID":"u1"},"status":{"node":{"endReason":"Stopped"}}}]}' ;;
  *"out-of-service- "*)
    case ${FAKE_TAINT:-} in
      absent) echo 'error: taint "node.kubernetes.io/out-of-service:" not found' >&2; exit 1 ;;
      err) echo "error: context deadline exceeded" >&2; exit 1 ;;
    esac ;;
  *"f02-binder.yaml") [ -z "${FAKE_BINDER_ERR:-}" ] || exit 1 ;;
  *"get resourceslices -o json")
    if [ -n "${FAKE_UNTAINTED:-}" ]; then echo '{"items":[{"spec":{"devices":[{"name":"b1"}]}}]}'; exit; fi
    echo '{"items":[{"spec":{"devices":[{"name":"b1","taints":[{"key":"dra.voip/state"}]}]}}]}' ;;
esac
`,
		filepath.Join(dir, "modules"): modules,
	})
	cmd := exec.Command("bash", "-c", `set -o errexit -o nounset -o pipefail
root=. out=$1 runtime=podman name=c worker=c-worker worker2=c-worker2 ns=voip-ns1 kubectl=(kubectl)
fail() { echo "fail $*" >>"$out/calls"; exit 1; }
step() { :; }
mark() { echo "mark $1" >>"$out/calls"; }
wait_for() { "${@:3}" >/dev/null; }
claim() { echo '{"metadata":{"name":"c1"},"status":{"allocation":{"devices":{"results":[{"device":"b1"}]}}}}'; }
add_relay() { echo "add_relay $*" >>"$out/calls"; }
kubelet_signal() { echo "kubelet $1" >>"$out/calls"; }
. test/e2e/g3/f02lib.sh
. test/e2e/g3/f02kind.sh
`+script, "f02", dir)
	cmd.Dir = "../../.."
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "F02_MODULES="+filepath.Join(dir, "modules"))
	out, err := cmd.CombinedOutput()
	b, _ := os.ReadFile(calls)
	t.Logf("%s", out)
	return string(b), err == nil
}

func TestF02Control(t *testing.T) {
	calls, ok := driverShell(t, "f02_control", "")
	want := []string{"kubelet STOP", "mark stop", "kubectl --as=system:serviceaccount:dra-voip-system:voip-controller create -f -",
		"kubectl delete -n voip-ns1 pod f02-control --wait=false", "kubelet CONT", "mark thaw"}
	if !ok || !labfake.InOrder(calls, want) {
		t.Errorf("f02_control ok %t, calls\n%s\nwant in order %q", ok, calls, want)
	}
}

func TestF02Relays(t *testing.T) {
	calls, ok := driverShell(t, "f02_relays", "")
	want := []string{"kubectl patch -n dra-voip-system deployment voip-controller", "kubectl rollout status", "add_relay voip-ns1 relay-b c-worker2", "kubelet STOP", "kubelet CONT", "add_relay voip-ns1 relay-a c-worker",
		"kubectl get resourceslices -o json"}
	if !ok || !labfake.InOrder(calls, want) {
		t.Errorf("f02_relays ok %t, calls\n%s\nwant in order %q", ok, calls, want)
	}
}

// The cut must not begin while relay-a's block is published untainted.
func TestF02RelaysWaitForTaint(t *testing.T) {
	if calls, ok := driverShell(t, "FAKE_UNTAINTED=1 f02_relays", ""); ok {
		t.Errorf("f02_relays with relay-a's block untainted succeeded, calls\n%s", calls)
	}
}

// The cut waits for a heartbeat of this run that lists a voip-relay, and
// the claim variant's end for one that has the PIDs, also when none runs.
func TestF02Listed(t *testing.T) {
	for _, tt := range []struct {
		log     string
		ok, any bool
	}{
		{log: "g3-heartbeat 2026-12-18T10:00:02.5Z voip-relay=41 rtpengine=", ok: true, any: true},
		{log: "g3-heartbeat 2026-12-18T10:00:02.5Z voip-relay= rtpengine=9", any: true},
		{log: "g3-heartbeat 2026-12-18T10:00:02.5Z voip-relay=error rtpengine=9"},
		{log: "g3-heartbeat 2026-12-18T09:59:58.5Z voip-relay=41 rtpengine=9"},
	} {
		if _, ok := driverShell(t, `serial_log() { echo "`+tt.log+`"; }; f02_listed 2026-12-18T10:00:00.1Z '=[0-9,]*$'`, ""); ok != tt.any {
			t.Errorf("f02_listed of any PIDs with %q is %t, want %t", tt.log, ok, tt.any)
		}
		if _, ok := driverShell(t, `serial_log() { echo "`+tt.log+`"; }; f02_listed 2026-12-18T10:00:00.1Z`, ""); ok != tt.ok {
			t.Errorf("f02_listed with %q is %t, want %t", tt.log, ok, tt.ok)
		}
	}
	b, err := os.ReadFile("f02.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !labfake.InOrder(string(b), []string{"\nf02_relays\n", " f02_listed \"$since\"\n", "\nf02_cut_on\n"}) {
		t.Error("f02.sh does not wait for f02_listed before the cut")
	}
	lab, err := os.ReadFile("f02lab.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !labfake.InOrder(string(lab), []string{"\nf02_relays\n", " f02_listed \"$since\"\n", "\nf02_faults "}) {
		t.Error("f02lab.sh does not wait for f02_listed before the cut")
	}
	if !labfake.InOrder(string(lab), []string{" f02_ended) || true\n", " f02_listed \"$since\" '=[0-9,]*$') || true\n", "\nf02_collect\n"}) {
		t.Error("f02lab.sh does not wait for a heartbeat after relay-a's end, or stops without one")
	}
	if !labfake.InOrder(string(b), []string{" f02_ended) || true\n", " f02_listed \"$since\" '=[0-9,]*$') || true\n", "\nkill \"$beat\"", "\nf02_collect\n"}) {
		t.Error("f02.sh does not wait for a heartbeat after relay-a's end, or stops without one")
	}
}

// The drivers' heartbeats list no PID when none runs, and say error when
// they could not look.
func TestF02HeartbeatPIDs(t *testing.T) {
	bin := t.TempDir()
	labfake.WriteFiles(t, map[string]string{
		filepath.Join(bin, "podman"): "#!/bin/sh\n[ -z \"${FAKE_EXEC:-}\" ] || exit \"$FAKE_EXEC\"\nshift 2\nexec \"$@\"\n",
		filepath.Join(bin, "pgrep"):  "#!/bin/sh\nprintf %s \"$FAKE_PIDS\"\nexit \"$FAKE_PGREP\"\n",
	})
	line := regexp.MustCompile(`(?m)^pids\(\) \{.*\}$`)
	for _, tt := range []struct{ script, env, want string }{
		{"f02.sh", "FAKE_PIDS=41,42 FAKE_PGREP=0", "41,42"},
		{"f02.sh", "FAKE_PIDS= FAKE_PGREP=1", ""},
		{"f02.sh", "FAKE_PIDS= FAKE_PGREP=3", "error"},
		{"f02.sh", "FAKE_EXEC=1", "error"},
		{"f02lab.sh", "FAKE_PIDS=41,42 FAKE_PGREP=0", "41,42"},
		{"f02lab.sh", "FAKE_PIDS= FAKE_PGREP=1", ""},
		{"f02lab.sh", "FAKE_PIDS= FAKE_PGREP=3", "error"},
	} {
		b, err := os.ReadFile(tt.script)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", line.FindString(string(b))+"\necho \"$(pids voip-relay)\"")
		cmd.Env = append(append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "runtime=podman", "worker=c-worker"), strings.Fields(tt.env)...)
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != tt.want+"\n" {
			t.Errorf("%s: pids with %s = %q, %v; want %q", tt.script, tt.env, out, err, tt.want)
		}
	}
}

func TestF02Restore(t *testing.T) {
	calls, ok := driverShell(t, "f02_restore", "")
	want := []string{"kubelet CONT", "kubectl taint node c-worker node.kubernetes.io/out-of-service- --request-timeout=30s",
		"kubectl delete --ignore-not-found --request-timeout=30s --timeout=60s -f ./test/e2e/g3/f02-binder.yaml"}
	if !ok || !labfake.InOrder(calls, want) {
		t.Errorf("f02_restore ok %t, calls\n%s\nwant in order %q", ok, calls, want)
	}
}

// f02_restore names in one step what it left on the cluster, and shows
// the taint's error unless the taint was not there.
func TestF02RestoreLeft(t *testing.T) {
	for _, tc := range []struct{ env, left string }{
		{env: "FAKE_TAINT=absent"},
		{env: "FAKE_TAINT=err", left: "the out-of-service taint on c-worker"},
		{env: "FAKE_BINDER_ERR=1", left: "f02-binder"},
		{env: "FAKE_TAINT=err FAKE_BINDER_ERR=1", left: "the out-of-service taint on c-worker, f02-binder"},
	} {
		calls, ok := driverShell(t, `step() { echo "step $*" >>"$out/calls"; }
`+tc.env+` f02_restore 2>>"$out/calls"`, "")
		want := ""
		if tc.left != "" {
			want = "step left on the cluster: " + tc.left + "\n"
		}
		shown := strings.Contains(calls, "context deadline exceeded")
		if !ok || strings.Count(calls, "step ") != strings.Count(want, "step ") || !strings.Contains(calls, want) ||
			strings.Contains(calls, "not found") || shown != strings.Contains(tc.env, "FAKE_TAINT=err") {
			t.Errorf("%s f02_restore: ok %t, calls\n%s\nwant only the step %q, and the taint's error only when it is not \"not found\"", tc.env, ok, calls, want)
		}
	}
}

// The API server mounts its own token: a copied one is refused.
func TestF02PodDropsToken(t *testing.T) {
	calls, ok := driverShell(t, `f02_pod f02-probe | kubectl create -f -; cat "$out/created" >>"$out/calls"`, "")
	if !ok || !strings.Contains(calls, `"name": "f02-probe"`) || strings.Contains(calls, "kube-api-access") {
		t.Errorf("f02_pod ok %t, calls and Pod\n%s\nwant no kube-api-access volume or mount", ok, calls)
	}
}

func TestF02KindCut(t *testing.T) {
	for _, tt := range []struct {
		name, hosts, modules, env string
		ok                        bool
		want                      []string
	}{
		{name: "cut and released", hosts: "$(hostname)", modules: "nf_tables 1 0\n", ok: true, want: []string{
			"podman exec -i c-worker nft -f -",
			"add rule inet f02cut out ip daddr 172.18.0.2 tcp dport 6443 counter drop",
			"add rule inet f02cut pods ip daddr 172.18.0.2 tcp dport 6443 counter drop",
			"add rule inet f02cut pods ip saddr 172.18.0.2 tcp sport 6443 counter drop",
			"add rule inet f02cut in ip6 saddr fc00:f853::2 tcp sport 6443 counter drop",
			"add rule inet f02cut pods ip6 saddr fc00:f853::2 tcp sport 6443 counter drop",
			"podman exec c-worker nft delete table inet f02cut"}},
		{name: "table not deleted", hosts: "$(hostname)", modules: "nf_tables 1 0\n", env: "FAKE_NFT_DELETE=1", want: []string{
			"podman exec c-worker nft delete table inet f02cut", "fail table inet f02cut is still in c-worker"}},
		{name: "another host", hosts: "other-host", modules: "nf_tables 1 0\n", want: []string{"fail host"}},
		{name: "module not loaded", hosts: "$(hostname)", modules: "ip_tables 1 0\n", want: []string{"fail module not loaded: nf_tables"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls, ok := driverShell(t, `export `+tt.env+` F02_CUT_HOSTS="`+tt.hosts+`"
f02_cut_host
f02_cut_modules
f02_cut_on
f02_cut_off`, tt.modules)
			if ok != tt.ok || !labfake.InOrder(calls, tt.want) || !tt.ok && tt.env == "" && strings.Contains(calls, "nft") {
				t.Errorf("ok %t, calls\n%s\nwant ok %t and in order %q", ok, calls, tt.ok, tt.want)
			}
		})
	}
}

// The cut's records are the faults run's, which the F02 judge reads.
func TestF02KindCutRecord(t *testing.T) {
	dir := t.TempDir()
	calls, ok := driverShell(t, `F02_CUT_HOSTS="$(hostname)" f02_cut_host; f02_cut_modules; f02_cut_on; f02_cut_off; cp "$out/injections/faults.json" `+dir, "nf_tables 1 0\n")
	if !ok {
		t.Fatal("the cut failed")
	}
	_, d, _ := strings.Cut(calls, "deleted ")
	d, _, _ = strings.Cut(d, "\n")
	deleted, err := time.Parse(time.RFC3339Nano, d)
	if err != nil {
		t.Fatalf("no time of the table's delete in calls\n%s", calls)
	}
	var ins []runjson.Injection
	if err := readJSON(filepath.Join(dir, "faults.json"), &ins); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, in := range ins {
		if in.Kind == "unblock" && in.EMin != nil && in.EMin.After(deleted) {
			t.Errorf("%s: eMin %s is after the table's delete at %s", in.ID, in.EMin, deleted)
		}
		if in.Observed && (in.Kind == "unblock" && in.EMin != nil || in.Kind == "port-block" && in.EMax != nil && in.NFTCounter != nil && in.NFTCounter.After == 14) {
			ids = append(ids, string(in.ID))
		}
	}
	if want := "cut-input cut-input-off cut-output cut-output-off"; strings.Join(ids, " ") != want {
		b, _ := json.Marshal(ins)
		t.Errorf("faults.json = %s; want %s, each drop counting both families' 7", b, want)
	}
}

func TestF02NodeLog(t *testing.T) {
	for _, tt := range []struct {
		name, before, after, stop, want string
		ok                              bool
	}{
		{name: "Pod there at the end", want: "from-pod", ok: true},
		{name: "Pod gone at the end", after: `touch "$out/gone"`, want: "streamed", ok: true},
		{name: "no Pod at the start", before: `touch "$out/gone"`, want: "fail no dra-voip-node Pod on c-worker"},
		{
			name:   "stream still running",
			before: `export FAKE_STREAM_HOLD=1`,
			stop:   `[[ -z $node_log ]]; grep -qx "stream killed" "$out/calls"; f02_node_log_stop; [[ -z $node_log ]]; echo stopped >>"$out/calls"`,
			want:   "stopped", ok: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls, ok := driverShell(t, tt.before+`
f02_node_log
for _ in {1..1000}; do
  [ -s "$out/node-stream.log" ] && grep -q -- --watch "$out/calls" && break
  sleep 0.01
done
`+tt.after+`
f02_node_after
cat "$out/node-after.log" >>"$out/calls"
`+tt.stop, "")
			if ok != tt.ok || !strings.HasSuffix(strings.TrimSpace(calls), tt.want) {
				t.Errorf("ok %t, calls\n%s\nwant ok %t, ending in %q", ok, calls, tt.ok, tt.want)
			}
			if watch := "kubectl get pods -n dra-voip-system --field-selector spec.nodeName=c-worker --watch"; tt.ok && !strings.Contains(calls, watch) {
				t.Errorf("calls\n%s\nwant %q", calls, watch)
			}
		})
	}
	b, err := os.ReadFile("f02.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\nf02_node_log\n") {
		t.Error("f02.sh does not call f02_node_log")
	}
}

func TestF02Step(t *testing.T) {
	for _, tt := range []struct{ variant, want string }{
		{"force-delete", "kubectl delete -n voip-ns1 pod relay-a --grace-period=0 --force"},
		{"pod", "kubectl delete -n voip-ns1 pod relay-a --grace-period=0 --force"},
		{"claim", "kubectl patch -n voip-ns1 resourceclaim c1 --type=merge -p {\"metadata\": {\"finalizers\": null}}"},
		{"node-deleted", "kubectl delete node c-worker"},
		{"out-of-service", "kubectl taint node c-worker node.kubernetes.io/out-of-service=nodeshutdown:NoExecute"},
		{"cut", ""},
	} {
		t.Run(tt.variant, func(t *testing.T) {
			calls, ok := driverShell(t, `claim >"$out/claim-before.json"; f02_step `+tt.variant, "")
			if !ok || !labfake.InOrder(calls, []string{tt.want, "mark variant-step"}) || tt.variant == "cut" && strings.Contains(calls, "kubectl") {
				t.Errorf("f02_step %s ok %t, calls\n%s\nwant %q", tt.variant, ok, calls, tt.want)
			}
		})
	}
}

// f02_unprobe deletes relay-n's Pod too, since a deleted Relay leaves its
// Pod, and waits until that Pod is gone (the fake has it for one look,
// then fails one), not only until a look fails.
func TestF02Unprobe(t *testing.T) {
	t.Parallel()
	calls, ok := driverShell(t, `f02_unprobe`, "")
	look := "kubectl get -n voip-ns1 pod relay-n --ignore-not-found -o name --request-timeout=30s\n"
	want := []string{"kubectl delete -n voip-ns1 relay relay-n --ignore-not-found --wait=false",
		"kubectl delete -n voip-ns1 pod relay-n f02-probe f02-probe2 --ignore-not-found --wait=false", look}
	if n := strings.Count(calls, look); !ok || n != 3 || !labfake.InOrder(calls, want) {
		t.Errorf("f02_unprobe ok %t, %d looks, calls\n%s\nwant in order %q and three looks", ok, n, calls, want)
	}
}

// f02_ended does not take a failed lookup of relay-a's Pod for its end.
func TestF02EndedLookupFails(t *testing.T) {
	if calls, ok := driverShell(t, `export FAKE_RELAY_A_ERR=1; echo '{"metadata":{"uid":"u1"}}' >"$out/claim-before.json"; f02_ended`, ""); ok {
		t.Errorf("f02_ended with relay-a's lookup failing succeeded, calls\n%s", calls)
	}
}

func TestF02Target(t *testing.T) {
	calls, ok := driverShell(t, `echo '{"status":{"allocation":{"devices":{"results":[{"device":"b1"}]}}}}' >"$out/claim-before.json"; f02_target`, "")
	want := []string{"kubectl --as=system:serviceaccount:dra-voip-system:voip-controller create -f -",
		`kubectl patch -n voip-ns1 resourceclaim c1 --as=system:serviceaccount:f02-binder:f02-binder --subresource=status --type=merge -p {"status":{"allocation":{"devices":{"results":[{"device":"b1"}]}}}}`}
	if !ok || !labfake.InOrder(calls, want) {
		t.Errorf("f02_target ok %t, calls\n%s\nwant in order %q", ok, calls, want)
	}
}

// f02.sh refuses an unknown variant and a host not named in
// F02_CUT_HOSTS before it makes a cluster.
func TestF02Refuses(t *testing.T) {
	for _, env := range [][]string{{"F02_VARIANT=cutt", "F02_CUT_HOSTS=any"}, {"F02_CUT_HOSTS=other-host"}} {
		bin := t.TempDir()
		calls := filepath.Join(t.TempDir(), "calls")
		labfake.WriteFiles(t, map[string]string{
			filepath.Join(bin, "kind"):    "#!/bin/sh\necho \"kind $*\" >>" + calls + "\n",
			filepath.Join(bin, "podman"):  "#!/bin/sh\necho \"podman $*\" >>" + calls + "\n",
			filepath.Join(bin, "kubectl"): "#!/bin/sh\necho \"kubectl $*\" >>" + calls + "\n",
		})
		cmd := exec.Command("test/e2e/g3/f02.sh", t.TempDir())
		cmd.Dir = "../../.."
		cmd.Env = append(append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH")), env...)
		out, err := cmd.CombinedOutput()
		b, _ := os.ReadFile(calls)
		if err == nil || len(b) > 0 {
			t.Errorf("f02.sh with %q = %v, calls %q, output %s; want a refusal before any call", env, err, b, out)
		}
	}
}
