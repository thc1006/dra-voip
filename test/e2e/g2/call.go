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
	"cmp"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/thc1006/dra-voip/test/media/topology"
)

// CallTopology is where G2 calls on the kind network run: the first n of
// G0a's four UAs and then ua-e to ua-j, ua-a at .221, ua-b at .222 and so
// on, as in the demo's call, and Kamailio at kamailio, the control plane
// node, where the chart runs it on the host network. G0a has four tones,
// so ua-e to ua-j take those of ua-a on again. Kamailio picks the relay, so
// the topology has none.
func CallTopology(network string, subnet netip.Prefix, kamailio netip.Addr, n int) (topology.Topology, error) {
	subnet = subnet.Masked()
	if !subnet.Addr().Is4() || subnet.Bits() > 24 || !subnet.Contains(kamailio) {
		return topology.Topology{}, fmt.Errorf("subnet %v is not IPv4 of /24 or wider with Kamailio's %v", subnet, kamailio)
	}
	uas := topology.G0a().UAs
	for i, name := range moreUAs {
		u := uas[i]
		u.Name = name
		uas = append(uas, u)
	}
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

var moreUAs = []string{"ua-e", "ua-f", "ua-g", "ua-h", "ua-i", "ua-j"}

// LabTopology is where ten UAs run on the lab: G0b's, and moreUAs at their
// addresses again, as the lab host drops what a UA's VM sends from any other:
// ua-e to ua-h on SIP port 5070 and RTP port 4010, ua-i and ua-j on 5080
// and 4020.
func LabTopology() topology.Topology {
	t := topology.G0b()
	for i, name := range moreUAs {
		u := t.UAs[i]
		more := uint16(10 * (i/len(topology.G0b().UAs) + 1))
		u.Name, u.SIPPort, u.RTPPort = name, t.SIPPort+more, topology.G0b().UAs[0].RTPPort+more
		t.UAs = append(t.UAs, u)
	}
	return t
}

// UAList is the chart's kamailio.uaList for t: a line of group 1, the
// address alone and the SIP port for each UA.
func UAList(t topology.Topology) string {
	var b strings.Builder
	for _, u := range t.UAs {
		fmt.Fprintf(&b, "1 %v 32 %d\n", u.IP, cmp.Or(u.SIPPort, t.SIPPort))
	}
	return b.String()
}

// LabLoadUAs is the lines of the chart's kamailio.uaList for SIPp's UAC
// and UAS on the lab's ua-1 and ua-2, beside ua-a and ua-b there.
const LabLoadUAs = "1 10.77.0.21 32 5070\n1 10.77.0.22 32 5070\n"

// ExtraUAs is the lines of the chart's kamailio.uaList for UAs beside
// those of t, such as a load generator: one for each of specs,
// LAST_OCTET:PORT in t's subnet, at none of the addresses of G0a's UAs or
// t's and none twice. Two of them may share an address.
func ExtraUAs(t topology.Topology, specs []string) (string, error) {
	var b strings.Builder
	seen := map[[2]int]bool{}
	for _, spec := range specs {
		o, p, ok := strings.Cut(spec, ":")
		octet, oerr := strconv.Atoi(o)
		port, perr := strconv.Atoi(p)
		switch {
		case !ok || oerr != nil || perr != nil || octet < 1 || octet > 254 || port < 1 || port > 65535:
			return "", fmt.Errorf("extra UA %q is not LAST_OCTET:PORT", spec)
		case octet >= 221 && octet < 221+max(len(topology.G0a().UAs), len(t.UAs)):
			return "", fmt.Errorf("extra UA %q is at the address of a UA", spec)
		case seen[[2]int{octet, port}]:
			return "", fmt.Errorf("extra UA %q is given twice", spec)
		}
		seen[[2]int{octet, port}] = true
		a := t.Subnet.Addr().As4()
		a[3] = byte(octet)
		fmt.Fprintf(&b, "1 %v 32 %d\n", netip.AddrFrom4(a), port)
	}
	return b.String(), nil
}
