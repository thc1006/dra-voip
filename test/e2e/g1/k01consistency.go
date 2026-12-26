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
	"fmt"
	"net"
	"slices"
	"strconv"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/sockdiag"
)

// Bound is a relay with the endpoint.json it read and the event record
// of dra-voip-node on its node.
type Bound struct {
	Relay
	Endpoint files.Endpoint
	Record   []events.Event
}

// Consistency judges k01-consistency: for each relay, a slice of its Pod's
// node publishes the pool and device of its claim's allocation, its
// endpoint.json names its claim and device, and dra-voip-node saw a
// socket bound to its gateIngress while the claim was prepared. A record
// that may have lost that event voids it.
func Consistency(relays []Bound, published []resourceapi.ResourceSlice) Observation {
	c := check{kind: "k01-consistency"}
	for _, r := range relays {
		a := r.Claim.Status.Allocation
		if a == nil || len(a.Devices.Results) != 1 {
			c.fail("claim %s of %s is not allocated one device", r.Claim.UID, r.Pod.Name)
			continue
		}
		d := a.Devices.Results[0]
		if !slices.ContainsFunc(published, func(s resourceapi.ResourceSlice) bool {
			return s.Spec.Driver == d.Driver && s.Spec.Pool.Name == d.Pool && s.Spec.NodeName != nil && *s.Spec.NodeName == r.Pod.Spec.NodeName &&
				slices.ContainsFunc(s.Spec.Devices, func(dev resourceapi.Device) bool { return dev.Name == d.Device })
		}) {
			c.fail("no slice of node %s publishes %s/%s of %s's claim", r.Pod.Spec.NodeName, d.Pool, d.Device, r.Pod.Name)
		}
		if r.Endpoint.ClaimUID != string(r.Claim.UID) || r.Endpoint.DeviceName != d.Device {
			c.fail("%s read endpoint.json of claim %s and device %s, not %s and %s", r.Pod.Name, r.Endpoint.ClaimUID, r.Endpoint.DeviceName, r.Claim.UID, d.Device)
		}
		if len(r.Record) == 0 {
			c.voidf("observation-requirement", "dra-voip-node on %s recorded no events", r.Pod.Spec.NodeName)
			continue
		}
		lost := check{kind: c.kind}
		record, whole := lost.untilGap(r.Record, ofClaim(string(r.Claim.UID)))
		switch {
		case gateBound(record, string(r.Claim.UID), d.Device, r.Endpoint.GateIngress):
		case whole:
			c.fail("dra-voip-node on %s saw no socket bound to %s's gateIngress %v", r.Pod.Spec.NodeName, r.Pod.Name, r.Endpoint.GateIngress)
		default:
			c.void = append(c.void, lost.void...)
		}
	}
	return c.done()
}

// gateBound reports whether a socket-set event of block, while claim
// was prepared, lists a socket bound to the listener g. The next claim's
// relay on block binds the same listener.
func gateBound(record []events.Event, claim, block string, g files.EndpointListener) bool {
	proto, local := socketOf(g)
	prepared := false
	for _, e := range record {
		var d struct {
			Claim, CDIID, Block string
			Claims              []string
			Sockets             []struct {
				Proto sockdiag.Proto
				Local string
			}
		}
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch e.Kind {
		case "prepare-result":
			prepared = prepared || d.Claim == claim && d.CDIID != ""
		case "unprepare":
			prepared = prepared && !slices.Contains(d.Claims, claim)
		case "socket-set":
			if !prepared || d.Block != block {
				continue
			}
			for _, s := range d.Sockets {
				if s.Proto == proto && s.Local == local {
					return true
				}
			}
		}
	}
	return false
}

// socketOf returns the protocol and local address of a socket bound to
// listener g, as a socket-set event lists them.
func socketOf(g files.EndpointListener) (sockdiag.Proto, string) {
	return map[string]sockdiag.Proto{"UDP": sockdiag.UDP, "TCP": sockdiag.TCP}[g.Transport], net.JoinHostPort(g.BindIP, strconv.FormatInt(g.Port, 10))
}

// NoDupTuple judges k01-no-dup-tuple: no two relays on one node bind the
// same (bindIP, transport, port).
func NoDupTuple(relays []Bound) Observation {
	c := check{kind: "k01-no-dup-tuple"}
	seen := map[string]string{}
	for _, r := range relays {
		for _, l := range []files.EndpointListener{r.Endpoint.GateIngress, r.Endpoint.RelayBackend} {
			k := fmt.Sprintf("%s/%s/%d on %s", l.BindIP, l.Transport, l.Port, r.Pod.Spec.NodeName)
			if other, ok := seen[k]; ok {
				c.fail("%s and %s both bind %s", other, r.Pod.Name, k)
			}
			seen[k] = r.Pod.Name
		}
	}
	return c.done()
}
