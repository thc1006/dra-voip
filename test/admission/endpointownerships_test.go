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
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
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

// fromObject decodes obj, as getObject returns it, into out.
func fromObject(t *testing.T, obj map[string]any, out any) {
	t.Helper()
	b, err := json.Marshal(obj)
	if err == nil {
		err = json.Unmarshal(b, out)
	}
	if err != nil {
		t.Fatal(err)
	}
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

func TestEOStatusWriters(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin := kubeadmAdmin(e)
	node := func(name string) *client {
		return e.As(nodeUser, []string{"system:serviceaccounts"}, map[string][]string{"authentication.kubernetes.io/node-name": {name}})
	}
	nodeA, nodeB, ctl := node("worker-a"), node("worker-b"), e.As(ctlUser, []string{"system:serviceaccounts"}, nil)
	eo := endpointOwnership("worker-a")
	block := map[string]any{"name": "ep-" + strings.Repeat("0", 24), "advertisedIP": "192.0.2.10", "mediaFirst": 20000,
		"mediaLast": 20255, "gateIngress": map[string]any{"transport": "UDP", "bindIP": "192.0.2.10", "port": 25001},
		"relayBackend":  map[string]any{"transport": "TCP", "bindIP": "127.0.0.1", "port": 26001},
		"kamailioSetID": 1, "authority": "dra", "retired": true}
	eo["spec"].(map[string]any)["blocks"] = []any{block}
	mustCreate(t, admin, eo)
	path := objectPath(eo)
	hex := func(c string) string { return strings.Repeat(c, 32) }
	// status returns the record's status, changed by the pairs of key and
	// value, a nil value removing the key.
	status := func(kv ...any) map[string]any {
		obj := getObject(t, admin, path)
		st, _ := obj["status"].(map[string]any)
		if st == nil {
			st = map[string]any{}
		}
		for i := 0; i < len(kv); i += 2 {
			if kv[i+1] == nil {
				delete(st, kv[i].(string))
			} else {
				st[kv[i].(string)] = kv[i+1]
			}
		}
		obj["status"] = st
		return obj
	}
	put := path + "/status"
	request := map[string]any{"nonce": hex("1"), "setIDs": []any{1}}
	witness := map[string]any{"nonce": hex("1"), "source": "none", "readTime": "2026-12-09T00:00:01Z", "unattributed": 0}
	conflict := func(node string) map[string]any {
		return map[string]any{"nodeName": node, "machineUUID": "m", "bootNonce": hex("c"), "reason": "ForeignMachine", "at": "2026-12-09T00:00:02Z"}
	}
	const (
		ownerWrites = "only the current owner's dra-voip-node writes generation"
		onlyCtl     = "only voip-controller and the Kamailio executor write status.witness"
		ctlWrites   = "voip-controller writes only status.witness"
		conflicts   = "a dra-voip-node appends to status.conflicts one conflict that names its own node"
	)

	// The first witness request, before generation and writerIncarnation.
	untilDenied(t, ctl, http.MethodPut, put, status("witnessRequest", request), ctlWrites)
	denied(t, nodeB, http.MethodPut, put, status("witnessRequest", request), "only the current owner's dra-voip-node writes status.witnessRequest")
	allowed(t, nodeA, http.MethodPut, put, status("witnessRequest", request))
	for _, c := range []*client{nodeA, admin} {
		denied(t, c, http.MethodPut, put, status("witness", witness), onlyCtl)
	}
	kamailio := map[string]any{"nonce": hex("1"), "source": "kamailio", "kamailioToken": "t", "readTime": "2026-12-09T00:00:01Z",
		"unattributed": 0}
	denied(t, ctl, http.MethodPut, put, status("witness", kamailio), "voip-controller writes only witnesses of source none")
	allowed(t, ctl, http.MethodPut, put, status("witness", witness))

	// Generation and the fields written with it.
	write := []any{"generation", 1, "writerIncarnation", 1, "txnID", hex("2"), "bootNonce", hex("3"), "writeID", hex("4")}
	denied(t, nodeA, http.MethodPut, put, status("bootNonce", hex("3")), ownerWrites)
	for _, c := range []*client{nodeB, admin} {
		denied(t, c, http.MethodPut, put, status(write...), ownerWrites)
	}
	denied(t, ctl, http.MethodPut, put, status(write...), ctlWrites)
	allowed(t, nodeA, http.MethodPut, put, status(write...))

	// Another node may append a conflict that it saw.
	allowed(t, nodeB, http.MethodPut, put, status("conflicts", []any{conflict("worker-b")}))
	denied(t, nodeB, http.MethodPut, put, status("conflicts", []any{conflict("worker-b"), conflict("worker-a")}), conflicts)
	denied(t, nodeA, http.MethodPut, put, status("conflicts", []any{conflict("worker-b"), conflict("worker-a"), conflict("worker-a")}), conflicts)
	denied(t, ctl, http.MethodPut, put, status("conflicts", []any{conflict("worker-b"), conflict("worker-a")}), ctlWrites)

	retired := func(clean bool) []any { return []any{map[string]any{"name": block["name"], "clean": clean}} }
	const retiredWrites = "only the current owner's dra-voip-node writes status.retiredBlocks"
	denied(t, nodeB, http.MethodPut, put, status("retiredBlocks", retired(true)), retiredWrites)
	allowed(t, nodeA, http.MethodPut, put, status("retiredBlocks", retired(true)))

	// The CRD keeps generation from going down too; without its rule, the
	// policy still does.
	dropCRDRule(t, e, "endpointownerships.dra.voip", "generation cannot go down unless writerIncarnation goes up")
	untilDenied(t, nodeA, http.MethodPut, put, status("generation", 0), "status.generation cannot go down")

	// A transfer to worker-b makes it the writer, at incarnation 2.
	obj := getObject(t, admin, path)
	spec := obj["spec"].(map[string]any)
	spec["owners"] = append(spec["owners"].([]any), owner("worker-b", 2, "transfer"))
	allowed(t, admin, http.MethodPut, path, obj)
	denied(t, nodeA, http.MethodPut, put, status("generation", 2), ownerWrites)
	denied(t, nodeB, http.MethodPut, put, status("retiredBlocks", retired(false)), retiredWrites)
	allowed(t, nodeB, http.MethodPut, put, status("generation", 0, "writerIncarnation", 2, "retiredBlocks", retired(false)))
}

// A witness keeps its counts, closed sets and counter fault through
// kube-apiserver and the Go types, and a witness of an older controller,
// with dialogs only and neither of the others, stays as it is through a
// node's status write. The writers are TestEOStatusWriters', so the test
// drops their policy before it writes a Kamailio witness.
func TestEOWitnessCountsRoundTrip(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin, nodeA := kubeadmAdmin(e), nodeAs(e, "worker-a")
	ctl := e.As(ctlUser, []string{"system:serviceaccounts"}, nil)
	mustCreate(t, admin, endpointOwnership("worker-a"))
	path := objectPath(endpointOwnership("worker-a"))
	get := func() *v1alpha1.EndpointOwnership {
		code, body := admin.Do(t, http.MethodGet, path, nil)
		var eo v1alpha1.EndpointOwnership
		if err := json.Unmarshal(body, &eo); code != http.StatusOK || err != nil {
			t.Fatalf("GET %s: %d %s", path, code, body)
		}
		return &eo
	}
	hex := strings.Repeat("1", 32)
	row := map[string]any{"setID": 1, "claimUID": "c", "epoch": hex, "dialogs": 2}
	witness := map[string]any{"nonce": hex, "source": "none",
		"readTime": "2026-12-09T00:00:01Z", "unattributed": 0, "counts": []any{row}}
	old := getObject(t, admin, path)
	old["status"] = map[string]any{"witness": witness}
	allowed(t, ctl, http.MethodPut, path+"/status", old)

	eo := get()
	eo.Status.WitnessRequest = v1alpha1.WitnessRequest{Nonce: strings.Repeat("2", 32)}
	allowed(t, nodeA, http.MethodPut, path+"/status", eo)
	got := getObject(t, admin, path)["status"].(map[string]any)["witness"]
	if fmt.Sprint(got) != fmt.Sprint(witness) {
		t.Errorf("witness after the node's write %v, want %v", got, witness)
	}

	eo = get()
	eo.Status.Witness.Source, eo.Status.Witness.KamailioToken = "kamailio", hex
	eo.Status.Witness.ClosedSetIDs, eo.Status.Witness.CounterFault = []int32{1}, true
	eo.Status.Witness.Counts = []v1alpha1.WitnessCount{{SetID: 1, ClaimUID: "c", Epoch: hex, Dialogs: 3,
		Accepted: 1, Establishing: 1, Established: 1, TerminalOutstanding: 4}}
	dropPolicy(t, e, "endpointownership-status.dra.voip", ctl, http.MethodPut, path+"/status", eo)
	allowed(t, ctl, http.MethodPut, path+"/status", eo)
	if got := get().Status.Witness; !reflect.DeepEqual(got, eo.Status.Witness) {
		t.Errorf("witness read back %+v, want %+v", got, eo.Status.Witness)
	}
	eo = get()
	eo.Status.Witness.Counts[0].Dialogs = 4
	denied(t, ctl, http.MethodPut, path+"/status", eo, "dialogs must be accepted plus establishing plus established")
	eo = get()
	eo.Status.Witness.Source, eo.Status.Witness.KamailioToken = "none", ""
	denied(t, ctl, http.MethodPut, path+"/status", eo, "closedSetIDs must be empty when the witness source is none")
}
