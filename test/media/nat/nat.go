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

// Package nat puts a source NAT between a user agent and the rest of a
// media test's network, in a mode that keeps the user agent's UDP port or
// one that rewrites it.
package nat

import (
	"fmt"
	"net/netip"
)

// Mode is how a NAT maps a user agent's UDP source port.
type Mode string

const (
	// Preserve keeps the port unless the five-tuple is already in use.
	Preserve Mode = "preserve"
	// Rewrite maps every flow to a port from RewriteMin to RewriteMax.
	Rewrite Mode = "rewrite"
)

// RewriteMin and RewriteMax bound Rewrite's ports; no G0 UA port is in them.
const RewriteMin, RewriteMax = 40000, 40999

// Sysctls are what the NAT's network namespace needs: forwarding, and
// conntrack's UDP timeouts, which each new namespace takes from the
// kernel's build and not from the host.
var Sysctls = map[string]string{
	"net.ipv4.ip_forward":                           "1",
	"net.netfilter.nf_conntrack_udp_timeout":        "30",
	"net.netfilter.nf_conntrack_udp_timeout_stream": "120",
}

// NAT translates the UDP that leaves Inside, the user agent's private
// network, to its address Outside. Router is its address in Inside. If
// DropReturn is set, the NAT drops the UDP it forwards to that address,
// which breaks the return path of one flow and keeps its mapping.
type NAT struct {
	Mode            Mode
	Inside          netip.Prefix
	Outside, Router netip.Addr
	DropReturn      netip.AddrPort
}

// Table is the nft table of Ruleset, in family ip.
const Table = "dravoip_nat"

// Ruleset returns the nft script that sets n up. It uses snat and not
// masquerade, which forgets every mapping when a link goes down.
func (n NAT) Ruleset() (string, error) {
	to := n.Outside.String()
	switch n.Mode {
	case Preserve:
	case Rewrite:
		to += fmt.Sprintf(":%d-%d", RewriteMin, RewriteMax)
	default:
		return "", fmt.Errorf("no NAT mode %q", n.Mode)
	}
	var drop string
	if d := n.DropReturn; d.IsValid() {
		drop = fmt.Sprintf(`
	chain inbound {
		type filter hook forward priority filter; policy accept;
		ip daddr %s udp dport %d counter drop
	}`, d.Addr(), d.Port())
	}
	return fmt.Sprintf(`table ip %[4]s {
	chain post {
		type nat hook postrouting priority srcnat; policy accept;
		ip saddr %[1]s ip daddr != %[1]s meta l4proto udp snat to %[2]s
	}%[3]s
}
`, n.Inside, to, drop, Table), nil
}

// Check returns why n mapped inner to outer as its mode does not, or nil.
func (n NAT) Check(inner, outer netip.AddrPort) error {
	if outer.Addr() != n.Outside {
		return fmt.Errorf("%v is mapped to %v, not to %v", inner, outer, n.Outside)
	}
	switch p := outer.Port(); {
	case n.Mode == Preserve && p != inner.Port():
		return fmt.Errorf("%v is mapped to port %d in mode %s", inner, p, n.Mode)
	case n.Mode == Rewrite && (p < RewriteMin || p > RewriteMax):
		return fmt.Errorf("%v is mapped to port %d, outside %d-%d of mode %s", inner, p, RewriteMin, RewriteMax, n.Mode)
	case n.Mode != Preserve && n.Mode != Rewrite:
		return fmt.Errorf("no NAT mode %q", n.Mode)
	}
	return nil
}
