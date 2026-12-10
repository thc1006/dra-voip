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
	"strings"

	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/types"
)

// Distinct judges k03-distinct: voip-controller made the relays of one
// namespace as made checks them, and each Pod's claim is its own, made
// by the resource claim controller with a generated name, the
// pod-claim-name annotation and its Pod as controlling owner, and
// allocated a device no other relay holds. A relay without a claim had
// none made from its template within 60 s, which voids it.
func Distinct(made []Made, relays []Relay) Observation {
	c := check{kind: "k03-distinct"}
	for _, m := range made {
		c.made(m)
	}
	claims, devices := map[types.UID]string{}, map[string]string{}
	for _, r := range relays {
		cl := r.Claim
		if cl.UID == "" {
			c.voidf("environment-assumption", "the resource claim controller made no claim of %s within 60 s", r.Pod.Name)
			continue
		}
		if other, ok := claims[cl.UID]; ok {
			c.fail("%s and %s share claim %s", other, r.Pod.Name, cl.UID)
		}
		claims[cl.UID] = r.Pod.Name
		if cl.GenerateName == "" || !strings.HasPrefix(cl.Name, cl.GenerateName) {
			c.fail("claim %s of %s is named %s, not from GenerateName %q", cl.UID, r.Pod.Name, cl.Name, cl.GenerateName)
		}
		if cl.Annotations[resourceapi.PodResourceClaimAnnotation] == "" {
			c.fail("claim %s of %s has no %s annotation", cl.UID, r.Pod.Name, resourceapi.PodResourceClaimAnnotation)
		}
		if !ownedBy(cl, r.Pod) {
			c.fail("claim %s is not owned by its Pod %s %s", cl.UID, r.Pod.Name, r.Pod.UID)
		}
		al := cl.Status.Allocation
		if al == nil || len(al.Devices.Results) != 1 {
			c.fail("claim %s of %s is not allocated one device", cl.UID, r.Pod.Name)
			continue
		}
		d := al.Devices.Results[0]
		key := d.Driver + "/" + d.Pool + "/" + d.Device
		if other, ok := devices[key]; ok {
			c.fail("%s and %s both hold %s", other, r.Pod.Name, key)
		}
		devices[key] = r.Pod.Name
	}
	return c.done()
}
