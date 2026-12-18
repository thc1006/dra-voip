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
  *"nft delete table"*) exit "${FAKE_NFT_DELETE:-0}" ;;
  *"nft list table inet f02cut")
    for c in cut-output cut-input cut-output cut-input; do
      echo "		ip daddr 172.18.0.2 tcp dport 6443 counter packets 7 bytes 420 drop comment \"$c\""
    done ;;
esac
`,
		filepath.Join(bin, "kubectl"): "#!/bin/sh\necho \"kubectl $*\" >>" + calls + `
case "$*" in
  *"pod relay-b -o json") echo '{"metadata":{"namespace":"voip-ns1"},"spec":{"volumes":[{"name":"kube-api-access-x"}],
    "initContainers":[{"name":"init","volumeMounts":[{"name":"kube-api-access-x"}]}],"containers":[{"name":"relay","volumeMounts":[{"name":"kube-api-access-x"}]}]}}' ;;
  *"create -f -") cat >>` + filepath.Join(dir, "created") + ` ;;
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

func TestF02Restore(t *testing.T) {
	calls, ok := driverShell(t, "f02_restore", "")
	want := []string{"kubelet CONT", "kubectl taint node c-worker node.kubernetes.io/out-of-service-",
		"kubectl delete --ignore-not-found -f ./test/e2e/g3/f02-binder.yaml"}
	if !ok || !labfake.InOrder(calls, want) {
		t.Errorf("f02_restore ok %t, calls\n%s\nwant in order %q", ok, calls, want)
	}
}

// The API server mounts its own token: a copied one is refused.
func TestF02PodDropsToken(t *testing.T) {
	calls, ok := driverShell(t, `f02_pod f02-probe | kubectl create -f -; cat "$out/created" >>"$out/calls"`, "")
	if !ok || !strings.Contains(calls, `"name": "f02-probe"`) || strings.Contains(calls, "kube-api-access") {
		t.Errorf("f02_pod ok %t, calls and Pod\n%s\nwant no kube-api-access volume or mount", ok, calls)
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

func TestF02Target(t *testing.T) {
	calls, ok := driverShell(t, `echo '{"status":{"allocation":{"devices":{"results":[{"device":"b1"}]}}}}' >"$out/claim-before.json"; f02_target`, "")
	want := []string{"kubectl --as=system:serviceaccount:dra-voip-system:voip-controller create -f -",
		`kubectl patch -n voip-ns1 resourceclaim c1 --as=system:serviceaccount:f02-binder:f02-binder --subresource=status --type=merge -p {"status":{"allocation":{"devices":{"results":[{"device":"b1"}]}}}}`}
	if !ok || !labfake.InOrder(calls, want) {
		t.Errorf("f02_target ok %t, calls\n%s\nwant in order %q", ok, calls, want)
	}
}
