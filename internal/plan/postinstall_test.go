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
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/sockdiag"
)

// pod is a Pod of dra-voip named name on node with args.
func pod(name, node string, isReady bool, args ...string) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name + "-" + node, Namespace: "dra-voip-system",
		Labels: map[string]string{"app.kubernetes.io/name": name, "app.kubernetes.io/part-of": "dra-voip"}},
		Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Args: args}}}}
	if isReady {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	}
	return p
}

func daemonSet(desired, ready, updated int32) *appsv1.DaemonSet {
	return &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "dra-voip-node", Namespace: "dra-voip-system",
		Labels: map[string]string{"app.kubernetes.io/name": "dra-voip-node"}},
		Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: desired, NumberReady: ready, UpdatedNumberScheduled: updated}}
}

// postinstall runs PostinstallCheck on node a with objs, and returns the
// report and node-facts' arguments.
func postinstall(t *testing.T, readyz bool, objs ...runtime.Object) ([]string, []string) {
	t.Helper()
	var argv []string
	h := goodHost
	if readyz {
		h.TCP.Sockets = []sockdiag.Socket{socket(sockdiag.TCP, "127.0.0.1:9440", 7)}
		h.Owners = map[uint64]Process{7: {"dra-voip-node", "containerd-shim"}}
	}
	kc := fake.NewClientset(append(objs, node("a", controlPlane), apiserver("kube-apiserver-a"))...)
	ex := fakeNodes(t, nil, map[string]any{"a": h})
	r, err := PostinstallCheck(t.Context(), kc, fakeRecords{}, func(ctx context.Context, n string, stdin io.Reader, a ...string) ([]byte, error) {
		argv = a[5:]
		return ex(ctx, n, stdin, a...)
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return lines(t, r), argv
}

func TestPostinstallCheckPasses(t *testing.T) {
	got, argv := postinstall(t, true, daemonSet(1, 1, 1), pod("dra-voip-node", "a", true, "--witness-source=none"),
		pod("voip-controller", "a", true, "--witness-source", "none"))
	if !slices.Equal(argv, []string{"-installed"}) {
		t.Errorf("node-facts arguments %q, want -installed", argv)
	}
	if slices.ContainsFunc(got, func(l string) bool { return strings.HasPrefix(l, "FAIL") }) {
		t.Errorf("a failed item:\n%s", strings.Join(got, "\n"))
	}
	if slices.ContainsFunc(got, func(l string) bool { return strings.Contains(l, "state-dir") }) {
		t.Errorf("a state-dir item after the install:\n%s", strings.Join(got, "\n"))
	}
	want := []string{"ok   readyz-port a", "ok   node-ready cluster", "ok   controller-ready cluster", "ok   witness-source cluster",
		"warn not-checked cluster: the Pod log directory of each node"}
	if got := only(got, "readyz-port", "node-ready", "controller-ready", "witness-source", "not-checked"); !slices.Equal(got, want) {
		t.Errorf("report:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestPostinstallCheckFails(t *testing.T) {
	got, _ := postinstall(t, false, daemonSet(1, 0, 1), pod("dra-voip-node", "a", false, "--witness-source=none"),
		pod("voip-controller", "a", false, "--witness-source=kamailio"))
	want := []string{
		"FAIL readyz-port a: dra-voip-node does not listen on TCP 127.0.0.1:9440",
		"FAIL node-ready cluster: 0 of 1 Pods Ready, 1 updated",
		"FAIL node-ready a: its Pod dra-voip-node-a is not Ready",
		"FAIL controller-ready cluster: no voip-controller Pod is Ready",
		"FAIL witness-source cluster: --witness-source differs: map[kamailio:[voip-controller] none:[dra-voip-node]]",
	}
	if got := only(got, "readyz-port", "node-ready", "controller-ready", "witness-source"); !slices.Equal(got, want) {
		t.Errorf("report:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	got, _ = postinstall(t, true, pod("dra-voip-node", "a", true, "--witness-source=none"), pod("voip-controller", "a", true))
	for _, w := range []string{"FAIL node-ready cluster: no DaemonSet dra-voip-node", "FAIL witness-source cluster: no --witness-source in voip-controller-a"} {
		if !slices.Contains(got, w) {
			t.Errorf("report:\n%s\nwant the line %s", strings.Join(got, "\n"), w)
		}
	}
}

// The Kamailio Pod of an install with witness.source kamailio is part of
// dra-voip and takes no --witness-source.
func TestPostinstallCheckKamailioPod(t *testing.T) {
	got, _ := postinstall(t, true, daemonSet(1, 1, 1), pod("dra-voip-node", "a", true, "--witness-source=kamailio"),
		pod("voip-controller", "a", true, "--witness-source=kamailio"), pod("kamailio", "a", true, "--control-term=kamailio-0"))
	if got, want := only(got, "witness-source"), []string{"ok   witness-source cluster"}; !slices.Equal(got, want) {
		t.Errorf("report %q, want %q", got, want)
	}
}

// Each managed namespace of dra-voip-node needs its ledger.
func TestPostinstallCheckLedgers(t *testing.T) {
	ds := daemonSet(1, 1, 1)
	ds.Spec.Template.Spec.Containers = []corev1.Container{{Args: []string{"--managed-namespaces=voip-ns1,voip-ns2"}}}
	l := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "voip-relays-ledger", Namespace: "voip-ns1", UID: "ledger-1",
		Labels: map[string]string{"app.kubernetes.io/managed-by": "Helm"}, Annotations: map[string]string{"helm.sh/resource-policy": "keep",
			"meta.helm.sh/release-name": "dra-voip", "meta.helm.sh/release-namespace": "dra-voip-system"}}}
	got, _ := postinstall(t, true, ds, l)
	want := []string{"ok   ledger voip-ns1", `FAIL ledger voip-ns2: configmaps "voip-relays-ledger" not found`}
	if got := only(got, "ledger"); !slices.Equal(got, want) {
		t.Errorf("report %q, want %q", got, want)
	}
	ds.Spec.Template.Spec.Containers[0].Args[0] = "--managed-namespaces="
	got, _ = postinstall(t, true, ds)
	if got := only(got, "ledger"); len(got) != 0 {
		t.Errorf("without managed namespaces: %q", got)
	}
}
