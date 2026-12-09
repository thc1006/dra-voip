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

	resourceapi "k8s.io/api/resource/v1"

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

// ReclaimControl judges k01-reclaim-control from the versions of the
// claims held and competitor that a watch saw, in order, from before the
// consumers of held were deleted: held, allocated, reserved and
// protected by the delete-protection finalizer at first, lost all three
// and stayed the same object, and competitor, unallocated until then,
// got held's device. A control that does not see this is void, never a
// fail.
func ReclaimControl(watched []resourceapi.ResourceClaim, held, competitor string, whole bool) Observation {
	c := check{kind: "k01-reclaim-control"}
	var h, w []resourceapi.ResourceClaim
	freed := false
	for _, cl := range watched {
		switch {
		case cl.Name == held:
			h = append(h, cl)
			freed = freed || cl.Status.Allocation == nil
		case cl.Name == competitor && !freed && cl.Status.Allocation != nil:
			c.voidf("environment-assumption", "the competitor's claim was allocated at resourceVersion %s, before the held claim was freed", cl.ResourceVersion)
			fallthrough
		case cl.Name == competitor:
			w = append(w, cl)
		}
	}
	if !whole || len(h) == 0 || len(w) == 0 {
		c.voidf("observation-requirement", "the watch broke or saw %d versions of the held claim and %d of the competitor's", len(h), len(w))
		return c.done()
	}
	first, last := h[0], h[len(h)-1]
	if first.Status.Allocation == nil || len(first.Status.Allocation.Devices.Results) != 1 || len(first.Status.ReservedFor) == 0 || !slices.Contains(first.Finalizers, resourceapi.Finalizer) {
		c.voidf("observation-requirement", "the held claim starts with allocation %v, reservedFor %v, finalizers %v",
			first.Status.Allocation, first.Status.ReservedFor, first.Finalizers)
		return c.done()
	}
	if last.UID != first.UID || last.Status.Allocation != nil || len(last.Status.ReservedFor) > 0 || slices.Contains(last.Finalizers, resourceapi.Finalizer) {
		c.voidf("environment-assumption", "the held claim ends as %s with allocation %v, reservedFor %v, finalizers %v",
			last.UID, last.Status.Allocation, last.Status.ReservedFor, last.Finalizers)
	}
	want := first.Status.Allocation.Devices.Results[0]
	if a := w[len(w)-1].Status.Allocation; a == nil || len(a.Devices.Results) != 1 ||
		a.Devices.Results[0].Driver != want.Driver || a.Devices.Results[0].Pool != want.Pool || a.Devices.Results[0].Device != want.Device {
		c.voidf("environment-assumption", "the competitor's claim ends with allocation %v, not of %s/%s/%s", a, want.Driver, want.Pool, want.Device)
	}
	return c.done()
}
