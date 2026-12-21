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

package lab

import (
	"maps"
	"net/netip"
	"slices"

	"github.com/thc1006/dra-voip/test/media/nat"
)

// A UA behind a NAT runs in a network namespace of its VM, whose root
// namespace is the NAT.
const (
	UANatNetns = DomainPrefix + "uanat"
	UANatVeth  = "uanat0"
)

// UANatUp returns the commands, as root on the UA's VM, that put the UA
// at inner behind n: the namespace with inner on media0, routed through
// n.Router on the VM's end of the veth, n's ruleset and the sysctls.
func UANatUp(n nat.NAT, inner netip.Addr) ([][]string, error) {
	rules, err := n.Ruleset()
	if err != nil {
		return nil, err
	}
	bits := n.Inside.Bits()
	cmds := [][]string{
		{"install", "-d", "-m", "0755", "/run/netns"},
		{"ip", "netns", "add", UANatNetns},
		{"ip", "link", "add", UANatVeth, "type", "veth", "peer", "name", "media0", "netns", UANatNetns},
		{"ip", "addr", "add", netip.PrefixFrom(n.Router, bits).String(), "dev", UANatVeth},
		{"ip", "link", "set", UANatVeth, "up"},
		{"ip", "-n", UANatNetns, "addr", "add", netip.PrefixFrom(inner, bits).String(), "dev", "media0"},
		{"ip", "-n", UANatNetns, "link", "set", "lo", "up"},
		{"ip", "-n", UANatNetns, "link", "set", "media0", "up"},
		{"ip", "-n", UANatNetns, "route", "add", "default", "via", n.Router.String()},
	}
	// The nat table loads nf_conntrack; until then a UA VM has none of its sysctls.
	cmds = append(cmds, []string{"nft", rules})
	for _, k := range slices.Sorted(maps.Keys(nat.Sysctls)) {
		cmds = append(cmds, []string{"sysctl", "-w", k + "=" + nat.Sysctls[k]})
	}
	return cmds, nil
}

// UANatDown are the commands that remove the veth, the namespace and the
// table of UANatUp; the sysctls stay. The veth goes first: a deleted
// namespace frees its veth only later.
func UANatDown() [][]string {
	return [][]string{
		{"ip", "link", "delete", UANatVeth},
		{"ip", "netns", "delete", UANatNetns},
		{"nft", "delete", "table", "ip", nat.Table},
	}
}
