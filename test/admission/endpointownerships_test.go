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
	"slices"
	"testing"
)

// endpointOwnership returns a record of node, enrolled, without blocks.
func endpointOwnership(node string) map[string]any {
	return map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "EndpointOwnership",
		"metadata": map[string]any{"name": "demo.192.0.2.10", "finalizers": []any{"dra.voip/endpoint-ownership"}},
		"spec": map[string]any{"realm": "demo", "localIP": "192.0.2.10", "ipFamily": "IPv4", "blocks": []any{},
			"owners": []any{owner(node, 1, "enroll")}}}
}

func owner(node string, incarnation int, reason string) map[string]any {
	o := map[string]any{"machineUUID": "4c4c4544-0000-1000-8000-000000000001", "nodeName": node,
		"incarnation": incarnation, "reason": reason, "at": "2026-12-09T00:00:00Z"}
	if reason == "transfer" {
		o["fencingRef"] = "fence-1"
	}
	return o
}

// getObject returns the object at path.
func getObject(t *testing.T, c *client, path string) map[string]any {
	t.Helper()
	code, body := c.Do(t, http.MethodGet, path, nil)
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); code != http.StatusOK || err != nil {
		t.Fatalf("GET %s: %d %s", path, code, body)
	}
	return obj
}

// dropCRDRule removes the validation rule with message msg from the CRD
// name, so that a policy that repeats the rule is what denies a request.
func dropCRDRule(t *testing.T, e *env, name, msg string) {
	t.Helper()
	path := "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/" + name
	crd := getObject(t, e.Admin(), path)
	dropped := 0
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if rules, ok := v["x-kubernetes-validations"].([]any); ok {
				n := len(rules)
				v["x-kubernetes-validations"] = slices.DeleteFunc(rules, func(r any) bool { return r.(map[string]any)["message"] == msg })
				dropped += n - len(v["x-kubernetes-validations"].([]any))
			}
			for _, x := range v {
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(crd["spec"])
	if dropped != 1 {
		t.Fatalf("CRD %s has %d rules with message %q, want 1", name, dropped, msg)
	}
	if code, body := e.Admin().Do(t, http.MethodPut, path, crd); code != http.StatusOK {
		t.Fatalf("PUT %s: %d %s", path, code, body)
	}
}

func TestEOWriters(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	const onlyAdmin = "only an administrator creates or updates an EndpointOwnership"
	admin, masters := kubeadmAdmin(e), e.Admin()
	eo := endpointOwnership("worker-a")
	list := collection("dra.voip/v1alpha1", "EndpointOwnership", "")
	path := objectPath(eo)

	// A member of system:masters passes RBAC but is not an administrator.
	untilDenied(t, masters, http.MethodPost, list, eo, onlyAdmin)
	noFinalizer := endpointOwnership("worker-a")
	delete(noFinalizer["metadata"].(map[string]any), "finalizers")
	denied(t, admin, http.MethodPost, list, noFinalizer, "an EndpointOwnership keeps its finalizer")
	allowed(t, admin, http.MethodPost, list, eo)

	transfer := getObject(t, admin, path)
	spec := transfer["spec"].(map[string]any)
	spec["owners"] = append(spec["owners"].([]any), owner("worker-b", 2, "transfer"))
	denied(t, masters, http.MethodPut, path, transfer, onlyAdmin)
	transfer["metadata"].(map[string]any)["finalizers"] = []any{}
	denied(t, admin, http.MethodPut, path, transfer, "an EndpointOwnership keeps its finalizer")
	transfer["metadata"].(map[string]any)["finalizers"] = []any{"dra.voip/endpoint-ownership"}
	allowed(t, admin, http.MethodPut, path, transfer)

	// The CRD keeps owners append-only too; without its rule, the policy
	// still does.
	dropCRDRule(t, e, "endpointownerships.dra.voip", "owners can only be appended")
	replaced := getObject(t, admin, path)
	replaced["spec"].(map[string]any)["owners"] = []any{owner("worker-c", 1, "enroll")}
	untilDenied(t, admin, http.MethodPut, path, replaced, "denied request: owners can only be appended")

	for _, c := range []*client{admin, masters} {
		denied(t, c, http.MethodDelete, path, nil, "no one deletes an EndpointOwnership")
	}
}
