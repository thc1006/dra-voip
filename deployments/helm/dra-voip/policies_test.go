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
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestPoliciesBound checks that the chart renders each admission policy,
// failing closed, with one denying binding of the same name, limited by
// namespace name where the policy covers only some namespaces.
func TestPoliciesBound(t *testing.T) {
	relays := []string{"relay-a", "relay-b"}
	want := map[string][]string{
		"relay-ledger.dra.voip":             relays,
		"endpointownerships.dra.voip":       nil,
		"addresspartitions.dra.voip":        nil,
		"endpointownership-status.dra.voip": nil,
		"relayepochs.dra.voip":              nil,
		"blockquarantines.dra.voip":         nil,
		"holderreleases.dra.voip":           nil,
		"controlterms.dra.voip":             nil,
		"setauthorities.dra.voip":           nil,
		"relaydrains.dra.voip":              nil,
		"relays.dra.voip":                   nil,
		"relay-namespaces.dra.voip":         nil,
		"crds.dra.voip":                     nil,
		"resourceslices.dra.voip":           nil,
		"deviceclasses.dra.voip":            nil,
		"relay-interactive.dra.voip":        relays,
		"relay-pods.dra.voip":               relays,
		"relay-images.dra.voip":             relays,
		"relay-pod-metadata.dra.voip":       relays,
		"resourceclaims.dra.voip":           nil,
		"resourceclaimtemplates.dra.voip":   nil,
		"extended-resource.dra.voip":        nil,
		"devicetaintrules.dra.voip":         nil,
		"pod-security-labels.dra.voip":      nil,
		"run-as-user.dra.voip":              {namespace, "kamailio"},
		"host-network-user.dra.voip":        nil,
	}
	objs := mustRender(t, "--set", "managedNamespaces={relay-a,relay-b}", "--set", "relay.image="+relayImage,
		"--set", "relay.rtpengineImage="+rtpengineImage, "--set", "relay.protocol=1")
	got := map[string][]string{}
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
		got[o.name] = nil
		if s.MatchResources == nil || s.MatchResources.NamespaceSelector == nil {
			continue
		}
		sel := s.MatchResources.NamespaceSelector
		if len(sel.MatchLabels) != 0 || len(sel.MatchExpressions) != 1 || sel.MatchExpressions[0].Key != "kubernetes.io/metadata.name" ||
			sel.MatchExpressions[0].Operator != metav1.LabelSelectorOpIn {
			t.Errorf("binding %s selects namespaces %+v, want them by name", o.name, sel)
			continue
		}
		got[o.name] = sel.MatchExpressions[0].Values
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("policies and the namespaces they cover, nil for all:\n got %q\nwant %q", got, want)
	}
}

// TestRunAsUserNamespaces checks that run-as-user.dra.voip covers
// Kamailio's namespace, by its configured name, only with witness source
// kamailio.
func TestRunAsUserNamespaces(t *testing.T) {
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"--set", "witness.source=none"}, []string{namespace}},
		{[]string{"--set", "kamailio.namespace=kam2"}, []string{namespace, "kam2"}},
	} {
		var b admissionv1.ValidatingAdmissionPolicyBinding
		get(t, mustRender(t, c.args...), "ValidatingAdmissionPolicyBinding", "run-as-user.dra.voip", &b)
		want := &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
			{Key: "kubernetes.io/metadata.name", Operator: metav1.LabelSelectorOpIn, Values: c.want},
		}}
		if b.Spec.MatchResources == nil || !reflect.DeepEqual(b.Spec.MatchResources.NamespaceSelector, want) {
			t.Errorf("args %q: binding matches %+v, want namespaces %q", c.args, b.Spec.MatchResources, c.want)
		}
	}
}

// TestCreatorRuleNeedsRelayImage checks that only a chart with relay.image,
// whose voip-controller creates the relays, lets no one else create them
// or change their labels and annotations.
func TestCreatorRuleNeedsRelayImage(t *testing.T) {
	withImage := []string{"--set", "relay.image=" + relayImage, "--set", "relay.rtpengineImage=" + rtpengineImage, "--set", "relay.protocol=1"}
	for _, c := range []struct {
		args []string
		want int
	}{{nil, 0}, {withImage, 1}} {
		objs := mustRender(t, c.args...)
		meta := 0
		for _, o := range objs {
			if o.name == "relay-pod-metadata.dra.voip" {
				meta++
			}
		}
		if meta != 2*c.want {
			t.Errorf("args %q: %d objects named relay-pod-metadata.dra.voip, want %d", c.args, meta, 2*c.want)
		}
		for name, msg := range map[string]string{
			"relay-pods.dra.voip":             "only voip-controller creates Pods in a relay namespace",
			"resourceclaimtemplates.dra.voip": "only voip-controller creates claim templates of the class dra.voip",
		} {
			var p admissionv1.ValidatingAdmissionPolicy
			get(t, objs, "ValidatingAdmissionPolicy", name, &p)
			n := 0
			for _, v := range p.Spec.Validations {
				if v.Message == msg {
					n++
				}
			}
			if n != c.want {
				t.Errorf("args %q: %s has %d validations %q, want %d", c.args, name, n, msg, c.want)
			}
		}
	}
}

// A release from before uncheckedDeviceClasses, upgraded with
// --reuse-values, has no such key, and its policy checks every class.
func TestUncheckedDeviceClassesMissing(t *testing.T) {
	var p admissionv1.ValidatingAdmissionPolicy
	get(t, mustRender(t, "--set", "uncheckedDeviceClasses=null"), "ValidatingAdmissionPolicy", "deviceclasses.dra.voip", &p)
	const want = "object.metadata.name in [] ||"
	if x := p.Spec.Validations[1].Expression; !strings.Contains(x, want) {
		t.Errorf("rule on other classes is %q, want it to contain %q", x, want)
	}
}
