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

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// nodeAs returns a client of dra-voip-node on node, with groups. The
// group system:masters lets a test pass RBAC to reach a policy.
func nodeAs(e *env, node string, groups ...string) *client {
	return e.As(nodeUser, append(groups, "system:serviceaccounts"), map[string][]string{"authentication.kubernetes.io/node-name": {node}})
}

// record returns a RelayEpoch or BlockQuarantine of node named name.
func record(kind, name, node string) map[string]any {
	spec := map[string]any{"node": node, "block": "ep-" + strings.Repeat("0", 24)}
	if kind == "RelayEpoch" {
		spec["claimUID"], spec["podUID"], spec["epoch"], spec["setID"], spec["incarnation"] = "c", "p", strings.Repeat("e", 32), 1, 1
	} else {
		spec["eventID"], spec["reason"], spec["blockState"], spec["observedAt"] = strings.Repeat("e", 32), "ForeignSocket", "Quarantined", "2026-12-09T00:00:00Z"
	}
	return map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": kind, "metadata": map[string]any{"name": name}, "spec": spec}
}

func TestRelayEpochWriters(t *testing.T) {
	e := startEnv(t)
	install(t, e, withKamailio...)
	nodeA, nodeB := nodeAs(e, "worker-a"), nodeAs(e, "worker-b")
	// system:masters gives voip-controller the update this test sends; its
	// own RBAC has patch only, used below.
	ctl := e.As(ctlUser, []string{"system:masters"}, nil)
	exec := e.As(executorUser, []string{"system:masters"}, nil)
	admin := kubeadmAdmin(e)
	list := collection("dra.voip/v1alpha1", "RelayEpoch", "")
	re := record("RelayEpoch", "re-1", "worker-a")
	path := objectPath(re)
	const ofNode = "only the dra-voip-node of spec.node"

	untilDenied(t, nodeB, http.MethodPost, list, re, "a dra-voip-node creates the RelayEpochs of its own node only")
	denied(t, ctl, http.MethodPost, list, re, "a dra-voip-node creates the RelayEpochs of its own node only")
	asked := record("RelayEpoch", "re-1", "worker-a")
	asked["spec"].(map[string]any)["drain"] = map[string]any{"requested": true}
	denied(t, nodeA, http.MethodPost, list, asked, "a RelayEpoch is created without spec.drain")
	allowed(t, nodeA, http.MethodPost, list, re)

	drain := getObject(t, admin, path)
	drain["spec"].(map[string]any)["drain"] = map[string]any{"requested": true}
	denied(t, admin, http.MethodPut, path, drain, "only voip-controller writes spec.drain")
	allowed(t, ctl, http.MethodPut, path, drain)
	// voip-controller's own RBAC lets it patch spec.drain, one way only.
	patch := map[string]any{"spec": map[string]any{"drain": map[string]any{"deadline": "2026-12-12T08:00:00Z", "force": true}}}
	allowed(t, ctlClient(e), http.MethodPatch, path, patch)
	for _, c := range []struct {
		drain any
		msg   string
	}{
		{map[string]any{"force": false}, "spec.drain.force does not go back to false"},
		{map[string]any{"requested": false}, "spec.drain.requested does not go back to false"},
		{map[string]any{"deadline": "2026-12-12T09:00:00Z"}, "spec.drain.deadline does not move later"},
		{nil, "spec.drain cannot be removed"},
	} {
		patch["spec"].(map[string]any)["drain"] = c.drain
		denied(t, ctlClient(e), http.MethodPatch, path, patch, c.msg)
	}
	patch["spec"].(map[string]any)["drain"] = map[string]any{"deadline": "2026-12-12T07:00:00Z"}
	allowed(t, ctlClient(e), http.MethodPatch, path, patch)

	starting := getObject(t, admin, path)
	starting["status"] = map[string]any{"node": map[string]any{"phase": "Starting"}}
	for _, c := range []*client{nodeB, ctl, admin} {
		denied(t, c, http.MethodPut, path+"/status", starting, ofNode+" writes status.node")
	}
	allowed(t, nodeA, http.MethodPut, path+"/status", starting)
	kamailio := getObject(t, admin, path)
	kamailio["status"].(map[string]any)["kamailio"] = map[string]any{"registered": true}
	for _, c := range []*client{nodeA, ctl, admin} {
		denied(t, c, http.MethodPut, path+"/status", kamailio, "only the Kamailio executor writes status.kamailio")
	}
	allowed(t, exec, http.MethodPut, path+"/status", kamailio)
	// The first registration and its token stay as they were written.
	for _, c := range []struct {
		kamailio map[string]any
		msg      string
	}{
		{map[string]any{"registered": true, "token": "tok-1"}, ""},
		{map[string]any{"registered": true, "token": "tok-1", "candidate": true}, ""},
		{map[string]any{"registered": true, "token": "tok-2"}, "the token of a RelayEpoch's first registration never changes"},
		{map[string]any{"registered": true}, "the token of a RelayEpoch's first registration never changes"},
		{map[string]any{"token": "tok-1"}, "a registered RelayEpoch stays registered"},
		{map[string]any{}, "a registered RelayEpoch stays registered"},
	} {
		re := getObject(t, admin, path)
		re["status"].(map[string]any)["kamailio"] = c.kamailio
		if c.msg == "" {
			allowed(t, exec, http.MethodPut, path+"/status", re)
			continue
		}
		denied(t, exec, http.MethodPut, path+"/status", re, c.msg)
	}
	ended := getObject(t, admin, path)
	ended["status"].(map[string]any)["node"] = map[string]any{"phase": "Ended"}
	denied(t, exec, http.MethodPut, path+"/status", ended, ofNode+" writes status.node")

	for _, c := range []*client{nodeB, ctl} {
		denied(t, c, http.MethodDelete, path, nil, ofNode+" or an administrator deletes a RelayEpoch")
	}
	allowed(t, nodeA, http.MethodDelete, path, nil)
	allowed(t, nodeA, http.MethodPost, list, re)
	allowed(t, admin, http.MethodDelete, path, nil)
}

func TestBlockQuarantineWriters(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	nodeA := nodeAs(e, "worker-a", "system:masters")
	list := collection("dra.voip/v1alpha1", "BlockQuarantine", "")
	bq := record("BlockQuarantine", "bq-1", "worker-a")
	bq["metadata"].(map[string]any)["finalizers"] = []any{"example.com/hold"}
	path := objectPath(bq)

	untilDenied(t, nodeAs(e, "worker-b"), http.MethodPost, list, bq, "a dra-voip-node creates the BlockQuarantines of its own node only")
	denied(t, kubeadmAdmin(e), http.MethodPost, list, bq, "a dra-voip-node creates the BlockQuarantines of its own node only")
	allowed(t, nodeAs(e, "worker-a"), http.MethodPost, list, bq)
	// The reasons G2 adds: a witness's dialogs (design L484), a drain
	// report that contradicts the first, a boot change that ended a
	// confirmed relay without one, a forced drain and Kamailio's evidence
	// that must not be used.
	for _, reason := range []string{"WitnessDialog", "WitnessMismatch", "DrainReportConflict", "BootChange", "ForcedStop", "KamailioDistrusted"} {
		w := record("BlockQuarantine", "bq-"+strings.ToLower(reason), "worker-a")
		w["spec"].(map[string]any)["reason"] = reason
		allowed(t, nodeAs(e, "worker-a"), http.MethodPost, list, w)
	}

	const update = "a BlockQuarantine only loses finalizers once it is deleted"
	labeled := getObject(t, e.Admin(), path)
	labeled["metadata"].(map[string]any)["labels"] = map[string]any{"a": "b"}
	for _, c := range []*client{nodeA, kubeadmAdmin(e)} {
		denied(t, c, http.MethodPut, path, labeled, update)
	}
	unheld := getObject(t, e.Admin(), path)
	delete(unheld["metadata"].(map[string]any), "finalizers")
	denied(t, kubeadmAdmin(e), http.MethodPut, path, unheld, update)
	for _, c := range []*client{nodeA, e.Admin()} {
		denied(t, c, http.MethodDelete, path, nil, "only an administrator deletes a BlockQuarantine")
	}

	// A foreground delete leaves a finalizer that the garbage collector
	// removes with an update.
	allowed(t, kubeadmAdmin(e), http.MethodDelete, path, map[string]any{"propagationPolicy": "Foreground"})
	gc := e.As("system:serviceaccount:kube-system:generic-garbage-collector", []string{"system:masters"}, nil)
	deleting := getObject(t, gc, path)
	meta := deleting["metadata"].(map[string]any)
	delete(meta, "finalizers")
	meta["labels"] = map[string]any{"a": "b"}
	denied(t, gc, http.MethodPut, path, deleting, update)
	delete(meta, "labels")
	allowed(t, gc, http.MethodPut, path, deleting)
	if code, body := gc.Do(t, http.MethodGet, path, nil); code != http.StatusNotFound {
		t.Errorf("GET %s after its finalizer is removed: %d %s, want 404", path, code, body)
	}
}

func TestCRDDeleteDenied(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	crds := "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/"
	untilDenied(t, kubeadmAdmin(e), http.MethodDelete, crds+"relayepochs.dra.voip", nil, "no one deletes the dra.voip CRDs")
	for _, name := range []string{"endpointownerships", "relayepochs", "blockquarantines", "holderreleases", "controlterms", "setauthorities", "relaydrains", "relays", "addresspartitions"} {
		for _, c := range []*client{kubeadmAdmin(e), e.Admin()} {
			denied(t, c, http.MethodDelete, crds+name+".dra.voip", nil, "no one deletes the dra.voip CRDs")
			denied(t, c, http.MethodDelete, strings.TrimSuffix(crds, "/")+"?fieldSelector=metadata.name%3D"+name+".dra.voip", nil,
				"no one deletes the dra.voip CRDs")
		}
	}
	// Another CRD of the group is not covered.
	other := getObject(t, e.Admin(), crds+"blockquarantines.dra.voip")
	spec := other["spec"].(map[string]any)
	spec["names"] = map[string]any{"plural": "others", "singular": "other", "kind": "Other", "listKind": "OtherList"}
	other["metadata"] = map[string]any{"name": "others.dra.voip"}
	delete(other, "status")
	mustCreate(t, e.Admin(), other)
	allowed(t, kubeadmAdmin(e), http.MethodDelete, crds+"others.dra.voip", nil)
}

// Without witness source kamailio no one is the executor.
func TestRelayEpochNoExecutor(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	re := record("RelayEpoch", "re-1", "worker-a")
	path := objectPath(re)
	allowed(t, nodeAs(e, "worker-a"), http.MethodPost, collection("dra.voip/v1alpha1", "RelayEpoch", ""), re)
	starting := getObject(t, e.Admin(), path)
	starting["status"] = map[string]any{"node": map[string]any{"phase": "Starting"}}
	allowed(t, nodeAs(e, "worker-a"), http.MethodPut, path+"/status", starting)
	kamailio := getObject(t, e.Admin(), path)
	kamailio["status"].(map[string]any)["kamailio"] = map[string]any{"registered": true}
	exec := e.As(executorUser, []string{"system:masters"}, nil)
	untilDenied(t, exec, http.MethodPut, path+"/status", kamailio, "only the Kamailio executor writes status.kamailio")
}

// status.kamailio, with every field set and with none, comes back through
// kube-apiserver as it was written. The test drops the writers' policy.
func TestRelayEpochKamailioRoundTrip(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	re := record("RelayEpoch", "re-1", "worker-a")
	path := objectPath(re)
	allowed(t, nodeAs(e, "worker-a"), http.MethodPost, collection("dra.voip/v1alpha1", "RelayEpoch", ""), re)
	starting := getObject(t, e.Admin(), path)
	starting["status"] = map[string]any{"node": map[string]any{"phase": "Starting"}}
	allowed(t, nodeAs(e, "worker-a"), http.MethodPut, path+"/status", starting)
	probe := getObject(t, e.Admin(), path)
	probe["status"].(map[string]any)["kamailio"] = map[string]any{"registered": true}
	dropPolicy(t, e, "relayepochs.dra.voip", e.Admin(), http.MethodPut, path+"/status", probe)
	hex := strings.Repeat("e", 32)
	for _, k := range []v1alpha1.RelayKamailioStatus{
		{Registered: true, Candidate: true, Token: "tok-1", Dialogs: 3, SnapshotTime: "2026-12-12T00:00:00Z",
			Evidence: v1alpha1.CleaningEvidence{Nonce: hex, FirstToken: "tok-0", ReadTime: "2026-12-12T00:00:01Z", RemainingWaitMillis: 9,
				TokenStable: true, DBLoaded: true, Untrusted: true, OutOfCandidates: true, Profiles: 2, Unterminated: 1}},
		{Evidence: v1alpha1.CleaningEvidence{Nonce: hex, ReadTime: "2026-12-12T00:00:01Z"}},
		{},
	} {
		var r v1alpha1.RelayEpoch
		fromObject(t, getObject(t, e.Admin(), path), &r)
		r.Status.Kamailio = k
		allowed(t, e.Admin(), http.MethodPut, path+"/status", &r)
		fromObject(t, getObject(t, e.Admin(), path), &r)
		if r.Status.Kamailio != k {
			t.Errorf("status.kamailio read back %+v, want %+v", r.Status.Kamailio, k)
		}
	}
}
