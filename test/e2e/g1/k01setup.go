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
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Setup is what K01 starts from: the inventory, the workers and every
// Pod, the voip-relays input the test wrote (Want) and read back
// (Input), each a relay's name and its nodes, and the relays that
// voip-controller made from it.
type Setup struct {
	Records     []v1alpha1.EndpointOwnership
	Workers     []corev1.Node
	Pods        []corev1.Pod
	Want, Input map[string]string
	Relays      []Relay
}

// Precondition judges k01-precondition. A relay Pod that takes no
// template claim or whose node affinity is not its input fails it, and
// nothing else is looked at; a setup that is not K01's voids it.
func Precondition(s Setup) Observation {
	c := check{kind: "k01-precondition"}
	for _, r := range s.Relays {
		c.relayPod(r.Pod, s.Input[r.Pod.Name])
	}
	if len(c.fails) == 0 {
		c.setup(s)
	}
	return c.done()
}

// relayPod fails c unless Pod p takes one claim, from a template, and
// has the nodes of its input as its affinity.
func (c *check) relayPod(p corev1.Pod, input string) {
	claims := p.Spec.ResourceClaims
	if len(claims) != 1 || claims[0].ResourceClaimTemplateName == nil || claims[0].ResourceClaimName != nil {
		c.fail("%s does not take its claim from a template alone", p.Name)
	}
	if got := affinity(p); got != input {
		c.fail("%s has node affinity %q, not its input %q", p.Name, got, input)
	}
}

// setup voids c for each fact of s that is not K01's setup.
func (c *check) setup(s Setup) {
	if !maps.Equal(s.Input, s.Want) {
		c.voidf("precondition", "voip-relays reads %v, not %v", s.Input, s.Want)
	}
	blocks := map[string]int{}
	for _, eo := range s.Records {
		if o := eo.Spec.Owners; len(o) > 0 {
			blocks[o[len(o)-1].NodeName] += len(eo.Spec.Blocks)
		}
	}
	for _, w := range s.Workers {
		if blocks[w.Name] != 1 {
			c.voidf("precondition", "the inventory gives %s %d blocks, not 1", w.Name, blocks[w.Name])
		}
		for _, t := range w.Spec.Taints {
			if t.Effect != corev1.TaintEffectPreferNoSchedule {
				c.voidf("precondition", "%s has the taint %s", w.Name, t.ToString())
			}
		}
		free := w.Status.Allocatable.Cpu().DeepCopy()
		for _, p := range s.Pods {
			if p.Spec.NodeName == w.Name && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
				for _, ct := range p.Spec.Containers {
					free.Sub(*ct.Resources.Requests.Cpu())
				}
			}
		}
		if free.Sign() < 0 {
			c.voidf("precondition", "%s has %s CPU left, too little for a relay", w.Name, free.String())
		}
	}
	uids := map[string]bool{}
	for _, r := range s.Relays {
		uids[string(r.Claim.UID)] = true
		if !ownedBy(r.Claim, r.Pod) {
			c.voidf("precondition", "claim %s is not owned by its Pod %s %s", r.Claim.UID, r.Pod.Name, r.Pod.UID)
		}
	}
	if len(uids) != len(s.Relays) {
		c.voidf("precondition", "%d relays share %d claim UIDs", len(s.Relays), len(uids))
	}
}

// ownedBy reports whether Pod p is the controlling owner of claim cl.
func ownedBy(cl resourceapi.ResourceClaim, p corev1.Pod) bool {
	return slices.ContainsFunc(cl.OwnerReferences, func(o metav1.OwnerReference) bool {
		return o.Kind == "Pod" && o.UID == p.UID && o.Controller != nil && *o.Controller
	})
}

// affinity returns the nodes a Pod's required node affinity allows, as
// voip-relays lists them, or "-" for a form voip-controller does not make.
func affinity(p corev1.Pod) string {
	a := p.Spec.Affinity
	if a == nil || a.NodeAffinity == nil || a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return ""
	}
	var nodes []string
	for _, term := range a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
		f := term.MatchFields
		if len(term.MatchExpressions) > 0 || len(f) != 1 || f[0].Key != metav1.ObjectNameField || f[0].Operator != corev1.NodeSelectorOpIn || len(f[0].Values) != 1 {
			return "-"
		}
		nodes = append(nodes, f[0].Values[0])
	}
	if len(nodes) == 0 {
		return "-"
	}
	return strings.Join(nodes, ",")
}
