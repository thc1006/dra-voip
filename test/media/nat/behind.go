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

	"github.com/thc1006/dra-voip/test/media/topology"
)

// Behind puts UA name of t behind a NAT of mode m, which takes the UA's
// address. It returns the NAT, whose Inside is the /24 after t's subnet,
// and the UA with the same host number there. The router is host 2.
func Behind(t topology.Topology, name string, m Mode) (NAT, topology.UA, error) {
	ua, err := t.UA(name)
	if err != nil {
		return NAT{}, ua, err
	}
	if t.Subnet.Bits() != 24 || !t.Subnet.Addr().Is4() || t.Subnet.Addr().As4()[2] == 255 {
		return NAT{}, ua, fmt.Errorf("%s: subnet %v is not an IPv4 /24 with one after it", t.Network, t.Subnet)
	}
	in := t.Subnet.Addr().As4()
	in[2]++
	host := func(last byte) netip.Addr {
		in[3] = last
		return netip.AddrFrom4(in)
	}
	n := NAT{Mode: m, Inside: netip.PrefixFrom(host(0), 24), Outside: ua.IP, Router: host(2)}
	if _, err := n.Ruleset(); err != nil {
		return NAT{}, ua, err
	}
	ua.IP = host(ua.IP.As4()[3])
	return n, ua, nil
}
