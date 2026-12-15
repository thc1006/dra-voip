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
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
)

// Made is a relay the test asked for with a Relay and the Pod that
// voip-controller made of it. Want and Got are the relays of the
// namespace's Relays, each with its nodes, as written and as read back
// after the write, and RV the resourceVersion of the write's reply, ""
// when it failed. Pod is nil when there was none 60 s
// after the write; After is from the write to its creationTimestamp.
type Made struct {
	Name      string
	Want, Got map[string]string
	RV        string
	Pod       *corev1.Pod
	After     time.Duration
}

// made fails c unless voip-controller made m's Pod within 60 s of the
// write, as relayPod checks it. An input that does not read back as
// written voids c instead.
func (c *check) made(m Made) {
	if m.RV == "" || !maps.Equal(m.Got, m.Want) {
		c.voidf("precondition", "the Relays written at resourceVersion %q read %v, not %v", m.RV, m.Got, m.Want)
		return
	}
	switch {
	case m.Pod == nil:
		c.fail("voip-controller made no Pod of %s within 60 s of resourceVersion %s", m.Name, m.RV)
		return
	case m.After > 60*time.Second:
		c.fail("voip-controller made %s %d ms after resourceVersion %s, over 60 s", m.Name, m.After.Milliseconds(), m.RV)
	}
	c.relayPod(*m.Pod, m.Want[m.Name])
}

// nodeOf returns the node of the slice that publishes device d, or "".
func nodeOf(published []resourceapi.ResourceSlice, d resourceapi.DeviceRequestAllocationResult) string {
	for _, s := range published {
		if s.Spec.Driver == d.Driver && s.Spec.Pool.Name == d.Pool && s.Spec.NodeName != nil &&
			slices.ContainsFunc(s.Spec.Devices, func(dev resourceapi.Device) bool { return dev.Name == d.Device }) {
			return *s.Spec.NodeName
		}
	}
	return ""
}

// holders counts, by node, the claims allocated a device of that node.
func holders(published []resourceapi.ResourceSlice, claims []resourceapi.ResourceClaim) map[string]int {
	n := map[string]int{}
	for _, cl := range claims {
		if a := cl.Status.Allocation; a != nil {
			for _, d := range a.Devices.Results {
				n[nodeOf(published, d)]++
			}
		}
	}
	return n
}

// WrongNode judges k02-pending-wrong-node: relay m, which may run only
// on node b, waits while a claim holds b's block and none holds a's. It
// stays Pending on no node with its claim unallocated, and each
// FailedScheduling event of it says that one node, b, cannot allocate
// its claim and that the others do not match its affinity or have a
// taint. A setup that is not that voids it, and only made is judged.
func WrongNode(m Made, w Waiter, events []corev1.Event, held map[string]int, a, b string, nodes int) Observation {
	c := check{kind: "k02-pending-wrong-node"}
	c.made(m)
	if held[b] == 0 || held[a] != 0 {
		c.voidf("precondition", "%s had %d claims and %s %d when %s was listed, not some and none", b, held[b], a, held[a], m.Name)
	}
	if len(c.void) > 0 {
		return c.done()
	}
	if !w.Whole || len(w.Pods) == 0 || len(w.Claims) == 0 {
		c.voidf("observation-requirement", "the watches of %s broke or saw %d Pod and %d claim versions", m.Name, len(w.Pods), len(w.Claims))
	}
	if len(events) == 0 {
		c.voidf("observation-requirement", "the scheduler recorded no FailedScheduling event of %s", m.Name)
	}
	for _, p := range w.Pods {
		if p.Spec.NodeName != "" || p.Status.Phase != corev1.PodPending {
			c.fail("%s was %s on node %q at resourceVersion %s", p.Name, p.Status.Phase, p.Spec.NodeName, p.ResourceVersion)
		}
	}
	for _, cl := range w.Claims {
		if cl.Status.Allocation != nil || len(cl.Status.ReservedFor) > 0 {
			c.fail("claim %s was allocated or reserved at resourceVersion %s", cl.UID, cl.ResourceVersion)
		}
	}
	for _, e := range events {
		n := unschedulable(e.Message)
		total, other := 0, 0
		for reason, count := range n {
			total += count
			// A Node name affinity leaves the other nodes out before the
			// filters; a label affinity names itself or the taint.
			if reason == "node(s) didn't satisfy plugin(s) [NodeAffinity]" || reason == "node(s) didn't match Pod's node affinity/selector" ||
				strings.HasPrefix(reason, "node(s) had untolerated taint") {
				other += count
			}
		}
		if n["cannot allocate all claims"] != 1 || other != nodes-1 || total != nodes {
			c.fail("the scheduler says %q, want 1 of %d nodes that cannot allocate all claims and the others off its affinity or tainted", e.Message, nodes)
		}
	}
	return c.done()
}

// Placed is a relay of K02 that may run only on Node, as it was once
// Ready; Ready is false when it was not Ready in time.
type Placed struct {
	Relay
	Name, Node string
	Ready      bool
}

// NodeBinding judges k02-node-binding: voip-controller made relay m as
// made checks it, and each relay runs on its node with a device that a
// slice of that node publishes. A claim that held a's block when m was
// listed voids it, and then only made is judged.
func NodeBinding(m Made, held map[string]int, a string, relays []Placed, published []resourceapi.ResourceSlice) Observation {
	c := check{kind: "k02-node-binding"}
	c.made(m)
	if held[a] != 0 {
		c.voidf("precondition", "%s had %d claims when %s was listed, not none", a, held[a], m.Name)
	}
	if len(c.void) > 0 {
		return c.done()
	}
	for _, r := range relays {
		if !r.Ready {
			c.fail("%s was not Ready within 300 s", r.Name)
			continue
		}
		if r.Pod.Spec.NodeName != r.Node {
			c.fail("%s runs on %s, not on %s", r.Name, r.Pod.Spec.NodeName, r.Node)
		}
		al := r.Claim.Status.Allocation
		if al == nil || len(al.Devices.Results) != 1 {
			c.fail("claim %s of %s is not allocated one device", r.Claim.UID, r.Name)
			continue
		}
		d := al.Devices.Results[0]
		if n := nodeOf(published, d); n != r.Pod.Spec.NodeName {
			c.fail("%s runs on %s with %s/%s, which a slice of %q publishes", r.Name, r.Pod.Spec.NodeName, d.Pool, d.Device, n)
		}
	}
	return c.done()
}
