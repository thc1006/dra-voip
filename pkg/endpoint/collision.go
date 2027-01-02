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

// Rule names why a block cannot be published where it is placed.
type Rule string

const (
	// RulePublicTuple: media of two blocks share a realm, an advertisedIP and
	// a UDP port, on one node or two.
	RulePublicTuple Rule = "publicTuple"
	// RuleBindTuple: two sockets on one node share a transport and a port,
	// on the same address or a wildcard.
	RuleBindTuple Rule = "bindTuple"
	// RuleSetIDReuse: the set id belongs to another block, retired or not.
	RuleSetIDReuse Rule = "setIDReuse"
	// RuleGateReuse: another block, retired or not, has the same gate URL
	// (transport, bindIP and port), or a retired gate holds the port.
	RuleGateReuse Rule = "gateReuse"
	// RuleRetiredUnclean: the ports of a block that did not retire clean.
	RuleRetiredUnclean Rule = "retiredUnclean"
	// RuleMaxBlocks: the ownership record would hold more than MaxBlocks.
	RuleMaxBlocks Rule = "maxBlocks"
)

// MaxBlocks is the most blocks one ownership record holds.
const MaxBlocks = 256

// Placed is a block of an ownership record that Node owns. Clean says
// whether a retired block retired clean; it is nil until the record's
// status lists the retirement, which counts as not clean.
type Placed struct {
	Node, Name string
	Block      Block
	Retired    bool
	Clean      *bool
}

// HostListener is a socket on Node outside any block; Name says whose.
type HostListener struct {
	Node, Name, Transport string
	BindIP                netip.Addr
	Port                  uint16
}

func (h HostListener) String() string {
	return fmt.Sprintf("%s %s %s", h.Name, h.Transport, netip.AddrPortFrom(h.BindIP, h.Port))
}

func (h HostListener) span() span {
	return span{transport: h.Transport, ip: h.BindIP, first: h.Port, last: h.Port}
}

// NodeReadyzPort is the TCP port of dra-voip-node's /readyz on 127.0.0.1.
const NodeReadyzPort = 9440

// NodeHostListeners returns the listeners every node has outside blocks.
func NodeHostListeners(node string) []HostListener {
	return []HostListener{{Node: node, Name: "dra-voip-node /readyz", Transport: "TCP", BindIP: loopback, Port: NodeReadyzPort}}
}

// OneRecord fails when records, the number of records whose last owner
// is node, is more than one: dra-voip-node serves one.
func OneRecord(node string, records int) error {
	if records > 1 {
		return fmt.Errorf("node %s owns %d records; one is supported", node, records)
	}
	return nil
}

// ReenrollReason is the reason of the Event dra-voip-node sends while the
// last owner of its record has a lower incarnation than its own, or the
// record is not on the API server.
const ReenrollReason = "ReenrollNeeded"

// OlderOwner is the reason of the conflict that the node adds to its record
// while the last owner has a lower incarnation than its own.
const OlderOwner = "OlderOwner"

const (
	reenrollReport = "record %s has an older owner than this node: reenroll it with machine UUID %s and incarnation %d"
	enrollReport   = "record %s is not on the API server: enroll it again with machine UUID %s and incarnation %d"
)

// ReenrollReport is the message of that Event: the machine UUID and
// incarnation that a reenroll of record appends.
func ReenrollReport(record, machineUUID string, incarnation int64) string {
	return fmt.Sprintf(reenrollReport, record, machineUUID, incarnation)
}

// EnrollReport is the message of that Event while record is not on the
// API server: the machine UUID and incarnation to enroll it with again.
func EnrollReport(record, machineUUID string, incarnation int64) string {
	return fmt.Sprintf(enrollReport, record, machineUUID, incarnation)
}

// ParseReport returns the values of msg if it is a ReenrollReport or an
// EnrollReport.
func ParseReport(msg string) (record, machineUUID string, incarnation int64, ok bool) {
	for _, form := range []string{reenrollReport, enrollReport} {
		_, err := fmt.Sscanf(msg, form, &record, &machineUUID, &incarnation)
		if err == nil && fmt.Sprintf(form, record, machineUUID, incarnation) == msg {
			return record, machineUUID, incarnation, true
		}
	}
	return "", "", 0, false
}

// Collision says that Field of the block Subject overlaps Other.
type Collision struct {
	Rule                  Rule
	Subject, Field, Other string
}

func (c Collision) String() string {
	head := string(c.Rule)
	if c.Field != "" {
		head += ": " + c.Field
	}
	return head + ": " + c.Subject + " with " + c.Other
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
		if c := (Collision{Rule: rule, Subject: cand.Name, Field: field, Other: other}); !slices.Contains(cs, c) {
			cs = append(cs, c)
		}
	}
	own := spans(cand.Block)
	for i, s := range own {
		for _, t := range own[i+1:] {
			if s.binds(t) {
				add(RuleBindTuple, s.field, cand.Name+" "+t.field)
			}
		}
		for _, h := range host {
			if h.Node == cand.Node && s.binds(h.span()) {
				add(RuleBindTuple, s.field, h.String())
			}
		}
	}
	n := 1 // blocks in cand's record
	for _, p := range existing {
		if p.Block.Realm == cand.Block.Realm && p.Block.LocalIP == cand.Block.LocalIP {
			n++
		}
		if p.Block.KamailioSetID == cand.Block.KamailioSetID {
			add(RuleSetIDReuse, "kamailioSetID", p.Name)
		}
		if p.Block.GateIngress == cand.Block.GateIngress {
			add(RuleGateReuse, "gateIngress", p.Name+" gateIngress")
		}
		public := p.Block.Realm == cand.Block.Realm && p.Block.AdvertisedIP == cand.Block.AdvertisedIP
		for _, s := range own {
			for _, t := range spans(p.Block) {
				var rule Rule
				switch {
				case p.Node == cand.Node && s.binds(t):
					rule = RuleBindTuple
				case public && s.field == "media" && t.field == "media" && s.overlaps(t):
					rule = RulePublicTuple
				default:
					continue
				}
				if rule = retired(p, t, rule); rule != "" {
					add(rule, s.field, p.Name+" "+t.field)
				}
			}
		}
	}
	if n > MaxBlocks {
		add(RuleMaxBlocks, "", cand.Block.Realm+"."+cand.Block.LocalIP.String())
	}
	return cs
}

// retired returns the rule for an overlap with listener t of p, or "" if
// p's retirement frees the port. A retired gate stays taken; other ports
// are free after a clean retirement and held after any other, including one
// that status does not list yet.
func retired(p Placed, t span, rule Rule) Rule {
	switch {
	case !p.Retired:
		return rule
	case t.field == "gateIngress":
		return RuleGateReuse
	case p.Clean != nil && *p.Clean:
		return ""
	}
	return RuleRetiredUnclean
}
