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
	"net/netip"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestBehind(t *testing.T) {
	for _, tc := range []struct{ ua, ip string }{{ua: "ua-a", ip: "10.77.11.21"}, {ua: "ua-b", ip: "10.77.11.22"}} {
		n, ua, err := Behind(topology.G0a(), tc.ua, Rewrite)
		want := g0aNAT(Rewrite)
		want.Router = netip.MustParseAddr("10.77.11.2")
		if tc.ua == "ua-b" {
			want.Outside = netip.MustParseAddr("10.77.10.22")
		}
		if err != nil || n != want {
			t.Errorf("Behind(%s): NAT %+v, %v; want %+v", tc.ua, n, err, want)
		}
		if ua.Name != tc.ua || ua.IP != netip.MustParseAddr(tc.ip) || ua.RTPPort != 4000 {
			t.Errorf("Behind(%s): UA %+v; want it at %s with RTP port 4000", tc.ua, ua, tc.ip)
		}
	}
	wide := topology.G0a()
	wide.Subnet = netip.MustParsePrefix("10.77.0.0/16")
	last := topology.G0a()
	last.Subnet = netip.MustParsePrefix("10.77.255.0/24")
	v6 := topology.G0a()
	v6.Subnet = netip.MustParsePrefix("fd00::/24")
	const notNext = "is not an IPv4 /24 with one after it"
	for name, tc := range map[string]struct {
		t    topology.Topology
		ua   string
		mode Mode
		want string
	}{
		"no UA":   {t: topology.G0a(), ua: "ua-x", mode: Preserve, want: `no UA "ua-x"`},
		"no mode": {t: topology.G0a(), ua: "ua-a", mode: "masquerade", want: `no NAT mode "masquerade"`},
		"wide":    {t: wide, ua: "ua-a", mode: Preserve, want: notNext},
		"no next": {t: last, ua: "ua-a", mode: Preserve, want: notNext},
		"IPv6":    {t: v6, ua: "ua-a", mode: Preserve, want: notNext},
	} {
		t.Run(name, func(t *testing.T) {
			if n, _, err := Behind(tc.t, tc.ua, tc.mode); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Behind = %+v, %v; want an error with %q", n, err, tc.want)
			}
		})
	}
}
