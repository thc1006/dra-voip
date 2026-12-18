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

package g2

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/thc1006/dra-voip/test/media/topology"
)

// CallTopology is where G2 calls on the kind network run: the first n UAs
// of G0a with its tones, ua-a at .221, ua-b at .222 and so on, as in the
// demo's call, and Kamailio at kamailio, the control plane node, where the
// chart runs it on the host network. Kamailio picks the relay, so the
// topology has none.
func CallTopology(network string, subnet netip.Prefix, kamailio netip.Addr, n int) (topology.Topology, error) {
	subnet = subnet.Masked()
	if !subnet.Addr().Is4() || subnet.Bits() > 24 || !subnet.Contains(kamailio) {
		return topology.Topology{}, fmt.Errorf("subnet %v is not IPv4 of /24 or wider with Kamailio's %v", subnet, kamailio)
	}
	uas := topology.G0a().UAs
	if n < 1 || n > len(uas) {
		return topology.Topology{}, fmt.Errorf("%d UAs, want 1 to %d", n, len(uas))
	}
	t := topology.Topology{Network: network, Subnet: subnet, SIPPort: topology.G0a().SIPPort, Kamailio: topology.Host{Name: "kamailio", IP: kamailio}}
	for i, u := range uas[:n] {
		a := subnet.Addr().As4()
		a[3] = byte(221 + i)
		if u.IP = netip.AddrFrom4(a); u.IP == kamailio {
			return topology.Topology{}, fmt.Errorf("%s would have Kamailio's address %v", u.Name, kamailio)
		}
		t.UAs = append(t.UAs, u)
	}
	return t, nil
}

// UAList is the chart's kamailio.uaList for t: a line of group 1, the
// address alone and the SIP port for each UA.
func UAList(t topology.Topology) string {
	var b strings.Builder
	for _, u := range t.UAs {
		fmt.Fprintf(&b, "1 %v 32 %d\n", u.IP, t.SIPPort)
	}
	return b.String()
}
