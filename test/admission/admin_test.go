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
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// binding binds the ClusterRole dra-voip-admin to subject, cluster-wide or,
// with ns, in one namespace.
func binding(kind, subject, ns string) map[string]any {
	b := map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding",
		"metadata": map[string]any{"name": "dra-voip-admin-" + strings.ToLower(subject)},
		"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "dra-voip-admin"},
		"subjects": []any{map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": kind, "name": subject}}}
	if ns != "" {
		b["kind"] = "RoleBinding"
		b["metadata"].(map[string]any)["namespace"] = ns
	}
	return b
}

// An adminGroup that is not cluster-admin works with dra-voip-admin bound
// to it by a ClusterRoleBinding, and RBAC and the policies stay separate.
func TestRestrictedAdmin(t *testing.T) {
	e := startEnv(t)
	install(t, e, "--set", "adminGroup=ops")
	mustCreate(t, e.Admin(), binding("Group", "ops", ""))
	mustCreate(t, e.Admin(), binding("User", "bound", ""))
	mustCreate(t, e.Admin(), binding("User", "local", managed))
	ops, bound, local := e.As("oncall", []string{"ops"}, nil), e.As("bound", nil, nil), e.As("local", nil, nil)
	sets := collection("dra.voip/v1alpha1", "SetAuthority", "")
	untilAuthorized(t, ops, sets)
	untilAuthorized(t, bound, sets)
	// local's list below must be refused with its RoleBinding in effect.
	untilAuthorized(t, local, collection("v1", "Pod", managed))

	allowed(t, ops, http.MethodPost, sets, setAuthority("set-1"))
	for _, p := range []string{sets, sets + "/set-1", sets + "?watch=true&fieldSelector=metadata.name%3Dset-1&timeoutSeconds=1"} {
		allowed(t, ops, http.MethodGet, p, nil)
	}
	if code, body := local.Do(t, http.MethodGet, sets, nil); code != http.StatusForbidden {
		t.Errorf("list SetAuthorities through a RoleBinding: %d %s, want 403", code, body)
	}
	set := getObject(t, ops, sets+"/set-1")
	set["status"] = map[string]any{"term": 1, "revision": 1, "incarnation": "t", "readBack": "Matched", "time": "2026-12-12T00:00:00Z"}
	if code, body := ops.Do(t, http.MethodPut, sets+"/set-1/status", set); code != http.StatusForbidden {
		t.Errorf("write a SetAuthority's status: %d %s, want 403", code, body)
	}
	set = getObject(t, ops, sets+"/set-1")
	spec := set["spec"].(map[string]any)
	spec["candidate"], spec["revision"] = true, 2
	denied(t, ops, http.MethodPut, sets+"/set-1", set, "only voip-controller writes")

	releases := collection("dra.voip/v1alpha1", "HolderRelease", "")
	hr := map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "HolderRelease", "metadata": map[string]any{"name": "hr-1"},
		"spec": map[string]any{"node": "worker-a", "block": "ep-" + strings.Repeat("0", 24), "claimUID": "c"}}
	denied(t, bound, http.MethodPost, releases, hr, "only an administrator creates or deletes a HolderRelease")
	allowed(t, ops, http.MethodPost, releases, hr)
	hr = getObject(t, ops, releases+"/hr-1")
	hr["status"] = map[string]any{"result": "Cleared"}
	if code, body := ops.Do(t, http.MethodPut, releases+"/hr-1/status", hr); code != http.StatusForbidden {
		t.Errorf("write a HolderRelease's status: %d %s, want 403", code, body)
	}
	allowed(t, ops, http.MethodDelete, releases+"/hr-1", nil)

	// The administrator reads the ControlTerm but does not write the term.
	ct := controlTerm(1)
	mustCreate(t, e.Admin(), ct)
	path := objectPath(ct)
	obj := getObject(t, ops, path)
	obj["spec"].(map[string]any)["term"] = 2
	untilDenied(t, ops, http.MethodPut, path, obj, "only voip-controller changes spec.term")
}

// The recovery request of docs/operations.md works for adminGroup with
// only dra-voip-admin bound: a get of the ControlTerm by name, then a PUT
// of the object read with spec.recovery set, as kubectl replace sends it.
func TestRestrictedAdminRecovery(t *testing.T) {
	e := startEnv(t)
	install(t, e, "--set", "adminGroup=ops")
	mustCreate(t, e.Admin(), binding("Group", "ops", ""))
	ops := e.As("oncall", []string{"ops"}, nil)
	ct := controlTerm(3)
	mustCreate(t, e.Admin(), ct)
	path := objectPath(ct)
	untilAuthorized(t, ops, path)

	obj := getObject(t, ops, path)
	spec := obj["spec"].(map[string]any)
	spec["recovery"] = map[string]any{"term": spec["term"], "nonce": "20261224T000000Z"}
	allowed(t, ops, http.MethodPut, path, obj)
	// The object changed since obj was read.
	if code, body := ops.Do(t, http.MethodPut, path, obj); code != http.StatusConflict {
		t.Errorf("PUT of a stale read: %d %s, want 409", code, body)
	}
	var got v1alpha1.ControlTerm
	fromObject(t, getObject(t, ops, path), &got)
	if want := (v1alpha1.Recovery{Term: 3, Nonce: "20261224T000000Z"}); got.Spec.Recovery != want {
		t.Errorf("spec.recovery = %+v, want %+v", got.Spec.Recovery, want)
	}
}

// dra-voip-plan reenroll works for adminGroup with both dra-voip-admin roles
// bound: it reads the node's report in namespace default.
func TestRestrictedAdminReenroll(t *testing.T) {
	e := startEnv(t)
	install(t, e, "--set", "adminGroup=ops")
	mustCreate(t, e.Admin(), binding("Group", "ops", ""))
	events := binding("Group", "ops", "default")
	events["roleRef"].(map[string]any)["kind"] = "Role"
	mustCreate(t, e.Admin(), events)
	ops := e.As("oncall", []string{"ops"}, nil)
	untilAuthorized(t, ops, collection("v1", "Event", "default"))

	const uuid = "4c4c4544-0000-1000-8000-000000000001" // owner()'s machine
	mustCreate(t, e.Admin(), map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": "worker-a"},
		"status": map[string]any{"nodeInfo": map[string]any{"systemUUID": uuid}}})
	mustCreate(t, ops, endpointOwnership("worker-a"))
	mustCreate(t, nodeAs(e, "worker-a"), map[string]any{"apiVersion": "v1", "kind": "Event",
		"metadata":       map[string]any{"name": "worker-a.reenroll", "namespace": "default"},
		"involvedObject": map[string]any{"kind": "Node", "name": "worker-a"}, "source": map[string]any{"component": "dra-voip-node"},
		"reason": endpoint.ReenrollReason, "message": endpoint.ReenrollReport("demo.192.0.2.10", uuid, 2)})

	cfg := &rest.Config{Host: e.url, Transport: e.admin.Transport, Impersonate: rest.ImpersonationConfig{UserName: "oncall", Groups: []string{"ops"}}}
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	eos, err := kube.NewEO(cfg)
	if err != nil {
		t.Fatal(err)
	}
	o := plan.ReenrollOptions{Realm: "demo", LocalIP: "192.0.2.10", Node: "worker-a", MachineUUID: uuid, Incarnation: 2}
	if a, err := plan.Reenroll(t.Context(), plan.NewClient(kc, eos, nil), o); err != nil || !a.Appended {
		t.Fatalf("Reenroll: %+v, %v; want the owner appended", a, err)
	}
}
