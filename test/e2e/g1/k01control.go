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
	"fmt"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// TrapControl judges k01-trap-control: the relays, Pods that share one
// named claim, are on one node with the claim allocated one device, and
// K01's setup check finds that they share it. A control that does not
// see this is void, never a fail.
func TrapControl(s Setup) Observation {
	c := check{kind: "k01-trap-control"}
	nodes := map[string]bool{}
	for _, r := range s.Relays {
		nodes[r.Pod.Spec.NodeName] = true
		if a := r.Claim.Status.Allocation; a == nil || len(a.Devices.Results) != 1 {
			c.voidf("environment-assumption", "claim %s of %s is not allocated one device", r.Claim.UID, r.Pod.Name)
		}
	}
	if len(nodes) != 1 || nodes[""] {
		c.voidf("environment-assumption", "the Pods are on the nodes %v, not on one", nodes)
	}
	p := check{kind: "k01-precondition"}
	p.setup(s)
	shared := fmt.Sprintf("%d relays share 1 claim UIDs", len(s.Relays))
	if !slices.ContainsFunc(p.void, func(r runjson.Reason) bool { return strings.HasSuffix(string(r), shared) }) {
		c.voidf("environment-assumption", "K01's setup check did not find one claim for %d Pods: %q", len(s.Relays), p.void)
	}
	return c.done()
}
