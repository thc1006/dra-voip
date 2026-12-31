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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeCluster has one node, n1, whose node-facts prints facts.
func fakeCluster(t *testing.T, facts string) {
	t.Helper()
	oldKube, oldExec, oldSelf := newKube, nodeExec, self
	t.Cleanup(func() { newKube, nodeExec, self = oldKube, oldExec, oldSelf })
	newKube = func(string) (kubernetes.Interface, plan.Records, error) {
		apiserver := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "kube-apiserver-n1", Namespace: "kube-system",
			Labels: map[string]string{"component": "kube-apiserver"}}}
		return fake.NewClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}, apiserver), noRecords{}, nil
	}
	self = func() ([]byte, error) { return []byte("probe"), nil }
	nodeExec = func(via string) (plan.Exec, error) {
		if _, err := plan.NodeExec(via); err != nil {
			return nil, err
		}
		return func(context.Context, string, io.Reader, ...string) ([]byte, error) { return []byte(facts), nil }, nil
	}
}

const good = `{"NetNSMode":"ioctl","PortRange":"32768 60999","UnprivilegedPortStart":"1024",
	"UDP":{"Complete":true},"TCP":{"Complete":true},"KubeletVerbosity":"4",
	"Containerd":{"EnableCDI":true,"CDISpecDirs":["/var/run/cdi"],"SystemdCgroup":true}}`

type noRecords struct{}

func (noRecords) List(context.Context, metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error) {
	return &v1alpha1.EndpointOwnershipList{}, nil
}

func TestMainPreflight(t *testing.T) {
	for _, tc := range []struct {
		facts, line string
		rc          int
	}{
		{good, "ok   state-dir n1\n", 1},
		{strings.Replace(good, "{", `{"Errs":{"state-dir":"/var/lib/dra-voip is on tmpfs"},`, 1), "FAIL state-dir n1: /var/lib/dra-voip is on tmpfs\n", 1},
	} {
		fakeCluster(t, tc.facts)
		var stdout, stderr bytes.Buffer
		rc := Main([]string{"preflight", "-exec", "podman"}, &stdout, &stderr)
		if rc != tc.rc || !strings.Contains(stdout.String(), tc.line) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", tc.facts, rc, stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "must not be installed") || !strings.Contains(stdout.String(), "\nFAIL not-checked cluster: ") {
			t.Errorf("%s: stdout %q, stderr %q", tc.facts, stdout.String(), stderr.String())
		}
	}
	for _, args := range [][]string{{"preflight"}, {"preflight", "-exec", "docker"}} {
		var stdout, stderr bytes.Buffer
		if rc := Main(args, &stdout, &stderr); rc != 2 || !strings.Contains(stderr.String(), "usage:") {
			t.Errorf("%q: exit %d, stderr %q", args, rc, stderr.String())
		}
	}
}

// With -inventory, preflight checks each node's ip_unprivileged_port_start
// against the inventory. Before its last line it checks the inventory's
// metrics listeners against -node-metrics-port, or says that there is no
// port to check. -node-metrics-port needs -inventory, and an inventory that
// cannot be read fails before the cluster is asked.
func TestMainPreflightMetricsAddress(t *testing.T) {
	fakeCluster(t, good)
	newKube = func(string) (kubernetes.Interface, plan.Records, error) {
		n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-a"},
			Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "10.78.0.11"}}}}
		return fake.NewClientset(n), noRecords{}, nil
	}
	inv := "../../internal/plan/testdata/base-lab.json"
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-node-metrics-port", "9401"}, "\nFAIL metrics-address worker-a: node.metricsPort binds TCP 10.78.0.11:9401, " +
			"which the inventory does not list under the node's metrics\n" +
			"FAIL metrics-address worker-b: the inventory names it, but the cluster has no such Node\nFAIL not-checked cluster: "},
		{nil, "\nwarn metrics-address inventory: not checked: no node.metricsPort given\nFAIL not-checked cluster: "},
	} {
		var stdout, stderr bytes.Buffer
		if rc := Main(append([]string{"preflight", "-exec", "podman", "-inventory", inv}, c.args...), &stdout, &stderr); rc != 1 || !strings.Contains(stdout.String(), c.want) {
			t.Errorf("%q: exit %d, stdout %q; want 1 and %q", c.args, rc, stdout.String(), c.want)
		}
		if same := "\nok   unprivileged-port-start worker-a\n"; !strings.Contains(stdout.String(), same) {
			t.Errorf("%q: stdout %q, want %q", c.args, stdout.String(), same)
		}
	}
	for _, args := range [][]string{{"-node-metrics-port", "9400"}, {"-inventory", inv, "-node-metrics-port", "65536"}} {
		var stdout, stderr bytes.Buffer
		if rc := Main(append([]string{"preflight", "-exec", "podman"}, args...), &stdout, &stderr); rc != 2 || !strings.Contains(stderr.String(), "usage:") {
			t.Errorf("%q: exit %d, stderr %q; want 2 and the usage", args, rc, stderr.String())
		}
	}
	newKube = func(string) (kubernetes.Interface, plan.Records, error) {
		return nil, nil, errors.New("the cluster was asked")
	}
	var stdout, stderr bytes.Buffer
	if rc := Main([]string{"preflight", "-exec", "podman", "-inventory", "missing.json"}, &stdout, &stderr); rc != 1 || !strings.Contains(stderr.String(), "missing.json") {
		t.Errorf("missing inventory: exit %d, stderr %q; want 1 and the file's name", rc, stderr.String())
	}
}

func TestMainPostinstallCheck(t *testing.T) {
	fakeCluster(t, good)
	var stdout, stderr bytes.Buffer
	if rc := Main([]string{"postinstall-check", "-exec", "podman"}, &stdout, &stderr); rc != 1 ||
		!strings.Contains(stdout.String(), "FAIL node-ready cluster: no DaemonSet dra-voip-node\n") ||
		strings.Contains(stdout.String(), "state-dir") || !strings.Contains(stderr.String(), "must not be used") {
		t.Errorf("exit %d, stdout %q, stderr %q", rc, stdout.String(), stderr.String())
	}
	var stdout2, stderr2 bytes.Buffer
	if rc := Main([]string{"postinstall-check"}, &stdout2, &stderr2); rc != 2 {
		t.Errorf("no -exec: exit %d, want 2", rc)
	}
}

func TestMainNodeFacts(t *testing.T) {
	old := collectHost
	t.Cleanup(func() { collectHost = old })
	var counters []string
	var ports []plan.Ports
	var installed bool
	collectHost = func(_ context.Context, c []string, p []plan.Ports, i bool) (plan.HostFacts, error) {
		counters, ports, installed = c, p, i
		return plan.HostFacts{NetNSMode: "ioctl", KubeletVerbosity: "4"}, nil
	}
	var stdout, stderr bytes.Buffer
	if rc := Main([]string{"node-facts", "-counters", "media-ep-1,media-ep-2",
		"-ports", "udp/10.77.0.11:20000-20255,tcp/127.0.0.1:26001-26001"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("exit %d, stderr %q", rc, stderr.String())
	}
	var f plan.HostFacts
	if err := json.Unmarshal(stdout.Bytes(), &f); err != nil || f.NetNSMode != "ioctl" || f.KubeletVerbosity != "4" {
		t.Errorf("%+v, %v, stdout %q", f, err, stdout.String())
	}
	if !slices.Equal(counters, []string{"media-ep-1", "media-ep-2"}) || installed {
		t.Errorf("counters %q, installed %v", counters, installed)
	}
	if fmt.Sprint(ports) != "[udp/10.77.0.11:20000-20255 tcp/127.0.0.1:26001-26001]" {
		t.Errorf("ports %v", ports)
	}
	if rc := Main([]string{"node-facts", "-ports", "x"}, &stdout, &stderr); rc == 0 {
		t.Error("bad -ports accepted")
	}
	if rc := Main([]string{"node-facts", "-installed"}, &stdout, &stderr); rc != 0 || !installed {
		t.Errorf("-installed: exit %d, installed %v", rc, installed)
	}
}
