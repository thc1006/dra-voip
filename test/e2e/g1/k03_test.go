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
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestDistinct(t *testing.T) {
	// own returns relay name as K03 wants it, its claim made from its
	// template and allocated device.
	own := func(name, device string) (Made, Relay) {
		m := made(name, "")
		m.Pod.Spec.Affinity = nil
		m.Want, m.Got = map[string]string{"relay-1": "", "relay-2": ""}, map[string]string{"relay-1": "", "relay-2": ""}
		r := running(name, "pool", device)
		r.Pod.Spec.ResourceClaims = m.Pod.Spec.ResourceClaims
		r.Claim.ObjectMeta = metav1.ObjectMeta{Name: name + "-endpoint-x7k2p", GenerateName: name + "-endpoint-", UID: r.Pod.UID + "-claim",
			Annotations:     map[string]string{resourceapi.PodResourceClaimAnnotation: "endpoint"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Pod", Name: name, UID: r.Pod.UID, Controller: new(true)}}}
		return m, r
	}
	for _, tc := range []struct {
		name   string
		change func([]Made, []Relay)
		want   runjson.JudgmentResult
	}{
		{"each its own", func([]Made, []Relay) {}, "holds"},
		{"input read back otherwise", func(m []Made, _ []Relay) { m[1].Got = map[string]string{"relay-1": ""} }, "void"},
		{"Pod by resourceClaimName", func(m []Made, _ []Relay) {
			m[1].Pod.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "endpoint", ResourceClaimName: new("shared")}}
		}, "fail"},
		{"no claim made", func(_ []Made, r []Relay) { r[1].Claim = resourceapi.ResourceClaim{} }, "void"},
		{"one claim for both", func(_ []Made, r []Relay) { r[1].Claim = r[0].Claim }, "fail"},
		{"one device for both", func(_ []Made, r []Relay) { r[1].Claim.Status.Allocation = r[0].Claim.Status.Allocation }, "fail"},
		{"named, not generated", func(_ []Made, r []Relay) { r[1].Claim.GenerateName = "" }, "fail"},
		{"no pod-claim-name", func(_ []Made, r []Relay) { r[1].Claim.Annotations = nil }, "fail"},
		{"owned by the other Pod", func(_ []Made, r []Relay) { r[1].Claim.OwnerReferences[0].UID = r[0].Pod.UID }, "fail"},
		{"unallocated", func(_ []Made, r []Relay) { r[1].Claim.Status.Allocation = nil }, "fail"},
	} {
		m1, r1 := own("relay-1", "a0")
		m2, r2 := own("relay-2", "b0")
		made, relays := []Made{m1, m2}, []Relay{r1, r2}
		tc.change(made, relays)
		if o := Distinct(made, relays); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
