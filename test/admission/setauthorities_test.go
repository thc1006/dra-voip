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
	mustCreate(t, e.Admin(), setAuthority("set-1"))
	var s v1alpha1.SetAuthority
	getAs(t, e.Admin(), path, &s)
	if want := (v1alpha1.SetAuthoritySpec{SetID: 1, Member: "udp:192.0.2.10:25001", Revision: 1}); s.Spec != want || s.Status != (v1alpha1.SetAuthorityStatus{}) {
		t.Errorf("read back spec %+v status %+v, want %+v and no status", s.Spec, s.Status, want)
	}

	s.Spec.Candidate = true
	denied(t, e.Admin(), http.MethodPut, path, &s, "spec.revision grows with every change of the spec")
	s.Spec.Term, s.Spec.ClaimUID, s.Spec.Epoch, s.Spec.Registered, s.Spec.Revision = 1, "c", strings.Repeat("e", 32), true, 2
	allowed(t, e.Admin(), http.MethodPut, path, &s)
	getAs(t, e.Admin(), path, &s)
	s.Status = v1alpha1.SetAuthorityStatus{Term: 1, Revision: 2, Incarnation: "tok-1", ReadBack: "Matched", Time: "2026-12-12T00:00:00Z"}
	allowed(t, e.Admin(), http.MethodPut, path+"/status", &s)
	var got v1alpha1.SetAuthority
	getAs(t, e.Admin(), path, &got)
	if got.Spec != s.Spec || got.Status != s.Status {
		t.Errorf("read back %+v %+v, want %+v %+v", got.Spec, got.Status, s.Spec, s.Status)
	}
	got.Spec.Member, got.Spec.Revision = "udp:192.0.2.11:25001", 3
	denied(t, e.Admin(), http.MethodPut, path, &got, "spec.setID and spec.member never change")

	// Each transition rule, refused once and passed once.
	step := func(msg string, deny, permit func(*v1alpha1.SetAuthoritySpec)) {
		t.Helper()
		var cur v1alpha1.SetAuthority
		getAs(t, e.Admin(), path, &cur)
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
