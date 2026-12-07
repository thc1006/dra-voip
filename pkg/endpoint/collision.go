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
)

// Rule names why a block cannot be published where it is placed.
type Rule string

const (
	// RulePublicTuple: media of blocks on two nodes share a realm, an
	// advertisedIP and a UDP port.
	RulePublicTuple Rule = "publicTuple"
	// RuleBindTuple: two sockets on one node share a transport and a port,
	// on the same address or a wildcard.
	RuleBindTuple Rule = "bindTuple"
)

// Placed is a block of an ownership record that Node owns.
type Placed struct {
	Node, Name string
	Block      Block
}

// HostListener is a socket on Node outside any block; Name says whose.
type HostListener struct {
	Node, Name, Transport string
	BindIP                netip.Addr
	Port                  uint16
}

// NodeReadyzPort is the TCP port of dra-voip-node's /readyz on 127.0.0.1.
const NodeReadyzPort = 9440

// NodeHostListeners returns the listeners every node has outside blocks.
func NodeHostListeners(node string) []HostListener {
	return []HostListener{{Node: node, Name: "dra-voip-node /readyz", Transport: "TCP", BindIP: loopback, Port: NodeReadyzPort}}
}

// Collision says that Field of the block Subject overlaps Other.
type Collision struct {
	Rule                  Rule
	Subject, Field, Other string
}

func (c Collision) String() string {
	return string(c.Rule) + ": " + c.Field + ": " + c.Subject + " with " + c.Other
}

// span is the ports one listener of a block binds.
type span struct {
	field, transport string
	ip               netip.Addr
	first, last      uint16
}

func spans(b Block) [3]span {
	return [3]span{
		{"media", "UDP", b.LocalIP, b.MediaFirst, b.MediaLast},
		{"gateIngress", b.GateIngress.Transport, b.GateIngress.BindIP, b.GateIngress.Port, b.GateIngress.Port},
		{"relayBackend", b.RelayBackend.Transport, b.RelayBackend.BindIP, b.RelayBackend.Port, b.RelayBackend.Port},
	}
}

func (s span) overlaps(t span) bool { return s.first <= t.last && t.first <= s.last }

// binds reports whether s and t cannot both be bound on one node. An
// IPv4-mapped address is its IPv4 address.
func (s span) binds(t span) bool {
	return s.transport == t.transport && s.overlaps(t) &&
		(s.ip.Unmap() == t.ip.Unmap() || s.ip.IsUnspecified() || t.ip.IsUnspecified())
}

// Collisions returns why cand cannot join existing, which must not hold it,
// given the host listeners of every node.
func Collisions(existing []Placed, host []HostListener, cand Placed) []Collision {
	var cs []Collision
	add := func(rule Rule, field, other string) {
		cs = append(cs, Collision{Rule: rule, Subject: cand.Name, Field: field, Other: other})
	}
	own := spans(cand.Block)
	for i, s := range own {
		for _, t := range own[i+1:] {
			if s.binds(t) {
				add(RuleBindTuple, s.field, cand.Name+" "+t.field)
			}
		}
		for _, h := range host {
			t := span{transport: h.Transport, ip: h.BindIP, first: h.Port, last: h.Port}
			if h.Node == cand.Node && s.binds(t) {
				add(RuleBindTuple, s.field, fmt.Sprintf("%s %s %s", h.Name, h.Transport, netip.AddrPortFrom(h.BindIP, h.Port)))
			}
		}
	}
	for _, p := range existing {
		public := p.Node != cand.Node && p.Block.Realm == cand.Block.Realm && p.Block.AdvertisedIP == cand.Block.AdvertisedIP
		for _, s := range own {
			for _, t := range spans(p.Block) {
				switch {
				case p.Node == cand.Node && s.binds(t):
					add(RuleBindTuple, s.field, p.Name+" "+t.field)
				case public && s.field == "media" && t.field == "media" && s.overlaps(t):
					add(RulePublicTuple, s.field, p.Name+" "+t.field)
				}
			}
		}
	}
	return cs
}
