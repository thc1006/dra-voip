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
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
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

// relayStatus writes, as the kubelet of worker-a, that the relay container
// of the Pod at path runs, Ready or not, and returns the Pod's UID.
func relayStatus(t *testing.T, e *env, path string, ready bool) string {
	t.Helper()
	kubelet := e.As("system:node:worker-a", []string{"system:nodes", "system:masters"}, nil)
	obj := getObject(t, kubelet, path)
	cond := "False"
	if ready {
		cond = "True"
	}
	obj["status"] = map[string]any{"phase": "Running", "conditions": []any{map[string]any{"type": "Ready", "status": cond}},
		"containerStatuses": []any{map[string]any{"name": "relay", "image": "rtpengine", "imageID": "", "ready": ready,
			"restartCount": 0, "state": map[string]any{"running": map[string]any{}}}}}
	allowed(t, kubelet, http.MethodPut, path+"/status", obj)
	return obj["metadata"].(map[string]any)["uid"].(string)
}

// runningRelay creates relay Pod name on worker-a as voip-controller does,
// with its relay container running, and returns its path and UID.
func runningRelay(t *testing.T, e *env, name string) (string, string) {
	t.Helper()
	p := relayPod(t, managed, func(spec map[string]any) { spec["nodeName"] = "worker-a" })
	p["metadata"].(map[string]any)["name"] = name
	mustCreate(t, ctlClient(e), p)
	return objectPath(p), relayStatus(t, e, objectPath(p), false)
}

// blockName is the name of the block of set id.
func blockName(id int) string { return fmt.Sprintf("ep-%024d", id) }

// registrable creates, as the dra-voip-node of worker-a, the Registrable
// RelayEpoch re-<id> of set id, its block and the relay Pod of podUID.
func registrable(t *testing.T, e *env, id int, podUID string) {
	t.Helper()
	node := nodeAs(e, "worker-a")
	re := record("RelayEpoch", fmt.Sprintf("re-%d", id), "worker-a")
	spec := re["spec"].(map[string]any)
	spec["setID"], spec["block"], spec["claimUID"], spec["podUID"] = id, blockName(id), fmt.Sprintf("claim-%d", id), podUID
	mustCreate(t, node, re)
	obj := getObject(t, node, objectPath(re))
	obj["status"] = map[string]any{"node": map[string]any{"phase": "Registrable"}}
	allowed(t, node, http.MethodPut, objectPath(re)+"/status", obj)
}

// voip-controller's Registrar works through kube-apiserver under the
// chart's RBAC and policies: it registers set 1 for the Registrable epoch
// of a running relay, makes it a candidate once the relay is Ready, and
// takes it out of use once the relay ended.
// It leaves set 2, whose epoch names a Pod that was created again with
// another UID, and set 3, whose Pod is being deleted. An Event says that
// the block of set 4's epoch is not worker-a's.
func TestRegistrar(t *testing.T) {
	e := startEnv(t)
	install(t, e, withRelayImage...)
	admin := kubeadmAdmin(e)
	owned := endpointOwnership("worker-a")
	var blocks []any
	for id := 1; id <= 4; id++ {
		sa := setAuthority(fmt.Sprintf("set-%d", id))
		sa["spec"].(map[string]any)["setID"] = id
		mustCreate(t, admin, sa)
		if id < 4 {
			blocks = append(blocks, map[string]any{"name": blockName(id), "advertisedIP": "192.0.2.10", "mediaFirst": 20000 + 100*id, "mediaLast": 20003 + 100*id,
				"gateIngress":  map[string]any{"transport": "UDP", "bindIP": "192.0.2.10", "port": 25000 + id},
				"relayBackend": map[string]any{"transport": "TCP", "bindIP": "127.0.0.1", "port": 26000 + id}, "kamailioSetID": id, "authority": "dra"})
		}
	}
	owned["spec"].(map[string]any)["blocks"] = blocks
	mustCreate(t, admin, owned)
	relay1, uid := runningRelay(t, e, "relay-1")
	registrable(t, e, 1, uid)
	relay2, old := runningRelay(t, e, "relay-2")
	allowed(t, admin, http.MethodDelete, relay2+"?gracePeriodSeconds=0", nil)
	runningRelay(t, e, "relay-2")
	registrable(t, e, 2, old)
	// No kubelet confirms the delete, so the Pod stays.
	relay3, uid := runningRelay(t, e, "relay-3")
	allowed(t, admin, http.MethodDelete, relay3, nil)
	registrable(t, e, 3, uid)
	registrable(t, e, 4, uid)

	cfg := &rest.Config{Host: e.url, Transport: e.admin.Transport,
		Impersonate: rest.ImpersonationConfig{UserName: ctlUser, Groups: []string{"system:serviceaccounts"}}}
	epochs, err := kube.NewRelayEpochs(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sets, err := kube.NewSetAuthorities(cfg)
	if err != nil {
		t.Fatal(err)
	}
	eo, err := kube.NewEO(cfg)
	if err != nil {
		t.Fatal(err)
	}
	requests, err := kube.NewRelayDrains(cfg)
	if err != nil {
		t.Fatal(err)
	}
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	k, err := controller.NewKube(eo, kc.CoreV1(), "dra-voip-system", "voip-controller-a")
	if err != nil {
		t.Fatal(err)
	}
	// The node controller hears from the relays' node.
	adminKC, err := kubernetes.NewForConfig(&rest.Config{Host: e.url, Transport: e.admin.Transport})
	if err != nil {
		t.Fatal(err)
	}
	node, err := adminKC.CoreV1().Nodes().Create(t.Context(), &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-a"}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	if _, err := adminKC.CoreV1().Nodes().UpdateStatus(t.Context(), node, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	r := &controller.Registrar{Requests: requests, Owners: eo, WarnEpoch: k.WarnEpoch, Epochs: epochs, Sets: sets, Pods: kc.CoreV1(), Nodes: kc.CoreV1(), Namespaces: []string{managed},
		Log: slog.New(slog.NewTextHandler(&log, nil))}
	// The context also ends with the test, should a wait below fail.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx, 1) }()

	want := v1alpha1.SetAuthoritySpec{SetID: 1, Member: "udp:192.0.2.10:25001", Revision: 2, Term: 1,
		ClaimUID: "claim-1", Epoch: strings.Repeat("e", 32), Registered: true, Available: true}
	waitSet(t, admin, "set-1", want)
	relayStatus(t, e, relay1, true)
	want.Candidate, want.Revision = true, 3
	waitSet(t, admin, "set-1", want)
	denied(t, admin, http.MethodDelete, objectPath(setAuthority("set-1")), nil, hadRelay)
	relayNode := nodeAs(e, "worker-a")
	re := getObject(t, relayNode, objectPath(record("RelayEpoch", "re-1", "worker-a")))
	re["status"].(map[string]any)["node"] = map[string]any{"phase": "Ended", "endReason": "PlannedEnd"}
	allowed(t, relayNode, http.MethodPut, objectPath(re)+"/status", re)
	want.Available, want.Candidate, want.Revision = false, false, 4
	waitSet(t, admin, "set-1", want)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v, want it canceled", err)
	}
	events, err := adminKC.CoreV1().Events(metav1.NamespaceDefault).List(t.Context(), metav1.ListOptions{FieldSelector: "reason=NotBlockOwner"})
	if err != nil || len(events.Items) != 1 || events.Items[0].InvolvedObject.Name != "re-4" {
		t.Errorf("events NotBlockOwner %+v, %v; want one about re-4", events, err)
	}
	for _, name := range []string{"set-2", "set-3", "set-4"} {
		var s v1alpha1.SetAuthority
		fromObject(t, getObject(t, admin, objectPath(setAuthority(name))), &s)
		if s.Spec.Revision != 1 || s.Spec.Registered {
			t.Errorf("%s: %+v, want the inventory's revision 1, not registered", name, s.Spec)
		}
	}
	for _, msg := range []string{"no Pod of UID " + old, "relay Pod " + managed + "/relay-3 is being deleted"} {
		if !strings.Contains(log.String(), msg) {
			t.Errorf("log %q, want %q", log.String(), msg)
		}
	}
}

// waitSet waits up to 30 s until the SetAuthority name has the spec want.
func waitSet(t *testing.T, c *client, name string, want v1alpha1.SetAuthoritySpec) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		// A false field is not in the object, so it would keep an older read's true.
		var s v1alpha1.SetAuthority
		fromObject(t, getObject(t, c, objectPath(setAuthority(name))), &s)
		if s.Spec == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %+v after 30 s, want %+v", name, s.Spec, want)
		}
	}
}
