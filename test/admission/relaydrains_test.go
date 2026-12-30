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
	"net/http"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// relayDrain returns a request of requester to drain node.
func relayDrain(name, requester, node string) map[string]any {
	return map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "RelayDrain", "metadata": map[string]any{"name": name},
		"spec": map[string]any{"target": map[string]any{"node": node}, "requester": requester}}
}

// A RelayDrain of a node, then of a relay, keeps its spec and conditions
// through kube-apiserver, under the CRD's transition rules. The writers
// are TestRelayDrainWriters'.
func TestRelayDrainRoundTrip(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	list := collection("dra.voip/v1alpha1", "RelayDrain", "")
	dropPolicy(t, e, "relaydrains.dra.voip", e.Admin(), http.MethodPost, list, relayDrain("by-node", "kubernetes-admin", "worker-a"))
	mustCreate(t, e.Admin(), relayDrain("by-node", "kubernetes-admin", "worker-a"))
	var d v1alpha1.RelayDrain
	fromObject(t, getObject(t, e.Admin(), list+"/by-node"), &d)
	want := v1alpha1.RelayDrainSpec{Target: v1alpha1.DrainTarget{Node: "worker-a"}, Requester: "kubernetes-admin"}
	if d.Spec != want || len(d.Status.Conditions) != 0 {
		t.Errorf("read back %+v %+v, want %+v and no status", d.Spec, d.Status, want)
	}

	relay := relayDrain("by-relay", "kubernetes-admin", "")
	relay["spec"].(map[string]any)["target"] = map[string]any{"relay": map[string]any{"namespace": managed, "name": "relay-1", "uid": "u"}}
	mustCreate(t, e.Admin(), relay)
	path := list + "/by-relay"
	d = v1alpha1.RelayDrain{}
	fromObject(t, getObject(t, e.Admin(), path), &d)
	d.Spec.EndCalls, d.Spec.Force = 1, true
	allowed(t, e.Admin(), http.MethodPut, path, &d)
	fromObject(t, getObject(t, e.Admin(), path), &d)
	d.Status.RelayNode, d.Status.EndCalls, d.Status.Force = "worker-a", 1, true
	d.Status.Relays = []v1alpha1.AskedRelay{{RelayEpoch: "re-1", EndCalls: 2, Report: v1alpha1.EndCallsStatus{EndCalls: 2,
		Epoch: "00112233445566778899aabbccddeeff", Result: "Done", Ended: 1, Time: "2026-12-12T00:00:00Z"}}, {RelayEpoch: "re-2", Force: true}}
	d.Status.Conditions = []metav1.Condition{{Type: "Accepted", Status: metav1.ConditionTrue,
		LastTransitionTime: metav1.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), Reason: "Managed"}}
	allowed(t, e.Admin(), http.MethodPut, path+"/status", &d)
	var got v1alpha1.RelayDrain
	fromObject(t, getObject(t, e.Admin(), path), &got)
	if got.Spec != d.Spec || !equality.Semantic.DeepEqual(got.Status, d.Status) {
		t.Errorf("read back %+v %+v, want %+v %+v", got.Spec, got.Status, d.Spec, d.Status)
	}
	for msg, change := range map[string]func(*v1alpha1.RelayDrain){
		"spec.target never changes":               func(d *v1alpha1.RelayDrain) { d.Spec.Target.Relay.UID = "v" },
		"spec.endCalls only grows":                func(d *v1alpha1.RelayDrain) { d.Spec.EndCalls = 0 },
		"spec.force only goes from false to true": func(d *v1alpha1.RelayDrain) { d.Spec.Force = false },
		"spec.requester never changes":            func(d *v1alpha1.RelayDrain) { d.Spec.Requester = "other" },
	} {
		c := got
		change(&c)
		denied(t, e.Admin(), http.MethodPut, path, &c, msg)
	}
}

func TestRelayDrainWriters(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	list := collection("dra.voip/v1alpha1", "RelayDrain", "")
	admin, ctl := kubeadmAdmin(e), ctlClient(e)
	other := e.As("other", []string{adminGroup}, nil)
	const create = "only an administrator creates or deletes a RelayDrain"
	untilDenied(t, e.As(ctlUser, []string{"system:masters"}, nil), http.MethodPost, list, relayDrain("d", ctlUser, "worker-a"), create)
	denied(t, admin, http.MethodPost, list, relayDrain("d", "other", "worker-a"), "spec.requester is the user who creates the RelayDrain")
	allowed(t, admin, http.MethodPost, list, relayDrain("d", "kubernetes-admin", "worker-a"))

	path := list + "/d"
	var d v1alpha1.RelayDrain
	fromObject(t, getObject(t, admin, path), &d)
	d.Spec.EndCalls = 1
	denied(t, e.As(ctlUser, []string{"system:masters"}, nil), http.MethodPut, path, &d, "only an administrator changes the spec of a RelayDrain")
	// Another administrator may end the calls of the same request.
	allowed(t, other, http.MethodPut, path, &d)

	fromObject(t, getObject(t, admin, path), &d)
	d.Status.Conditions = []metav1.Condition{{Type: "Accepted", Status: metav1.ConditionTrue,
		LastTransitionTime: metav1.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), Reason: "Managed"}}
	denied(t, admin, http.MethodPut, path+"/status", &d, "only voip-controller writes the status of a RelayDrain")
	allowed(t, ctl, http.MethodPut, path+"/status", &d)
	if code, body := ctl.Do(t, http.MethodPut, path, &d); code != http.StatusForbidden {
		t.Errorf("voip-controller updates a RelayDrain: %d %s, want 403", code, body)
	}
	denied(t, e.As(ctlUser, []string{"system:masters"}, nil), http.MethodDelete, path, nil, create)
	allowed(t, other, http.MethodDelete, path, nil)
}
