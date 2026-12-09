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
)

// claim returns a Claim in ns of class as the resource claim controller
// makes it for a Pod's claim template.
func claim(ns, class string) map[string]any {
	return map[string]any{"apiVersion": "resource.k8s.io/v1", "kind": "ResourceClaim",
		"metadata": map[string]any{"generateName": "relay-1-endpoint-", "namespace": ns,
			"annotations": map[string]any{"resource.kubernetes.io/pod-claim-name": "endpoint"},
			"ownerReferences": []any{map[string]any{"apiVersion": "v1", "kind": "Pod", "name": "relay-1",
				"uid": "0b7d5c4e-8a49-4c51-9f0d-3e2a1b6c7d8e", "controller": true, "blockOwnerDeletion": true}}},
		"spec": map[string]any{"devices": map[string]any{"requests": []any{
			map[string]any{"name": "endpoint", "exactly": map[string]any{"deviceClassName": class}}}}}}
}

func TestClaimAdmission(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	rcc := e.As("system:serviceaccount:kube-system:resource-claim-controller", []string{"system:masters"}, nil)
	list := collection("resource.k8s.io/v1", "ResourceClaim", managed)
	const onlyRCC = "only the resource claim controller creates a Claim of the class dra.voip"

	untilDenied(t, kubeadmAdmin(e), http.MethodPost, list, claim(managed, "dra.voip"), onlyRCC)
	denied(t, e.As("system:kube-scheduler", []string{"system:masters"}, nil), http.MethodPost, list, claim(managed, "dra.voip"), onlyRCC)
	allowed(t, rcc, http.MethodPost, list, claim(managed, "dra.voip"))
	denied(t, rcc, http.MethodPost, collection("resource.k8s.io/v1", "ResourceClaim", unmanaged), claim(unmanaged, "dra.voip"),
		"a Claim of the class dra.voip is only in a relay namespace")

	firstAvailable := claim(managed, "gpu")
	firstAvailable["spec"] = map[string]any{"devices": map[string]any{"requests": []any{map[string]any{"name": "endpoint",
		"firstAvailable": []any{map[string]any{"name": "a", "deviceClassName": "gpu"}, map[string]any{"name": "b", "deviceClassName": "dra.voip"}}}}}}
	denied(t, kubeadmAdmin(e), http.MethodPost, list, firstAvailable, onlyRCC)
	const owned = "a Claim of the class dra.voip has the annotation resource.kubernetes.io/pod-claim-name and its Pod"
	for _, drop := range []string{"annotations", "ownerReferences"} {
		c := claim(managed, "dra.voip")
		delete(c["metadata"].(map[string]any), drop)
		denied(t, rcc, http.MethodPost, list, c, owned)
	}
	// A v1beta1 request names the class without exactly.
	beta := claim(unmanaged, "dra.voip")
	beta["apiVersion"] = "resource.k8s.io/v1beta1"
	beta["spec"] = map[string]any{"devices": map[string]any{"requests": []any{map[string]any{"name": "endpoint", "deviceClassName": "dra.voip"}}}}
	denied(t, kubeadmAdmin(e), http.MethodPost, collection("resource.k8s.io/v1beta1", "ResourceClaim", unmanaged), beta, onlyRCC)
	// Claims of other classes, or without devices, are not covered.
	allowed(t, kubeadmAdmin(e), http.MethodPost, list, claim(managed, "gpu"))
	empty := claim(unmanaged, "gpu")
	empty["spec"] = map[string]any{}
	allowed(t, kubeadmAdmin(e), http.MethodPost, collection("resource.k8s.io/v1", "ResourceClaim", unmanaged), empty)
}

func TestExtendedResourceDenied(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	const msg = "no container requests deviceclass.resource.kubernetes.io/dra.voip"
	limits := map[string]any{"limits": map[string]any{"deviceclass.resource.kubernetes.io/dra.voip": "1"}}
	p := pod(unmanaged, "p")
	spec := p["spec"].(map[string]any)
	spec["containers"].([]any)[0].(map[string]any)["resources"] = limits
	list := collection("v1", "Pod", unmanaged)
	untilDenied(t, kubeadmAdmin(e), http.MethodPost, list, p, msg)
	delete(spec["containers"].([]any)[0].(map[string]any), "resources")
	spec["initContainers"] = []any{map[string]any{"name": "i", "image": "busybox", "resources": limits}}
	denied(t, e.Admin(), http.MethodPost, list, p, msg)
	delete(spec, "initContainers")
	spec["containers"].([]any)[0].(map[string]any)["resources"] = map[string]any{"limits": map[string]any{"example.com/other": "1"}}
	allowed(t, kubeadmAdmin(e), http.MethodPost, list, p)
}

func TestTemplateAdmission(t *testing.T) {
	e := startEnv(t)
	install(t, e, withRelayImage...)
	admin, ctl := kubeadmAdmin(e), ctlClient(e)
	// template returns the relay's claim template in ns with request.
	template := func(ns string, request map[string]any) map[string]any {
		request["name"] = "endpoint"
		return map[string]any{"apiVersion": "resource.k8s.io/v1", "kind": "ResourceClaimTemplate",
			"metadata": map[string]any{"name": "relay-endpoint", "namespace": ns},
			"spec":     map[string]any{"spec": map[string]any{"devices": map[string]any{"requests": []any{request}}}}}
	}
	exactly := func(extra map[string]any) map[string]any {
		r := map[string]any{"deviceClassName": "dra.voip"}
		for k, v := range extra {
			r[k] = v
		}
		return map[string]any{"exactly": r}
	}
	toleration := []any{map[string]any{"key": "dra.voip/state", "operator": "Exists"}}
	list := func(ns string) string {
		return collection("resource.k8s.io/v1", "ResourceClaimTemplate", ns) + "?dryRun=All"
	}
	const plain = "a request of the class dra.voip has no tolerations and no adminAccess"

	untilDenied(t, admin, http.MethodPost, list(unmanaged), template(unmanaged, exactly(nil)), "a claim template of the class dra.voip is only in a relay namespace")
	for _, r := range []map[string]any{
		exactly(map[string]any{"tolerations": toleration}),
		{"firstAvailable": []any{map[string]any{"name": "a", "deviceClassName": "dra.voip", "tolerations": toleration}}},
	} {
		denied(t, ctl, http.MethodPost, list(managed), template(managed, r), plain)
	}
	// The API takes adminAccess only in a namespace with this label.
	ns := getObject(t, admin, collection("v1", "Namespace", "")+"/"+managed)
	ns["metadata"].(map[string]any)["labels"] = map[string]any{"resource.kubernetes.io/admin-access": "true"}
	allowed(t, admin, http.MethodPut, collection("v1", "Namespace", "")+"/"+managed, ns)
	denied(t, ctl, http.MethodPost, list(managed), template(managed, exactly(map[string]any{"adminAccess": true})), plain)
	allowed(t, ctl, http.MethodPost, list(managed), template(managed, exactly(nil)))
	// Only voip-controller creates one; a template of another class is
	// not the chart's.
	denied(t, admin, http.MethodPost, list(managed), template(managed, exactly(nil)), "only voip-controller creates claim templates of the class dra.voip")
	allowed(t, admin, http.MethodPost, list(managed), template(managed, map[string]any{"exactly": map[string]any{"deviceClassName": "other"}}))
	// A v1beta1 request names the class without exactly.
	beta := template(unmanaged, map[string]any{"deviceClassName": "dra.voip"})
	beta["apiVersion"] = "resource.k8s.io/v1beta1"
	denied(t, admin, http.MethodPost, collection("resource.k8s.io/v1beta1", "ResourceClaimTemplate", unmanaged)+"?dryRun=All", beta,
		"a claim template of the class dra.voip is only in a relay namespace")
	// Other classes, and templates without devices, are not covered.
	allowed(t, admin, http.MethodPost, list(unmanaged), template(unmanaged, map[string]any{"exactly": map[string]any{
		"deviceClassName": "gpu", "tolerations": toleration}}))
	empty := template(unmanaged, map[string]any{})
	empty["spec"] = map[string]any{"spec": map[string]any{}}
	allowed(t, admin, http.MethodPost, list(unmanaged), empty)
}
