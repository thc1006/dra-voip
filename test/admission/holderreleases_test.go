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
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func TestHolderReleaseWriters(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	// system:masters stands in for the RBAC that no identity has yet.
	nodeA, nodeB := nodeAs(e, "worker-a", "system:masters"), nodeAs(e, "worker-b", "system:masters")
	ctl, admin := e.As(ctlUser, []string{"system:masters"}, nil), kubeadmAdmin(e)
	list := collection("dra.voip/v1alpha1", "HolderRelease", "")
	hr := map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "HolderRelease", "metadata": map[string]any{"name": "hr-1"},
		"spec": map[string]any{"node": "worker-a", "block": "ep-" + strings.Repeat("0", 24), "claimUID": "c"}}
	path := objectPath(hr)
	get := func() *v1alpha1.HolderRelease {
		code, body := admin.Do(t, http.MethodGet, path, nil)
		var h v1alpha1.HolderRelease
		if err := json.Unmarshal(body, &h); code != http.StatusOK || err != nil {
			t.Fatalf("GET %s: %d %s", path, code, body)
		}
		return &h
	}
	const create = "only an administrator creates or deletes a HolderRelease"
	untilDenied(t, nodeA, http.MethodPost, list, hr, create)
	denied(t, ctl, http.MethodPost, list, hr, create)
	allowed(t, admin, http.MethodPost, list, hr)
	want := v1alpha1.HolderReleaseSpec{Node: "worker-a", Block: "ep-" + strings.Repeat("0", 24), ClaimUID: "c"}
	if h := get(); h.Spec != want || h.Status != (v1alpha1.HolderReleaseStatus{}) {
		t.Errorf("read back spec %+v status %+v, want spec %+v and no status", h.Spec, h.Status, want)
	}

	moved := getObject(t, admin, path)
	moved["spec"].(map[string]any)["node"] = "worker-b"
	denied(t, admin, http.MethodPut, path, moved, "the spec of a HolderRelease never changes")

	const status = "only the dra-voip-node of spec.node writes the status of a HolderRelease"
	h := get()
	h.Status.Result = "Cleared"
	for _, c := range []*client{nodeB, ctl, admin} {
		denied(t, c, http.MethodPut, path+"/status", h, status)
	}
	allowed(t, nodeA, http.MethodPut, path+"/status", h)
	h = get()
	h.Status = v1alpha1.HolderReleaseStatus{Result: "Refused", Reason: "the claim is still in the API"}
	allowed(t, nodeA, http.MethodPut, path+"/status", h)
	if got := get().Status; got != h.Status {
		t.Errorf("status read back %+v, want %+v", got, h.Status)
	}

	for _, c := range []*client{nodeA, ctl} {
		denied(t, c, http.MethodDelete, path, nil, create)
	}
	allowed(t, admin, http.MethodDelete, path, nil)
}
