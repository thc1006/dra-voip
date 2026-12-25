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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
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

// startRelays starts voip-controller's Relays in e, with its ServiceAccount.
// wrap, if not nil, changes their client. The returned func ends them.
func startRelays(t *testing.T, e *env, wrap func(kubernetes.Interface) kubernetes.Interface) (stop func()) {
	t.Helper()
	cfg := &rest.Config{Host: e.url, Transport: e.admin.Transport,
		Impersonate: rest.ImpersonationConfig{UserName: ctlUser, Groups: []string{"system:serviceaccounts", "system:authenticated"}}}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	kc := kubernetes.Interface(cs)
	if wrap != nil {
		kc = wrap(cs)
	}
	objs, err := kube.NewRelays(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pod := controller.RelayPod{RelayImage: "relay@sha256:" + strings.Repeat("1", 64), RTPengineImage: "rtpengine@sha256:" + strings.Repeat("2", 64),
		Rules: relayRules(t, e), Protocol: 1}
	warn := func(context.Context, string, string) error { return nil }
	var logs bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	wait, err := controller.NewRelays(kc, objs, pod, warn, slog.New(slog.NewTextHandler(&logs, nil))).Start(ctx, []string{managed})
	if err != nil {
		t.Fatal(err)
	}
	stop = sync.OnceFunc(func() { cancel(); wait() })
	t.Cleanup(func() {
		stop() // logs is read only after Start's goroutines ended.
		if t.Failed() {
			t.Logf("controller log:\n%s", &logs)
		}
	})
	return stop
}

// relayPodCreated returns the Pod of the Relay relay-1 once it exists. It
// waits for two resyncs: the chart's RBAC may not hold yet at the first sync.
func relayPodCreated(t *testing.T, e *env) map[string]any {
	t.Helper()
	path := collection("v1", "Pod", managed) + "/relay-1"
	for deadline := time.Now().Add(70 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if code, _ := e.Admin().Do(t, http.MethodGet, path, nil); code == http.StatusOK {
			break
		}
	}
	return getObject(t, e.Admin(), path)
}

// voip-controller's Relays, with its ServiceAccount, create the Pod of a
// Relay of two nodes: the API server takes one Node name in a requirement.
func TestRelayOfTwoNodesCreated(t *testing.T) {
	e := startEnv(t)
	install(t, e, withRelayImage...)
	mustCreate(t, kubeadmAdmin(e), map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "Relay",
		"metadata": map[string]any{"name": "relay-1", "namespace": managed}, "spec": map[string]any{"nodeNames": []any{"worker-a", "worker-b"}}})
	startRelays(t, e, nil)
	var p corev1.Pod
	fromObject(t, relayPodCreated(t, e), &p)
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

// probeEvery10 has each Pod it creates probed every 10 s, as a
// voip-controller from before the 2 s rule does, and signals on refused when
// a policy denies one.
type probeEvery10 struct {
	kubernetes.Interface
	refused chan struct{}
}

func (c probeEvery10) CoreV1() typedcorev1.CoreV1Interface {
	return every10Core{c.Interface.CoreV1(), c.refused}
}

type every10Core struct {
	typedcorev1.CoreV1Interface
	refused chan struct{}
}

func (c every10Core) Pods(ns string) typedcorev1.PodInterface {
	return every10Pods{c.CoreV1Interface.Pods(ns), c.refused}
}

type every10Pods struct {
	typedcorev1.PodInterface
	refused chan struct{}
}

func (c every10Pods) Create(ctx context.Context, pod *corev1.Pod, opts metav1.CreateOptions) (*corev1.Pod, error) {
	pod = pod.DeepCopy()
	for _, ctr := range slices.Concat(pod.Spec.InitContainers, pod.Spec.Containers) {
		if ctr.ReadinessProbe != nil {
			ctr.ReadinessProbe.PeriodSeconds = 10
		}
	}
	created, err := c.PodInterface.Create(ctx, pod, opts)
	if apierrors.IsInvalid(err) {
		select {
		case c.refused <- struct{}{}:
		default:
		}
	}
	return created, err
}

// A relay whose Pod relay-images refused, as an upgrade's new rule refuses
// an older voip-controller's, gets its Pod from the next voip-controller.
func TestRelayRefusedByRuleCreatedNext(t *testing.T) {
	e := startEnv(t)
	install(t, e, withRelayImage...)
	untilDenied(t, ctlClient(e), http.MethodPost, collection("v1", "Pod", managed), relayPod(t, managed, func(spec map[string]any) {
		container(spec, "relay")["readinessProbe"].(map[string]any)["periodSeconds"] = 10
	}), "a relay container's readiness probe runs every 2 s")
	mustCreate(t, kubeadmAdmin(e), map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "Relay",
		"metadata": map[string]any{"name": "relay-1", "namespace": managed}, "spec": map[string]any{"nodeNames": []any{"worker-a"}}})
	refused := make(chan struct{}, 1)
	stop := startRelays(t, e, func(kc kubernetes.Interface) kubernetes.Interface { return probeEvery10{kc, refused} })
	select {
	case <-refused:
	case <-time.After(70 * time.Second):
		t.Fatal("no Pod refused within 70 s")
	}
	stop()
	var ledger corev1.ConfigMap
	fromObject(t, getObject(t, e.Admin(), collection("v1", "ConfigMap", managed)+"/voip-relays-ledger"), &ledger)
	if got := ledger.Data["relay-1"]; got != "create-refused" {
		t.Fatalf("relay-1 is %q in the ledger after the first voip-controller, want create-refused", got)
	}
	startRelays(t, e, nil)
	relayPodCreated(t, e)
}
