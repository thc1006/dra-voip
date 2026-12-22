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

func TestDeviceTaintRuleDenied(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	rule := func(name string, selector map[string]any) map[string]any {
		return map[string]any{"apiVersion": "resource.k8s.io/v1", "kind": "DeviceTaintRule", "metadata": map[string]any{"name": name},
			"spec": map[string]any{"deviceSelector": selector, "taint": map[string]any{"key": "k", "effect": "NoExecute"}}}
	}
	list := collection("resource.k8s.io/v1", "DeviceTaintRule", "")
	const msg = "a DeviceTaintRule selects a driver, other than dra.voip"
	untilDenied(t, kubeadmAdmin(e), http.MethodPost, list, rule("r", map[string]any{"driver": "dra.voip"}), msg)
	denied(t, kubeadmAdmin(e), http.MethodPost, list, rule("r", nil), msg)
	// Both select the devices of every driver.
	denied(t, kubeadmAdmin(e), http.MethodPost, list, rule("r", map[string]any{}), msg)
	denied(t, kubeadmAdmin(e), http.MethodPost, list, rule("r", map[string]any{"all": true}), msg)
	denied(t, e.Admin(), http.MethodPost, list, rule("r", map[string]any{"pool": "worker-a"}), msg)
	allowed(t, kubeadmAdmin(e), http.MethodPost, list, rule("r", map[string]any{"driver": "gpu.example.com"}))
	// A cluster may serve resource.k8s.io/v1beta2 too.
	beta := rule("b", nil)
	beta["apiVersion"] = "resource.k8s.io/v1beta2"
	denied(t, kubeadmAdmin(e), http.MethodPost, collection("resource.k8s.io/v1beta2", "DeviceTaintRule", ""), beta, msg)
	other := getObject(t, kubeadmAdmin(e), list+"/r")
	other["spec"].(map[string]any)["deviceSelector"] = map[string]any{"driver": "dra.voip"}
	denied(t, kubeadmAdmin(e), http.MethodPut, list+"/r", other, msg)
}

func TestPSALabelAdminOnly(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	const msg = "only an administrator sets or changes a namespace's pod-security.kubernetes.io labels"
	ns := func(name string, labels map[string]any) map[string]any {
		return map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": name, "labels": labels}}
	}
	list := collection("v1", "Namespace", "")
	enforce := map[string]any{"pod-security.kubernetes.io/enforce": "privileged"}
	untilDenied(t, e.Admin(), http.MethodPost, list, ns("x", enforce), msg)
	allowed(t, kubeadmAdmin(e), http.MethodPost, list, ns("x", enforce))
	allowed(t, e.Admin(), http.MethodPost, list, ns("y", map[string]any{"team": "a"}))
	for _, labels := range []map[string]any{
		{"pod-security.kubernetes.io/enforce": "baseline"},
		{},
		{"pod-security.kubernetes.io/enforce": "privileged", "pod-security.kubernetes.io/warn": "baseline"},
	} {
		denied(t, e.Admin(), http.MethodPut, list+"/x", ns("x", labels), msg)
	}
	for _, sub := range []string{"/status", "/finalize"} {
		denied(t, e.Admin(), http.MethodPut, list+"/x"+sub, ns("x", map[string]any{}), msg)
	}
	allowed(t, e.Admin(), http.MethodPut, list+"/x", ns("x", map[string]any{"pod-security.kubernetes.io/enforce": "privileged", "team": "b"}))
	allowed(t, kubeadmAdmin(e), http.MethodPut, list+"/x", ns("x", nil))
}

func TestSystemNamespaceRunAsUser(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	const msg = "every container in dra-voip-system sets runAsUser, and not to 10001"
	list := collection("v1", "Pod", system)
	user := func(uid int) map[string]any { return map[string]any{"runAsUser": uid} }
	// p returns a Pod with the given user, nil for none, for the Pod, its
	// container and an init container.
	p := func(podUser, cUser, initUser map[string]any) map[string]any {
		obj := pod(system, "p")
		spec := obj["spec"].(map[string]any)
		if podUser != nil {
			spec["securityContext"] = podUser
		}
		if cUser != nil {
			spec["containers"].([]any)[0].(map[string]any)["securityContext"] = cUser
		}
		if initUser != nil {
			spec["initContainers"] = []any{map[string]any{"name": "i", "image": "busybox", "securityContext": initUser}}
		}
		return obj
	}
	untilDenied(t, kubeadmAdmin(e), http.MethodPost, list, p(nil, nil, nil), msg)
	for _, obj := range []map[string]any{
		p(user(10001), nil, nil),
		p(user(0), user(10001), nil),
		p(nil, user(0), map[string]any{}),
		p(nil, user(0), user(10001)),
	} {
		denied(t, kubeadmAdmin(e), http.MethodPost, list+"?dryRun=All", obj, msg)
	}
	for _, obj := range []map[string]any{p(user(0), nil, nil), p(nil, user(65532), user(0)), p(user(10001), user(0), user(0))} {
		allowed(t, kubeadmAdmin(e), http.MethodPost, list+"?dryRun=All", obj)
	}
	allowed(t, kubeadmAdmin(e), http.MethodPost, list, p(user(0), nil, nil))
	path := list + "/p"
	debug := getObject(t, kubeadmAdmin(e), path)
	debug["spec"].(map[string]any)["ephemeralContainers"] = []any{map[string]any{"name": "d", "image": "busybox", "securityContext": user(10001)}}
	denied(t, kubeadmAdmin(e), http.MethodPut, path+"/ephemeralcontainers", debug, msg)
	// The chart's own Pods.
	for _, w := range []string{"daemonsets/dra-voip-node", "deployments/voip-controller"} {
		tmpl := getObject(t, e.Admin(), "/apis/apps/v1/namespaces/"+system+"/"+w)["spec"].(map[string]any)["template"].(map[string]any)
		obj := map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "chart", "namespace": system}, "spec": tmpl["spec"]}
		allowed(t, kubeadmAdmin(e), http.MethodPost, list+"?dryRun=All", obj)
	}
	// The other namespaces are not covered.
	allowed(t, kubeadmAdmin(e), http.MethodPost, collection("v1", "Pod", unmanaged), pod(unmanaged, "p"))
}

// With witness source kamailio the rule covers Kamailio's namespace too,
// and the chart's Kamailio Pod passes it.
func TestKamailioNamespaceRunAsUser(t *testing.T) {
	e := startEnv(t)
	install(t, e, withKamailio...)
	const msg = "every container in dra-voip-system and kamailio sets runAsUser, and not to 10001"
	list := collection("v1", "Pod", kamailioNS)
	relayUser := pod(kamailioNS, "p")
	relayUser["spec"].(map[string]any)["securityContext"] = map[string]any{"runAsUser": 10001}
	untilDenied(t, kubeadmAdmin(e), http.MethodPost, list+"?dryRun=All", relayUser, msg)
	denied(t, kubeadmAdmin(e), http.MethodPost, list+"?dryRun=All", pod(kamailioNS, "p"), msg)
	tmpl := getObject(t, e.Admin(), "/apis/apps/v1/namespaces/"+kamailioNS+"/deployments/kamailio")["spec"].(map[string]any)["template"].(map[string]any)
	obj := map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "chart", "namespace": kamailioNS}, "spec": tmpl["spec"]}
	allowed(t, kubeadmAdmin(e), http.MethodPost, list+"?dryRun=All", obj)
}

// Outside the relay namespaces no new Pod on the host network sets the
// relays' user; a container's own user counts over the Pod's.
func TestHostNetworkUser(t *testing.T) {
	e := startEnv(t)
	mustCreate(t, e.Admin(), map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "before"}})
	mustCreate(t, e.Admin(), map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": map[string]any{"name": "default", "namespace": "before"}})
	old := pod("before", "old")
	old["spec"].(map[string]any)["hostNetwork"] = true
	old["spec"].(map[string]any)["securityContext"] = map[string]any{"runAsUser": 10001}
	old["metadata"].(map[string]any)["finalizers"] = []any{"example.com/hold"}
	mustCreate(t, e.Admin(), old)
	user := func(uid int) map[string]any { return map[string]any{"runAsUser": uid} }
	// withDebug returns the old Pod with one more debug container, of the
	// Pod's user if ctx is empty.
	withDebug := func(name string, ctx map[string]any) map[string]any {
		obj := getObject(t, e.Admin(), objectPath(old))
		spec := obj["spec"].(map[string]any)
		has, _ := spec["ephemeralContainers"].([]any)
		spec["ephemeralContainers"] = append(has, map[string]any{"name": name, "image": "busybox", "securityContext": ctx})
		return obj
	}
	allowed(t, e.Admin(), http.MethodPut, objectPath(old)+"/ephemeralcontainers", withDebug("first", map[string]any{}))
	install(t, e)
	const msg = "outside the relay namespaces no Pod on the host network runs as 10001"
	list := collection("v1", "Pod", unmanaged)
	// p returns a Pod on the host network, or off it, with the given user,
	// nil for none, for the Pod, its container and an init container.
	p := func(host bool, podUser, cUser, initUser map[string]any) map[string]any {
		obj := pod(unmanaged, "p")
		spec := obj["spec"].(map[string]any)
		spec["hostNetwork"] = host
		if podUser != nil {
			spec["securityContext"] = podUser
		}
		if cUser != nil {
			spec["containers"].([]any)[0].(map[string]any)["securityContext"] = cUser
		}
		if initUser != nil {
			spec["initContainers"] = []any{map[string]any{"name": "i", "image": "busybox", "securityContext": initUser}}
		}
		return obj
	}
	untilDenied(t, kubeadmAdmin(e), http.MethodPost, list+"?dryRun=All", p(true, user(10001), nil, nil), msg)
	for _, obj := range []map[string]any{
		p(true, user(0), user(10001), nil),
		p(true, nil, nil, user(10001)),
		p(true, user(10001), user(0), map[string]any{}),
	} {
		denied(t, kubeadmAdmin(e), http.MethodPost, list+"?dryRun=All", obj, msg)
	}
	for _, obj := range []map[string]any{
		p(false, user(10001), nil, nil),
		p(true, nil, nil, nil),
		p(true, user(10001), user(0), user(0)),
	} {
		allowed(t, kubeadmAdmin(e), http.MethodPost, list+"?dryRun=All", obj)
	}
	allowed(t, kubeadmAdmin(e), http.MethodPost, list, p(true, user(0), nil, nil))
	path := list + "/p"
	debug := getObject(t, kubeadmAdmin(e), path)
	debug["spec"].(map[string]any)["ephemeralContainers"] = []any{map[string]any{"name": "d", "image": "busybox", "securityContext": user(10001)}}
	denied(t, kubeadmAdmin(e), http.MethodPut, path+"/ephemeralcontainers", debug, msg)
	// A Pod from before the policy still gives up its finalizer.
	old = getObject(t, kubeadmAdmin(e), objectPath(old))
	delete(old["metadata"].(map[string]any), "finalizers")
	allowed(t, kubeadmAdmin(e), http.MethodPut, objectPath(old), old)
	// Beside its debug container of 10001 it takes one of another user, but
	// no other of 10001.
	denied(t, kubeadmAdmin(e), http.MethodPut, objectPath(old)+"/ephemeralcontainers", withDebug("d", user(10001)), msg)
	denied(t, kubeadmAdmin(e), http.MethodPut, objectPath(old)+"/ephemeralcontainers", withDebug("d", map[string]any{}), msg)
	allowed(t, kubeadmAdmin(e), http.MethodPut, objectPath(old)+"/ephemeralcontainers", withDebug("d", user(0)))
	// A relay Pod in a relay namespace still runs.
	allowed(t, ctlClient(e), http.MethodPost, collection("v1", "Pod", managed)+"?dryRun=All", relayPod(t, managed, nil))
}
