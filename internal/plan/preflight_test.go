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

package plan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

var controlPlane = map[string]string{"node-role.kubernetes.io/control-plane": ""}

func node(name string, labels map[string]string) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
}

// fakeNodes answers node-facts with the JSON of each node's facts.
func fakeNodes(t *testing.T, probe []byte, facts map[string]any) Exec {
	return func(_ context.Context, n string, stdin io.Reader, argv ...string) ([]byte, error) {
		want := []string{"sh", "-c", probeScript, "sh", "node-facts"}
		if !slices.Equal(argv[:min(len(argv), 5)], want) {
			t.Errorf("node %s ran %q, want %q", n, argv, want)
		}
		if got, _ := io.ReadAll(stdin); !bytes.Equal(got, probe) {
			t.Errorf("node %s got %q on stdin, want the probe", n, got)
		}
		switch f := facts[n].(type) {
		case error:
			return nil, f
		case string:
			return []byte(f), nil
		default:
			return json.Marshal(f)
		}
	}
}

func lines(t *testing.T, r Report) []string {
	t.Helper()
	var b strings.Builder
	if err := r.Write(&b); err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
}

var goodHost = HostFacts{NetNSMode: "ioctl", PodSecurity: "baseline", PortRange: "32768\t60999", UnprivilegedPortStart: "1024",
	UDP: sockdiag.Dump{Complete: true}, TCP: sockdiag.Dump{Complete: true}, KubeletVerbosity: "4",
	Containerd: ContainerdConfig{EnableCDI: true, CDISpecDirs: []string{"/etc/cdi", files.CDIDir}, SystemdCgroup: true}}

// apiserver is a kube-apiserver Pod with args.
func apiserver(name string, args ...string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kube-system", Labels: map[string]string{"component": "kube-apiserver"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Command: append([]string{"kube-apiserver"}, args...)}}}}
}

type fakeRecords struct {
	items []v1alpha1.EndpointOwnership
	err   error
}

func (f fakeRecords) List(context.Context, metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error) {
	return &v1alpha1.EndpointOwnershipList{Items: f.items}, f.err
}

// only returns the lines of the items named.
func only(lines []string, items ...string) []string {
	return slices.DeleteFunc(lines, func(l string) bool {
		return !slices.Contains(items, strings.Fields(l)[1])
	})
}

func TestPreflightHostItems(t *testing.T) {
	bad := HostFacts{NetNSMode: "proc", Errs: map[string]string{"state-dir": "/var/lib/dra-voip has mode 0755, not 0700",
		"peer-pidfd": "proc: SO_PEERPIDFD: protocol not available", "vmgenid": "a VM with no device bound to the vmgenid driver"}}
	bad.PortRange, bad.UnprivilegedPortStart, bad.UDP, bad.TCP = goodHost.PortRange, "1024", goodHost.UDP, goodHost.TCP
	bad.Containerd, bad.KubeletVerbosity = goodHost.Containerd, "4"
	kc := fake.NewClientset(node("a", nil), node("b", nil), apiserver("kube-apiserver-a"))
	probe := []byte("probe binary")
	r, err := Preflight(t.Context(), kc, fakeRecords{}, fakeNodes(t, probe, map[string]any{"a": goodHost, "b": bad}), probe, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"ok   state-dir a", "ok   peer-pidfd a", "ok   netns-ioctl a", "ok   vmgenid a",
		"FAIL state-dir b: /var/lib/dra-voip has mode 0755, not 0700",
		"FAIL peer-pidfd b: proc: SO_PEERPIDFD: protocol not available",
		`warn netns-ioctl b: mode "proc": callers' network namespaces are read from /proc`,
		"warn vmgenid b: a VM with no device bound to the vmgenid driver",
	}
	if got := only(lines(t, r), "state-dir", "peer-pidfd", "netns-ioctl", "vmgenid"); !slices.Equal(got, want) {
		t.Errorf("report:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if r.OK() {
		t.Error("OK with failed items")
	}
	if slices.ContainsFunc(r, func(x Result) bool { return x.Subject == "a" && x.Err != nil && !x.Warning }) {
		t.Errorf("node a failed: %v", r)
	}
	if !slices.DeleteFunc(r, func(x Result) bool { return x.Err != nil && !x.Warning }).OK() {
		t.Error("not OK with only passes and warnings")
	}
}

func TestPreflightNodeFactsFail(t *testing.T) {
	kc := fake.NewClientset(node("a", nil), node("b", nil), node("c", controlPlane))
	facts := map[string]any{"a": errors.New("podman a: exit status 125"), "b": `{"NetNSMode":"ioctl","extra":1}`, "c": goodHost}
	r, err := Preflight(t.Context(), kc, fakeRecords{}, fakeNodes(t, nil, facts), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := lines(t, r)[1:]
	if got[0] != "FAIL node-facts a: podman a: exit status 125" || !strings.HasPrefix(got[1], "FAIL node-facts b: node-facts: json: unknown field") ||
		got[2] != "ok   state-dir c" {
		t.Errorf("report:\n%s", strings.Join(got, "\n"))
	}
}

// A prepared cluster passes preflight, with warnings for the inventory and
// the blocks that were not given.
func TestPreflightPasses(t *testing.T) {
	kc := fake.NewClientset(node("a", controlPlane), apiserver("kube-apiserver-a"))
	r, err := Preflight(t.Context(), kc, fakeRecords{}, fakeNodes(t, nil, map[string]any{"a": goodHost}), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	bad := slices.DeleteFunc(lines(t, r), func(l string) bool { return strings.HasPrefix(l, "ok ") })
	const no = ": no block checked: no record has one for the node, and no inventory names the node"
	want := []string{"warn host-ports a" + no, "warn block-sockets a" + no, "warn nft a" + no,
		"warn unprivileged-port-start inventory: not checked: no inventory given"}
	if !r.OK() || !slices.Equal(bad, want) {
		t.Errorf("OK %v with %q, want true with %q", r.OK(), bad, want)
	}
}

// A node of the inventory must have the ip_unprivileged_port_start that the
// inventory has for it, before the install and after. One that is no Node of
// the cluster fails.
func TestUnprivilegedPortStart(t *testing.T) {
	kc := fake.NewClientset(node("worker-a", nil), node("worker-b", nil), node("worker-c", nil), apiserver("kube-apiserver-a"))
	inv, err := Load(labFile(t, func(_, _ map[string]any) {}))
	if err != nil {
		t.Fatal(err)
	}
	low := goodHost
	low.UnprivilegedPortStart = "80"
	ex := fakeNodes(t, nil, map[string]any{"worker-a": goodHost, "worker-b": low, "worker-c": low})
	others := fake.NewClientset(node("worker-c", nil), apiserver("kube-apiserver-a"))
	for name, check := range map[string]func(context.Context, kubernetes.Interface, Records, Exec, []byte, *Inventory) (Report, error){
		"preflight": Preflight, "postinstall-check": PostinstallCheck} {
		for _, tc := range []struct {
			kc   kubernetes.Interface
			inv  *Inventory
			want []string
		}{
			{kc, nil, []string{"warn unprivileged-port-start inventory: not checked: no inventory given"}},
			{kc, &Inventory{}, []string{"FAIL unprivileged-port-start inventory: serviceNodePortRange: missing; nodes, blocks and retiredStatus are required"}},
			{kc, inv, []string{"ok   unprivileged-port-start worker-a",
				"FAIL unprivileged-port-start worker-b: ip_unprivileged_port_start is 80, and 1024 in the inventory"}},
			{others, inv, []string{"FAIL unprivileged-port-start worker-a: the inventory names it, but the cluster has no such Node",
				"FAIL unprivileged-port-start worker-b: the inventory names it, but the cluster has no such Node"}},
		} {
			r, err := check(t.Context(), tc.kc, fakeRecords{}, ex, nil, tc.inv)
			if err != nil {
				t.Fatal(err)
			}
			if got := only(lines(t, r), "unprivileged-port-start"); !slices.Equal(got, tc.want) {
				t.Errorf("%s: report %q, want %q", name, got, tc.want)
			}
		}
	}
}

// The inventory must list dra-voip-node's metrics listener of each of its
// nodes at the chart's node.metricsPort, on the Node's InternalIP. Each of
// its nodes must be a Node.
func TestMetricsAddress(t *testing.T) {
	internal := func(name, ip string) *corev1.Node {
		n := node(name, nil)
		n.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeHostName, Address: name}, {Type: corev1.NodeInternalIP, Address: ip}}
		return n
	}
	kc := fake.NewClientset(internal("worker-a", "10.78.0.11"), internal("worker-b", "10.77.0.12"), internal("worker-c", "10.78.0.13"))
	inv, err := Load(labFile(t, func(_, _ map[string]any) {}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		port uint16
		want []string
	}{
		{0, []string{"warn metrics-address inventory: not checked: no node.metricsPort given"}},
		{9400, []string{"ok   metrics-address worker-a",
			"FAIL metrics-address worker-b: node.metricsPort binds TCP 10.77.0.12:9400, which the inventory does not list under the node's metrics"}},
		{9401, []string{"FAIL metrics-address worker-a: node.metricsPort binds TCP 10.78.0.11:9401, which the inventory does not list under the node's metrics",
			"FAIL metrics-address worker-b: node.metricsPort binds TCP 10.77.0.12:9401, which the inventory does not list under the node's metrics"}},
	} {
		r, err := MetricsAddress(t.Context(), kc, inv, tc.port)
		if err != nil {
			t.Fatal(err)
		}
		if got := lines(t, r); !slices.Equal(got, tc.want) {
			t.Errorf("port %d: report %q, want %q", tc.port, got, tc.want)
		}
	}
	r, err := MetricsAddress(t.Context(), fake.NewClientset(internal("worker-a", "10.78.0.11")), inv, 9400)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ok   metrics-address worker-a", "FAIL metrics-address worker-b: the inventory names it, but the cluster has no such Node"}
	if got := lines(t, r); !slices.Equal(got, want) {
		t.Errorf("without worker-b: report %q, want %q", got, want)
	}
}
