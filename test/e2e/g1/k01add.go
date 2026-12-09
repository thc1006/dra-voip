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
	"encoding/json"
	"maps"
	"slices"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/equality"

	"github.com/thc1006/dra-voip/internal/events"
)

// Added is what K01's *-add branch measured on Node, where a block was
// added: the slices and the running relays before and after, the
// SHA-256 of their endpoint.json by name before and after, the waiting
// relay at the end and the event record of dra-voip-node on Node.
type Added struct {
	Node                      string
	SlicesBefore, SlicesAfter []resourceapi.ResourceSlice
	Before, After             []Relay
	Endpoints                 [2]map[string]string
	Waiter                    Relay
	Record                    []events.Event
}

// Add judges k01-add: Node publishes one new device without a taint and
// keeps the others, dra-voip-node made its block Available, the waiting
// relay runs on Node with it, and the running relays did not change. An
// input not measured voids it.
func Add(a Added) Observation {
	c := check{kind: "k01-add"}
	before, after := devices(a.SlicesBefore, a.Node), devices(a.SlicesAfter, a.Node)
	if len(before) == 0 || len(a.Record) == 0 || len(a.Before) == 0 || len(a.After) != len(a.Before) {
		c.voidf("observation-requirement", "measured %d devices of %s before, %d events and %d then %d running relays",
			len(before), a.Node, len(a.Record), len(a.Before), len(a.After))
	}
	for _, r := range a.Before {
		for i, sums := range a.Endpoints {
			if _, ok := sums[r.Pod.Name]; !ok {
				c.voidf("observation-requirement", "no hash of %s's endpoint.json %s", r.Pod.Name, []string{"before", "after"}[i])
			}
		}
	}
	if len(c.void) > 0 {
		return c.done()
	}
	var added []string
	for name := range after {
		if _, ok := before[name]; !ok {
			added = append(added, name)
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			c.fail("%s is no longer published on %s", name, a.Node)
		}
	}
	if len(added) != 1 {
		c.fail("%s publishes %v as new devices, not one", a.Node, added)
		return c.done()
	}
	if after[added[0]] {
		c.fail("%s is published with a taint on %s", added[0], a.Node)
	}
	if !slices.ContainsFunc(a.Record, func(e events.Event) bool {
		var d struct{ Block, To string }
		return e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == added[0] && d.To == "Available"
	}) {
		c.fail("dra-voip-node on %s never made %s Available", a.Node, added[0])
	}
	w := a.Waiter
	if al := w.Claim.Status.Allocation; !ready(w.Pod) || w.Pod.Spec.NodeName != a.Node || al == nil || len(al.Devices.Results) != 1 || al.Devices.Results[0].Device != added[0] {
		c.fail("%s is not Ready on %s with %s: phase %s, node %q, allocation %v", w.Pod.Name, a.Node, added[0], w.Pod.Status.Phase, w.Pod.Spec.NodeName, al)
	}
	for i, r := range a.Before {
		if r.Claim.UID != a.After[i].Claim.UID ||
			!equality.Semantic.DeepEqual(r.Claim.Status.Allocation, a.After[i].Claim.Status.Allocation) {
			c.fail("%s's claim or allocation changed", r.Pod.Name)
		}
	}
	if !maps.Equal(a.Endpoints[0], a.Endpoints[1]) {
		c.fail("the running relays' endpoint.json went from %v to %v", a.Endpoints[0], a.Endpoints[1])
	}
	return c.done()
}

// devices returns the devices of dra.voip that node publishes, and
// whether each has a taint.
func devices(published []resourceapi.ResourceSlice, node string) map[string]bool {
	out := map[string]bool{}
	for _, s := range published {
		if s.Spec.Driver != "dra.voip" || s.Spec.NodeName == nil || *s.Spec.NodeName != node {
			continue
		}
		for _, d := range s.Spec.Devices {
			out[d.Name] = len(d.Taints) > 0
		}
	}
	return out
}

func ready(p corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return p.Status.Phase == corev1.PodRunning && c.Status == corev1.ConditionTrue
		}
	}
	return false
}
