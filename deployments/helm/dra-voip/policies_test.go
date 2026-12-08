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

package chart

import (
	"reflect"
	"testing"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestPoliciesBound checks that the chart renders each admission policy,
// failing closed, with one denying binding of the same name, limited to
// the managed namespaces where the policy covers only them.
func TestPoliciesBound(t *testing.T) {
	inManaged := map[string]bool{
		"relay-ledger.dra.voip":             true,
		"endpointownerships.dra.voip":       false,
		"endpointownership-status.dra.voip": false,
		"relayepochs.dra.voip":              false,
		"blockquarantines.dra.voip":         false,
		"crds.dra.voip":                     false,
		"resourceslices.dra.voip":           false,
		"deviceclasses.dra.voip":            false,
		"relay-interactive.dra.voip":        true,
		"resourceclaims.dra.voip":           false,
		"extended-resource.dra.voip":        false,
	}
	objs := mustRender(t, "--set", "managedNamespaces={relay-a,relay-b}")
	managed := &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
		{Key: "kubernetes.io/metadata.name", Operator: metav1.LabelSelectorOpIn, Values: []string{"relay-a", "relay-b"}}}}
	got := map[string]bool{}
	for _, o := range objs {
		if o.kind != "ValidatingAdmissionPolicy" {
			continue
		}
		var p admissionv1.ValidatingAdmissionPolicy
		decode(t, o, &p)
		if p.Spec.FailurePolicy == nil || *p.Spec.FailurePolicy != admissionv1.Fail {
			t.Errorf("%s: failurePolicy %v, want Fail", o.name, p.Spec.FailurePolicy)
		}
		var b admissionv1.ValidatingAdmissionPolicyBinding
		get(t, objs, "ValidatingAdmissionPolicyBinding", o.name, &b)
		s := b.Spec
		if s.PolicyName != o.name || !reflect.DeepEqual(s.ValidationActions, []admissionv1.ValidationAction{admissionv1.Deny}) || s.ParamRef != nil {
			t.Errorf("binding %s: %+v, want policy %s with action Deny only", o.name, s, o.name)
		}
		var sel *metav1.LabelSelector
		if s.MatchResources != nil {
			sel = s.MatchResources.NamespaceSelector
		}
		got[o.name] = sel != nil
		if sel != nil && !reflect.DeepEqual(sel, managed) {
			t.Errorf("binding %s selects namespaces %+v, want %+v", o.name, sel, managed)
		}
	}
	if !reflect.DeepEqual(got, inManaged) {
		t.Errorf("policies, true when limited to the managed namespaces: %v, want %v", got, inManaged)
	}
}
