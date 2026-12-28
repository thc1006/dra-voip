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
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/equality"

	"github.com/thc1006/dra-voip/hack/demo/inventory"
	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Added is what K01's *-add branch measured on Node, where a block was
// added: the slices and the running relays before and after, every
// version of the slices a watch saw from the add until the waiting relay
// was Ready and whether it ran throughout, the SHA-256 of the running
// relays' endpoint.json by name before and after, the waiting relay at
// the end and the event record of dra-voip-node on Node.
type Added struct {
	Node                      string
	SlicesBefore, SlicesAfter []resourceapi.ResourceSlice
	Watched                   []resourceapi.ResourceSlice
	Whole                     bool
	Before, After             []Relay
	Endpoints                 [2]map[string]string
	Waiter                    Relay
	Record                    []events.Event
}

// addedInput returns what the files of a *-add run hold.
func addedInput(f *runFiles) Added {
	var eo v1alpha1.EndpointOwnership
	f.decode("record-added.json", &eo)
	before, after := f.snapshot("3-pending"), f.snapshot("4-added")
	a := Added{
		SlicesBefore: before.slices,
		SlicesAfter:  after.slices,
		Watched:      watchedBy[resourceapi.ResourceSlice](f, "slices"),
		Whole:        f.whole("slices"),
		Waiter:       after.relay("voip-ns1", "relay-3"),
	}
	if n := len(eo.Spec.Owners); n > 0 {
		a.Node = eo.Spec.Owners[n-1].NodeName
	}
	a.Record = f.record("dra-voip-node-" + a.Node)
	a.Before, a.Endpoints[0] = before.running(f, "before-add")
	a.After, a.Endpoints[1] = after.running(f, "after-add")
	return a
}

// running returns relay-1 and relay-2 in the snapshot and, by name, the
// SHA-256 of the endpoint.json that each read at when, as far as they were
// there.
func (s snapshot) running(f *runFiles, when string) ([]Relay, map[string]string) {
	var relays []Relay
	sums := map[string]string{}
	for _, rl := range []struct{ ns, name string }{{"voip-ns1", "relay-1"}, {"voip-ns2", "relay-2"}} {
		if r := s.relay(rl.ns, rl.name); r.Claim.Name != "" {
			relays = append(relays, r)
		}
		path := "containers/" + rl.name + "-endpoint-" + when + ".json"
		if _, err := os.Stat(filepath.Join(f.dir, path)); err == nil {
			sums[rl.name] = fmt.Sprintf("%x", sha256.Sum256(f.read(path)))
		}
	}
	return relays, sums
}

// Add judges k01-add: Node publishes one new device, first without a
// taint, and keeps the others, dra-voip-node made its block Available,
// the waiting relay runs on Node with it, and the running relays relay-1
// and relay-2 did not change. An input not measured voids it, and so does
// a slice watch that broke, unless what was seen fails it. A watch that
// did not see the device's first version leaves it to the node's record.
func Add(a Added) Observation {
	c := check{kind: "k01-add"}
	before, after := devices(a.SlicesBefore, a.Node), devices(a.SlicesAfter, a.Node)
	if len(before) == 0 || len(a.Record) == 0 {
		c.voidf("observation-requirement", "measured %d devices of %s before and %d events", len(before), a.Node, len(a.Record))
	}
	for i, relays := range [][]Relay{a.Before, a.After} {
		when := []string{"before", "after"}[i]
		for j, name := range []string{"relay-1", "relay-2"} {
			if len(relays) != 2 || relays[j].Pod.Name != name {
				c.voidf("observation-requirement", "%s was not measured %s", name, when)
			}
			if _, ok := a.Endpoints[i][name]; !ok {
				c.voidf("observation-requirement", "no hash of %s's endpoint.json %s", name, when)
			}
		}
	}
	if len(c.void) > 0 {
		return c.done()
	}
	watchBroke(&c, "the slices", a.Watched, a.Whole)
	var added []string
	for name := range after {
		if _, ok := before[name]; !ok {
			added = append(added, name)
		}
	}
	slices.Sort(added)
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if _, ok := after[name]; !ok {
			c.fail("%s is no longer published on %s", name, a.Node)
		}
	}
	if len(added) != 1 {
		c.fail("%s publishes %v as new devices, not one", a.Node, added)
		return c.done()
	}
	// Once the waiting relay has the device it is Starting and tainted,
	// so only its first version shows whether it was published Available.
	first := slices.IndexFunc(a.Watched, func(s resourceapi.ResourceSlice) bool {
		_, ok := devices([]resourceapi.ResourceSlice{s}, a.Node)[added[0]]
		return ok
	})
	switch {
	case first < 0:
		c.voidf("observation-requirement", "the slice watch never saw %s on %s", added[0], a.Node)
		if t := firstTaints(a.Record, added[0]); t != "" {
			c.fail("dra-voip-node on %s first published %s with the taints %s", a.Node, added[0], t)
		}
	case devices(a.Watched[first:first+1], a.Node)[added[0]]:
		c.fail("%s is first published with a taint on %s", added[0], a.Node)
	}
	if !slices.ContainsFunc(a.Record, func(e events.Event) bool {
		var d struct{ Block, To string }
		return e.Kind == "block-state" && json.Unmarshal(e.Data, &d) == nil && d.Block == added[0] && d.To == "Available"
	}) {
		if _, whole := c.untilGap(a.Record, anyEvent); whole {
			c.fail("dra-voip-node on %s never made %s Available", a.Node, added[0])
		}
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

// firstTaints returns the taints of device in the first publish-resources
// event that has it, or "" unless record, which has events, is whole and
// an earlier such event does not have it.
func firstTaints(record []events.Event, device string) string {
	if _, whole := Since(record, record[0]); !whole {
		return ""
	}
	without := false
	for _, e := range record {
		var d struct{ Devices map[string]string }
		if e.Kind != "publish-resources" || json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		if t, ok := d.Devices[device]; ok {
			if without {
				return t
			}
			return ""
		}
		without = true
	}
	return ""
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

// NextBlock returns the block that an *-add variant gives eo after its
// last one: as many media ports after them, where inventory.SkipHeld puts
// them, the next gateIngress and relayBackend ports and a set ID that no
// block of all has, under its device name.
func NextBlock(eo v1alpha1.EndpointOwnership, all []v1alpha1.EndpointOwnership) (v1alpha1.BlockEntry, error) {
	if len(eo.Spec.Blocks) == 0 {
		return v1alpha1.BlockEntry{}, fmt.Errorf("%s has no block", eo.Name)
	}
	e := eo.Spec.Blocks[len(eo.Spec.Blocks)-1]
	width := e.MediaLast - e.MediaFirst + 1
	e.MediaFirst = inventory.SkipHeld(e.MediaLast+1, width)
	e.MediaLast = e.MediaFirst + width - 1
	e.GateIngress.Port++
	e.RelayBackend.Port++
	for _, r := range all {
		for _, o := range r.Spec.Blocks {
			e.KamailioSetID = max(e.KamailioSetID, o.KamailioSetID+1)
		}
	}
	return withDeviceName(eo, e)
}

// withDeviceName returns e, a block of eo, with its device name.
func withDeviceName(eo v1alpha1.EndpointOwnership, e v1alpha1.BlockEntry) (v1alpha1.BlockEntry, error) {
	b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: eo.Spec.Realm, LocalIP: eo.Spec.LocalIP, AdvertisedIP: e.AdvertisedIP,
		MediaFirst: e.MediaFirst, MediaLast: e.MediaLast, KamailioSetID: int64(e.KamailioSetID), Authority: e.Authority,
		GateIngress:  endpoint.RawListener{Transport: e.GateIngress.Transport, BindIP: e.GateIngress.BindIP, Port: int64(e.GateIngress.Port)},
		RelayBackend: endpoint.RawListener{Transport: e.RelayBackend.Transport, BindIP: e.RelayBackend.BindIP, Port: int64(e.RelayBackend.Port)}})
	e.Name = endpoint.DeviceName(b)
	return e, err
}
