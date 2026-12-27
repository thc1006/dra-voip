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

package nat

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Forward sends the UDP to ports First to Last of an Ingress's Public to
// the same port of To, or drops it if To is not set.
type Forward struct {
	First, Last uint16
	To          netip.Addr
}

// Ingress shares the address Public among relays by port range. Moving a
// range from one relay to another takes three rulesets: with the first
// relay as To, without a To, and with the second as To. Before the third,
// DeleteFlows deletes what Tracked returns of Flows, until that is nothing.
// A new ruleset alone does not reach a flow in conntrack, which goes on to
// the first relay and which that relay's own packets keep alive.
type Ingress struct {
	Public   netip.Addr
	Forwards []Forward
}

// IngressTable is the nft table of an Ingress's Ruleset, in family ip.
const IngressTable = "dravoip_ingress"

// Ruleset returns the nft script that replaces the forwards with in's. It
// drops before conntrack, so that a dropped packet keeps no flow alive.
func (in Ingress) Ruleset() (string, error) {
	var drops, dnats strings.Builder
	for i, f := range in.Forwards {
		if f.First == 0 || f.First > f.Last {
			return "", fmt.Errorf("ports %d-%d are no range", f.First, f.Last)
		}
		for _, o := range in.Forwards[:i] {
			if f.First <= o.Last && o.First <= f.Last {
				return "", fmt.Errorf("ports %d-%d overlap %d-%d", f.First, f.Last, o.First, o.Last)
			}
		}
		if f.To.IsValid() {
			fmt.Fprintf(&dnats, "\t\tip daddr %v udp dport %d-%d dnat to %v\n", in.Public, f.First, f.Last, f.To)
			continue
		}
		fmt.Fprintf(&drops, "\t\tip daddr %v udp dport %d-%d counter drop\n", in.Public, f.First, f.Last)
	}
	return fmt.Sprintf(`table ip %[1]s
delete table ip %[1]s
table ip %[1]s {
	chain revoked {
		type filter hook prerouting priority raw; policy accept;
%[2]s	}
	chain forward {
		type nat hook prerouting priority dstnat; policy accept;
%[3]s	}
}
`, IngressTable, &drops, &dnats), nil
}

// Tracked returns the flows of ms to ports first to last of in's Public.
// They are all there are only while no source NAT acts on a relay's packets.
func (in Ingress) Tracked(ms []Mapping, first, last uint16) []Mapping {
	return slices.DeleteFunc(slices.Clone(ms), func(m Mapping) bool {
		p := m.Remote.Port()
		return m.Remote.Addr() != in.Public || p < first || p > last
	})
}
