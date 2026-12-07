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

package endpoint

import (
	"fmt"
	"net/netip"
	"slices"
)

const (
	// RuleHostRange: a port lies in a range the host keeps for itself.
	RuleHostRange Rule = "hostRange"
	// RuleLocalIPAbsent: the node has no interface with the block's localIP.
	RuleLocalIPAbsent Rule = "localIPAbsent"
)

// PortRange is the ports First to Last.
type PortRange struct{ First, Last uint16 }

// DefaultNodePortRange is the default of kube-apiserver's
// --service-node-port-range.
var DefaultNodePortRange = PortRange{30000, 32767}

// NodeFacts is what the planner knows of a node's host. NodePort is the
// cluster's NodePort range, nil if it was not given.
type NodeFacts struct {
	NodePort  *PortRange
	Ephemeral PortRange   // net.ipv4.ip_local_port_range
	Reserved  []PortRange // net.ipv4.ip_local_reserved_ports
	Addresses []netip.Addr
}

// HostCollisions returns why block name, b, cannot be published on a node
// with the facts f: a port of b in one of the host's ranges, or a localIP
// that is not among the node's addresses.
func HostCollisions(name string, b Block, f NodeFacts) []Collision {
	var cs []Collision
	if !slices.Contains(f.Addresses, b.LocalIP) {
		cs = append(cs, Collision{Rule: RuleLocalIPAbsent, Subject: name, Field: "localIP", Other: "node addresses"})
	}
	type named struct {
		name string
		PortRange
	}
	ranges := []named{{"ip_local_port_range", f.Ephemeral}}
	for _, r := range f.Reserved {
		ranges = append(ranges, named{"ip_local_reserved_ports", r})
	}
	if f.NodePort != nil {
		ranges = append(ranges, named{"service-node-port-range", *f.NodePort})
	}
	for _, s := range spans(b) {
		for _, r := range ranges {
			if s.overlaps(span{first: r.First, last: r.Last}) {
				cs = append(cs, Collision{Rule: RuleHostRange, Subject: name, Field: s.field, Other: fmt.Sprintf("%s %d-%d", r.name, r.First, r.Last)})
			}
		}
	}
	return cs
}
