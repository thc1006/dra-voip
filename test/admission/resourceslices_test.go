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
	"cmp"
	"net/http"
	"testing"
)

// slice returns a ResourceSlice of driver named name, for node in the pool
// of its name or, without one, for all nodes in the pool name.
func slice(name, driver, node string) map[string]any {
	spec := map[string]any{"driver": driver, "pool": map[string]any{"name": cmp.Or(node, name), "generation": 1, "resourceSliceCount": 1}}
	if node != "" {
		spec["nodeName"] = node
	} else {
		spec["allNodes"] = true
	}
	return map[string]any{"apiVersion": "resource.k8s.io/v1", "kind": "ResourceSlice", "metadata": map[string]any{"name": name}, "spec": spec}
}

func TestSliceWriters(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	nodeA, nodeB := nodeAs(e, "worker-a"), nodeAs(e, "worker-b")
	list := collection("resource.k8s.io/v1", "ResourceSlice", "")
	const (
		own     = "dra-voip-node writes the dra.voip ResourceSlices of its own node only"
		deletes = "only the dra-voip-node or kubelet of its node, or the garbage collector, deletes a dra.voip ResourceSlice"
	)
	a := slice("a", "dra.voip", "worker-a")

	untilDenied(t, nodeB, http.MethodPost, list, a, own)
	for _, s := range []map[string]any{slice("all", "dra.voip", ""), slice("b", "dra.voip", "")} {
		denied(t, nodeA, http.MethodPost, list, s, own)
	}
	denied(t, kubeadmAdmin(e), http.MethodPost, list, a, own)
	// A cluster may serve resource.k8s.io/v1beta2 too.
	beta := slice("a", "dra.voip", "worker-a")
	beta["apiVersion"] = "resource.k8s.io/v1beta2"
	denied(t, nodeB, http.MethodPost, collection("resource.k8s.io/v1beta2", "ResourceSlice", ""), beta, own)
	skip := slice("a", "dra.voip", "worker-a")
	skip["spec"].(map[string]any)["skipNodeOperations"] = []any{"*"}
	denied(t, nodeA, http.MethodPost, list, skip, "a dra.voip ResourceSlice has no skipNodeOperations")
	pool := slice("a", "dra.voip", "worker-a")
	pool["spec"].(map[string]any)["pool"].(map[string]any)["name"] = "worker-a-x"
	denied(t, nodeA, http.MethodPost, list, pool, "a dra.voip ResourceSlice is in the pool named after its node")
	allowed(t, nodeA, http.MethodPost, list, a)
	// Another driver's slices are covered only for dra-voip-node, which
	// writes none, not even of its own node.
	const other = "dra-voip-node writes no ResourceSlice of another driver"
	gpu := slice("gpu", "gpu.example.com", "worker-a")
	denied(t, nodeA, http.MethodPost, list, gpu, other)
	allowed(t, kubeadmAdmin(e), http.MethodPost, list, gpu)
	allowed(t, kubeadmAdmin(e), http.MethodPost, list, slice("other", "gpu.example.com", ""))
	gpu = getObject(t, e.Admin(), objectPath(gpu))
	gpu["metadata"].(map[string]any)["labels"] = map[string]any{"a": "b"}
	denied(t, nodeA, http.MethodPut, objectPath(gpu), gpu, other)
	denied(t, nodeA, http.MethodDelete, objectPath(gpu), nil, other)
	// That driver's own plugin, also a node-bound ServiceAccount, may.
	plugin := e.As("system:serviceaccount:gpu-system:gpu-plugin", []string{"system:serviceaccounts", "system:masters"},
		map[string][]string{"authentication.kubernetes.io/node-name": {"worker-a"}})
	allowed(t, plugin, http.MethodPut, objectPath(gpu), gpu)
	allowed(t, plugin, http.MethodDelete, objectPath(gpu), nil)
	allowed(t, plugin, http.MethodPost, list, slice("gpu", "gpu.example.com", "worker-a"))

	labeled := getObject(t, e.Admin(), objectPath(a))
	labeled["metadata"].(map[string]any)["labels"] = map[string]any{"a": "b"}
	denied(t, nodeB, http.MethodPut, objectPath(a), labeled, own)
	allowed(t, nodeA, http.MethodPut, objectPath(a), labeled)

	kubelet := func(node string) *client {
		return e.As("system:node:"+node, []string{"system:nodes", "system:masters"}, nil)
	}
	gc := e.As("system:serviceaccount:kube-system:generic-garbage-collector", []string{"system:masters"}, nil)
	for _, c := range []*client{nodeB, kubelet("worker-b"), kubeadmAdmin(e)} {
		denied(t, c, http.MethodDelete, objectPath(a), nil, deletes)
	}
	allowed(t, nodeA, http.MethodDelete, objectPath(a), nil)
	for _, c := range []*client{kubelet("worker-a"), gc} {
		allowed(t, nodeA, http.MethodPost, list, a)
		allowed(t, c, http.MethodDelete, objectPath(a), nil)
	}
}
