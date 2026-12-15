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
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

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
