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

package g1

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// k01Setup returns a setup that holds: relay-1 on worker, relay-2 and
// relay-3 anywhere, each with its own claim from a template.
func k01Setup() Setup {
	s := Setup{Want: map[string]string{"relay-1": "worker", "relay-2": "", "relay-3": ""}}
	s.Input = map[string]string{"relay-1": "worker", "relay-2": "", "relay-3": ""}
	for _, n := range []string{"worker", "worker2"} {
		eo := v1alpha1.EndpointOwnership{Spec: v1alpha1.EndpointOwnershipSpec{
			Blocks: []v1alpha1.BlockEntry{{Name: n + "-b0"}}, Owners: []v1alpha1.Owner{{NodeName: n}}}}
		s.Records = append(s.Records, eo)
		w := corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: n}}
		w.Status.Allocatable = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}
		s.Workers = append(s.Workers, w)
	}
	for _, name := range []string{"relay-1", "relay-2", "relay-3"} {
		r := running(name, "pool", name)
		r.Pod.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimTemplateName: new("relay-endpoint")}}
		r.Claim.UID = r.Pod.UID + "-claim"
		r.Claim.OwnerReferences = []metav1.OwnerReference{{Kind: "Pod", Name: name, UID: r.Pod.UID, Controller: new(true)}}
		s.Relays = append(s.Relays, r)
	}
	s.Relays[0].Pod.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchFields: []corev1.NodeSelectorRequirement{{Key: metav1.ObjectNameField, Operator: corev1.NodeSelectorOpIn, Values: []string{"worker"}}},
		}}}}}
	return s
}

func TestPrecondition(t *testing.T) {
	// terms are the node selector terms of relay-1's Pod.
	terms := func(s *Setup) *[]corev1.NodeSelectorTerm {
		return &s.Relays[0].Pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	}
	on := func(key string, op corev1.NodeSelectorOperator, nodes ...string) []corev1.NodeSelectorRequirement {
		return []corev1.NodeSelectorRequirement{{Key: key, Operator: op, Values: nodes}}
	}
	for _, tc := range []struct {
		name   string
		change func(*Setup)
		want   runjson.JudgmentResult
	}{
		{"K01's setup", func(*Setup) {}, "holds"},
		{"claim by name", func(s *Setup) {
			s.Relays[1].Pod.Spec.ResourceClaims[0] = corev1.PodResourceClaim{Name: "endpoint", ResourceClaimName: new("ep")}
		}, "fail"},
		{"affinity not the input", func(s *Setup) { s.Relays[0].Pod.Spec.Affinity = nil }, "fail"},
		{"affinity to another worker", func(s *Setup) {
			s.Relays[0].Pod.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchFields[0].Values = []string{"worker2"}
		}, "fail"},
		{"a term for each of two nodes", func(s *Setup) {
			s.Want["relay-1"], s.Input["relay-1"] = "worker,worker2", "worker,worker2"
			*terms(s) = append(*terms(s), corev1.NodeSelectorTerm{MatchFields: on(metav1.ObjectNameField, corev1.NodeSelectorOpIn, "worker2")})
		}, "holds"},
		{"a second term the input lacks", func(s *Setup) {
			*terms(s) = append(*terms(s), corev1.NodeSelectorTerm{MatchFields: on(metav1.ObjectNameField, corev1.NodeSelectorOpIn, "worker2")})
		}, "fail"},
		{"two names in one requirement", func(s *Setup) {
			(*terms(s))[0].MatchFields = on(metav1.ObjectNameField, corev1.NodeSelectorOpIn, "worker", "worker2")
		}, "fail"},
		{"a label requirement beside the name", func(s *Setup) {
			(*terms(s))[0].MatchExpressions = on(corev1.LabelHostname, corev1.NodeSelectorOpIn, "worker")
		}, "fail"},
		{"another field", func(s *Setup) {
			(*terms(s))[0].MatchFields = on("metadata.namespace", corev1.NodeSelectorOpIn, "worker")
		}, "fail"},
		{"not that node", func(s *Setup) {
			(*terms(s))[0].MatchFields = on(metav1.ObjectNameField, corev1.NodeSelectorOpNotIn, "worker")
		}, "fail"},
		{"wrong output before a wrong setup", func(s *Setup) {
			s.Relays[2].Pod.Spec.Affinity = s.Relays[0].Pod.Spec.Affinity
			s.Workers[1].Spec.Taints = []corev1.Taint{{Key: "k", Effect: corev1.TaintEffectNoSchedule}}
		}, "fail"},
		{"input not written", func(s *Setup) { s.Input = map[string]string{"relay-1": "worker"} }, "void"},
		{"two blocks on a worker", func(s *Setup) {
			s.Records[0].Spec.Blocks = append(s.Records[0].Spec.Blocks, s.Records[0].Spec.Blocks[0])
		}, "void"},
		{"tainted worker", func(s *Setup) {
			s.Workers[1].Spec.Taints = []corev1.Taint{{Key: "k", Effect: corev1.TaintEffectNoExecute}}
		}, "void"},
		{"CPU used up", func(s *Setup) {
			p := corev1.Pod{Spec: corev1.PodSpec{NodeName: "worker", Containers: []corev1.Container{{}}}}
			p.Spec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2500m")}
			s.Pods = append(s.Pods, p)
		}, "void"},
		{"one claim for three Pods", func(s *Setup) {
			for i := range s.Relays {
				s.Relays[i].Claim.UID = "shared"
			}
		}, "void"},
		{"claim of another owner", func(s *Setup) { s.Relays[2].Claim.OwnerReferences[0].UID = "other" }, "void"},
	} {
		s := k01Setup()
		tc.change(&s)
		if o := Precondition(s); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
