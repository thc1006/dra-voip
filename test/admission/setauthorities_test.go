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
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// setAuthority returns the SetAuthority of set 1 as the inventory writes it.
func setAuthority(name string) map[string]any {
	return map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "SetAuthority", "metadata": map[string]any{"name": name},
		"spec": map[string]any{"setID": 1, "member": "udp:192.0.2.10:25001", "revision": 1}}
}

// A SetAuthority keeps the inventory's fields, the controller's and the
// executor's through kube-apiserver, under the CRD's rules.
func TestSetAuthorityRoundTrip(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	list, path := collection("dra.voip/v1alpha1", "SetAuthority", ""), objectPath(setAuthority("set-1"))
	denied(t, e.Admin(), http.MethodPost, list, setAuthority("set-2"), "the name of a SetAuthority is set- and its spec.setID")
	if code, body := e.Admin().Do(t, http.MethodPost, list, setAuthority("sa-1")); code != http.StatusUnprocessableEntity {
		t.Errorf("create sa-1: %d %s, want 422", code, body)
	}
	mustCreate(t, kubeadmAdmin(e), setAuthority("set-1"))
	var s v1alpha1.SetAuthority
	fromObject(t, getObject(t, e.Admin(), path), &s)
	// The writers are TestSetAuthorityWriters'.
	probe := s
	probe.Spec.Candidate, probe.Spec.Revision = true, 2
	dropPolicy(t, e, "setauthorities.dra.voip", e.Admin(), http.MethodPut, path, &probe)
	if want := (v1alpha1.SetAuthoritySpec{SetID: 1, Member: "udp:192.0.2.10:25001", Revision: 1}); s.Spec != want || s.Status != (v1alpha1.SetAuthorityStatus{}) {
		t.Errorf("read back spec %+v status %+v, want %+v and no status", s.Spec, s.Status, want)
	}

	s.Spec.Candidate = true
	denied(t, e.Admin(), http.MethodPut, path, &s, "spec.revision grows with every change of the spec")
	s.Spec.Term, s.Spec.ClaimUID, s.Spec.Epoch, s.Spec.Registered, s.Spec.Available, s.Spec.Revision = 1, "c", strings.Repeat("e", 32), true, true, 2
	allowed(t, e.Admin(), http.MethodPut, path, &s)
	fromObject(t, getObject(t, e.Admin(), path), &s)
	s.Status = v1alpha1.SetAuthorityStatus{Term: 1, Revision: 2, Incarnation: "tok-1", ReadBack: "Matched", Time: "2026-12-12T00:00:00Z"}
	allowed(t, e.Admin(), http.MethodPut, path+"/status", &s)
	var got v1alpha1.SetAuthority
	fromObject(t, getObject(t, e.Admin(), path), &got)
	if got.Spec != s.Spec || got.Status != s.Status {
		t.Errorf("read back %+v %+v, want %+v %+v", got.Spec, got.Status, s.Spec, s.Status)
	}
	got.Spec.Member, got.Spec.Revision = "udp:192.0.2.11:25001", 3
	denied(t, e.Admin(), http.MethodPut, path, &got, "spec.setID and spec.member never change")

	// Each transition rule, refused once and passed once.
	step := func(msg string, deny, permit func(*v1alpha1.SetAuthoritySpec)) {
		t.Helper()
		var cur v1alpha1.SetAuthority
		fromObject(t, getObject(t, e.Admin(), path), &cur)
		bad := cur
		deny(&bad.Spec)
		bad.Spec.Revision++
		denied(t, e.Admin(), http.MethodPut, path, &bad, msg)
		permit(&cur.Spec)
		cur.Spec.Revision++
		allowed(t, e.Admin(), http.MethodPut, path, &cur)
	}
	step("spec.term never goes down", func(s *v1alpha1.SetAuthoritySpec) { s.Term = 0 },
		func(s *v1alpha1.SetAuthoritySpec) { s.Term, s.Drained, s.Disabled = 2, true, true })
	step("spec.drained does not go back to false within an epoch", func(s *v1alpha1.SetAuthoritySpec) { s.Drained = false },
		func(s *v1alpha1.SetAuthoritySpec) { s.Drained, s.Epoch = false, strings.Repeat("f", 32) })
	step("spec.epoch cannot be removed", func(s *v1alpha1.SetAuthoritySpec) { s.Epoch = "" },
		func(s *v1alpha1.SetAuthoritySpec) { s.Epoch = strings.Repeat("d", 32) })
	step("spec.disabled only goes from false to true", func(s *v1alpha1.SetAuthoritySpec) { s.Disabled = false },
		func(*v1alpha1.SetAuthoritySpec) {})
}

func TestSetAuthorityWriters(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	list, path := collection("dra.voip/v1alpha1", "SetAuthority", ""), objectPath(setAuthority("set-1"))
	admin, ctl := kubeadmAdmin(e), e.As(ctlUser, []string{"system:masters"}, nil)
	const create = "an administrator creates a SetAuthority with only setID, member, disabled and revision"
	untilDenied(t, ctl, http.MethodPost, list, setAuthority("set-1"), create)
	for _, f := range []string{"candidate", "available"} {
		obj := setAuthority("set-1")
		obj["spec"].(map[string]any)[f] = true
		denied(t, admin, http.MethodPost, list, obj, create)
	}
	allowed(t, admin, http.MethodPost, list, setAuthority("set-1"))

	const ctlFields = "only voip-controller writes term, claimUID, epoch, registered, available, candidate, drained and endCalls"
	var s v1alpha1.SetAuthority
	fromObject(t, getObject(t, admin, path), &s)
	s.Spec.Available, s.Spec.Revision = true, 2
	denied(t, admin, http.MethodPut, path, &s, ctlFields)
	s.Spec.Available, s.Spec.Candidate = false, true
	denied(t, admin, http.MethodPut, path, &s, ctlFields)
	allowed(t, ctlClient(e), http.MethodPut, path, &s)

	const retire = "only an administrator retires a set"
	fromObject(t, getObject(t, admin, path), &s)
	s.Spec.Disabled, s.Spec.Revision = true, 3
	denied(t, ctl, http.MethodPut, path, &s, retire)
	allowed(t, admin, http.MethodPut, path, &s)

	fromObject(t, getObject(t, admin, path), &s)
	s.Status = v1alpha1.SetAuthorityStatus{Term: 1, Revision: 3, Incarnation: "tok-1", ReadBack: "Matched", Time: "2026-12-12T00:00:00Z"}
	for _, c := range []*client{ctl, admin} {
		denied(t, c, http.MethodPut, path+"/status", &s, "only the Kamailio executor writes the status of a SetAuthority")
	}
	// voip-controller keeps every set, so it lists them, and writes no status.
	allowed(t, ctlClient(e), http.MethodGet, list, nil)
	if code, body := ctlClient(e).Do(t, http.MethodPut, path+"/status", &s); code != http.StatusForbidden {
		t.Errorf("voip-controller writes a SetAuthority's status: %d %s, want 403", code, body)
	}
}

const hadRelay = "the SetAuthority of a set that had a relay cannot be deleted"

// A SetAuthority is deleted only while its set never had a relay, as one
// that add-block left behind. The deletion of the CRD, once its own policy
// allows it, takes every SetAuthority along.
func TestSetAuthorityDelete(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	list, path := collection("dra.voip/v1alpha1", "SetAuthority", ""), objectPath(setAuthority("set-1"))
	admin, ctl := kubeadmAdmin(e), ctlClient(e)
	mustCreate(t, admin, setAuthority("set-1"))
	allowed(t, admin, http.MethodDelete, path, nil)

	mustCreate(t, admin, setAuthority("set-1"))
	write := func(inUse bool) {
		t.Helper()
		var s v1alpha1.SetAuthority
		fromObject(t, getObject(t, admin, path), &s)
		s.Spec.ClaimUID, s.Spec.Epoch = "claim-1", strings.Repeat("a", 32)
		s.Spec.Available, s.Spec.Candidate = inUse, inUse
		s.Spec.Revision++
		allowed(t, ctl, http.MethodPut, path, &s)
	}
	write(true)
	untilDenied(t, admin, http.MethodDelete, path, nil, hadRelay)
	denied(t, admin, http.MethodDelete, list, nil, hadRelay)
	// The relay ended.
	write(false)
	denied(t, admin, http.MethodDelete, path, nil, hadRelay)

	crd := "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/setauthorities.dra.voip"
	dropPolicy(t, e, "crds.dra.voip", admin, http.MethodDelete, crd, nil)
	allowed(t, admin, http.MethodDelete, crd, nil)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		code, body := admin.Do(t, http.MethodGet, crd, nil)
		if code == http.StatusNotFound {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET %s 30 s after its deletion: %d %s, want 404", crd, code, body)
		}
	}
}
