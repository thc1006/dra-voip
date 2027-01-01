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
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

const (
	// RuleHostRange: a port lies in a range the host keeps for itself.
	RuleHostRange Rule = "hostRange"
	// RuleLocalIPAbsent: the node has no interface with the block's localIP.
	RuleLocalIPAbsent Rule = "localIPAbsent"
)

// PortRange is the ports First to Last.
type PortRange struct{ First, Last uint16 }

// ParsePortRange parses a port, FIRST-LAST or FIRST+OFFSET, as
// kube-apiserver does.
func ParsePortRange(s string) (PortRange, error) {
	a, b, sep := s, s, ""
	for _, c := range []string{"-", "+"} {
		if x, y, ok := strings.Cut(s, c); ok {
			a, b, sep = x, y, c
		}
	}
	first, err1 := strconv.ParseUint(strings.TrimSpace(a), 10, 16)
	last, err2 := strconv.ParseUint(strings.TrimSpace(b), 10, 16)
	if sep == "+" && err2 == nil {
		last += first
	}
	if err := errors.Join(err1, err2); err != nil || last < first || last > 65535 {
		return PortRange{}, fmt.Errorf("bad port range %q", s)
	}
	return PortRange{First: uint16(first), Last: uint16(last)}, nil
}

// DefaultNodePortRange is the default of kube-apiserver's
// --service-node-port-range.
var DefaultNodePortRange = PortRange{30000, 32767}

// NodeFacts is what the planner knows of a node's host. NodePort is the
// cluster's NodePort range, nil if it was not given. Metrics are the node's
// metrics listeners, if any.
type NodeFacts struct {
	NodePort              *PortRange
	Ephemeral             PortRange   // net.ipv4.ip_local_port_range
	Reserved              []PortRange // net.ipv4.ip_local_reserved_ports
	UnprivilegedPortStart uint16      // net.ipv4.ip_unprivileged_port_start
	Addresses             []netip.Addr
	Metrics               []HostListener
}

// ParsePortSysctls returns the facts that net.ipv4's ip_local_port_range,
// ip_local_reserved_ports and ip_unprivileged_port_start give, as /proc/sys
// prints them.
func ParsePortSysctls(local, reserved, unprivileged string) (NodeFacts, error) {
	var f NodeFacts
	first, last, _ := strings.Cut(strings.Join(strings.Fields(local), "-"), "-")
	var err error
	if f.Ephemeral, err = ParsePortRange(first + "-" + last); err != nil {
		return f, fmt.Errorf("ip_local_port_range: %w", err)
	}
	for p := range strings.SplitSeq(reserved, ",") {
		if p == "" {
			continue
		}
		r, err := ParsePortRange(p)
		if err != nil {
			return f, fmt.Errorf("ip_local_reserved_ports: %w", err)
		}
		f.Reserved = append(f.Reserved, r)
	}
	start, err := strconv.ParseUint(unprivileged, 10, 16)
	if err != nil {
		return f, fmt.Errorf("ip_unprivileged_port_start: %w", err)
	}
	f.UnprivilegedPortStart = uint16(start)
	return f, nil
}

// hostRange is one of the port ranges a host keeps for itself.
type hostRange struct {
	name string
	PortRange
}

// ranges returns the host ranges in f; NodePort only if it was given.
func (f NodeFacts) ranges() []hostRange {
	rs := []hostRange{{"ip_local_port_range", f.Ephemeral}}
	for _, r := range f.Reserved {
		rs = append(rs, hostRange{"ip_local_reserved_ports", r})
	}
	if f.NodePort != nil {
		rs = append(rs, hostRange{"service-node-port-range", *f.NodePort})
	}
	return rs
}

// HostCollisions returns why block name, b, cannot be published on a node
// with the facts f: a localIP that is not among the node's addresses, or
// what PortCollisions returns.
func HostCollisions(name string, b Block, f NodeFacts) []Collision {
	var cs []Collision
	if !slices.Contains(f.Addresses, b.LocalIP) {
		cs = append(cs, Collision{Rule: RuleLocalIPAbsent, Subject: name, Field: "localIP", Other: "node addresses"})
	}
	return append(cs, PortCollisions(name, b, f)...)
}

// PortCollisions returns the ports of block name, b, that lie in one of the
// host's ranges in f or below UnprivilegedPortStart, where the relay cannot
// bind.
func PortCollisions(name string, b Block, f NodeFacts) []Collision {
	var cs []Collision
	for _, s := range spans(b) {
		for _, r := range f.ranges() {
			if s.overlaps(span{first: r.First, last: r.Last}) {
				cs = append(cs, Collision{Rule: RuleHostRange, Subject: name, Field: s.field, Other: fmt.Sprintf("%s %d-%d", r.name, r.First, r.Last)})
			}
		}
		if s.first < f.UnprivilegedPortStart {
			cs = append(cs, Collision{Rule: RuleHostRange, Subject: name, Field: s.field, Other: fmt.Sprintf("ip_unprivileged_port_start %d", f.UnprivilegedPortStart)})
		}
	}
	return cs
}

// NodeCollisions returns why no block can be published on node, whether it
// has blocks or not: no NodePort range given, one of the node's own
// listeners (/readyz and f.Metrics) in a host range, or two of them that
// cannot both be bound.
func NodeCollisions(node string, f NodeFacts) []Collision {
	var cs []Collision
	add := func(rule Rule, other string) { cs = append(cs, Collision{Rule: rule, Subject: node, Other: other}) }
	if f.NodePort == nil {
		add(RuleHostRange, "service-node-port-range not given")
	}
	ls := append(NodeHostListeners(node), f.Metrics...)
	for i, h := range ls {
		for _, r := range f.ranges() {
			if r.First <= h.Port && h.Port <= r.Last {
				add(RuleHostRange, fmt.Sprintf("%s in %s %d-%d", h, r.name, r.First, r.Last))
			}
		}
		for _, k := range ls[i+1:] {
			if h.span().binds(k.span()) {
				add(RuleBindTuple, fmt.Sprintf("%s and %s", h, k))
			}
		}
	}
	return cs
}
