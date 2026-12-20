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

package admission

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// voip-controller watches only the managed namespaces, so a Relay
// elsewhere would get no Pod and no status: it is refused.
func TestRelayOnlyInManagedNamespaces(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin := kubeadmAdmin(e)
	relay := func(ns string) map[string]any {
		return map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "Relay",
			"metadata": map[string]any{"name": "relay-1", "namespace": ns}, "spec": map[string]any{"nodeNames": []any{"worker-a"}}}
	}
	untilDenied(t, admin, http.MethodPost, collection("dra.voip/v1alpha1", "Relay", unmanaged), relay(unmanaged),
		"relays run only in the managed namespaces, "+managed+"; not in "+unmanaged)
	mustCreate(t, admin, relay(managed))
}

// An administrator asks for a relay with a Relay, whose spec then never
// changes; only voip-controller writes its status.
func TestRelayStatusOnlyController(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin, ctl := kubeadmAdmin(e), ctlClient(e)
	mustCreate(t, admin, map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "Relay",
		"metadata": map[string]any{"name": "relay-1", "namespace": managed}, "spec": map[string]any{"nodeNames": []any{"worker-a"}}})
	path := collection("dra.voip/v1alpha1", "Relay", managed) + "/relay-1"
	var r v1alpha1.Relay
	fromObject(t, getObject(t, admin, path), &r)

	changed := r
	changed.Spec.NodeNames = []string{"worker-b"}
	denied(t, admin, http.MethodPut, path, &changed, "spec never changes")

	r.Status = v1alpha1.RelayStatus{PodUID: "5f0c3c2e-7c1e-4bb4-9d7e-3a0e1b2c4d5e", ClaimName: "relay-1-endpoint-x7k2p",
		Conditions: []metav1.Condition{{Type: v1alpha1.RelayStopped, Status: metav1.ConditionTrue,
			LastTransitionTime: metav1.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), Reason: "PodFailed"}}}
	untilDenied(t, admin, http.MethodPut, path+"/status", &r, "only voip-controller writes the status of a Relay")
	allowed(t, ctl, http.MethodPut, path+"/status", &r)
	var got v1alpha1.Relay
	fromObject(t, getObject(t, admin, path), &got)
	if got.Status.PodUID != r.Status.PodUID || got.Status.ClaimName != r.Status.ClaimName || len(got.Status.Conditions) != 1 ||
		!slices.Equal(got.Spec.NodeNames, []string{"worker-a"}) {
		t.Errorf("read back %+v %+v, want nodes [worker-a] and status %+v", got.Spec, got.Status, r.Status)
	}
	if code, body := ctl.Do(t, http.MethodPut, path, &got); code != http.StatusForbidden {
		t.Errorf("voip-controller updates a Relay: %d %s, want 403", code, body)
	}
}

// voip-controller's Relays, with its ServiceAccount, create the Pod of a
// Relay of two nodes: the API server takes one Node name in a requirement.
func TestRelayOfTwoNodesCreated(t *testing.T) {
	e := startEnv(t)
	install(t, e, withRelayImage...)
	cfg := &rest.Config{Host: e.url, Transport: e.admin.Transport,
		Impersonate: rest.ImpersonationConfig{UserName: ctlUser, Groups: []string{"system:serviceaccounts", "system:authenticated"}}}
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	objs, err := kube.NewRelays(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pod := controller.RelayPod{RelayImage: "relay@sha256:" + strings.Repeat("1", 64), RTPengineImage: "rtpengine@sha256:" + strings.Repeat("2", 64),
		Rules: relayRules(t, e), Protocol: 1}
	warn := func(context.Context, string, string) error { return nil }
	var logs bytes.Buffer
	r := controller.NewRelays(kc, objs, pod, warn, slog.New(slog.NewTextHandler(&logs, nil)))
	mustCreate(t, kubeadmAdmin(e), map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "Relay",
		"metadata": map[string]any{"name": "relay-1", "namespace": managed}, "spec": map[string]any{"nodeNames": []any{"worker-a", "worker-b"}}})
	ctx, cancel := context.WithCancel(t.Context())
	wait, err := r.Start(ctx, []string{managed})
	if err != nil {
		t.Fatal(err)
	}
	// logs is read only after Start's goroutines ended.
	stop := sync.OnceFunc(func() { cancel(); wait() })
	t.Cleanup(stop)
	path := collection("v1", "Pod", managed) + "/relay-1"
	// Two resyncs: the chart's RBAC may not hold yet at the first sync.
	for deadline := time.Now().Add(70 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		code, body := e.Admin().Do(t, http.MethodGet, path, nil)
		if code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			stop()
			t.Fatalf("GET %s: %d %s, want the Pod within 70 s; controller log:\n%s", path, code, body, &logs)
		}
	}
	var p corev1.Pod
	fromObject(t, getObject(t, e.Admin(), path), &p)
	var names []string
	if a := p.Spec.Affinity; a != nil && a.NodeAffinity != nil && a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution != nil {
		for _, term := range a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
			for _, f := range term.MatchFields {
				names = append(names, f.Values...)
			}
		}
	}
	if !slices.Equal(names, []string{"worker-a", "worker-b"}) {
		t.Errorf("Pod's affinity %+v names %q, want worker-a and worker-b", p.Spec.Affinity, names)
	}
}
