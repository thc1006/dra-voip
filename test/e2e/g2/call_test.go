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
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

func TestCallTopology(t *testing.T) {
	cp := netip.MustParseAddr("10.89.0.4")
	top, err := CallTopology("dravoip-g2-e2e", netip.MustParsePrefix("10.89.0.1/24"), cp)
	if err != nil {
		t.Fatal(err)
	}
	if top.Subnet.String() != "10.89.0.0/24" || top.Kamailio.IP != cp || len(top.Relays) != 0 {
		t.Errorf("subnet %v, Kamailio %v, relays %v; want 10.89.0.0/24, %v and none", top.Subnet, top.Kamailio.IP, top.Relays, cp)
	}
	if got, want := UAList(top), "1 10.89.0.221 32 5060\n1 10.89.0.222 32 5060\n"; got != want {
		t.Errorf("UA list %q, want %q", got, want)
	}
	// G0a's pjsua arguments take the topology: through Kamailio to ua-b.
	args, err := g0a.CallerArgs(top, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(args, " "); !strings.Contains(s, "--outbound=sip:10.89.0.4;lr") || !strings.HasSuffix(s, " sip:ua-b@10.89.0.222") {
		t.Errorf("caller arguments %q", s)
	}
	for _, tc := range []struct{ name, subnet, kamailio, want string }{
		{name: "narrow subnet", subnet: "10.89.0.0/25", kamailio: "10.89.0.4", want: "not IPv4 of /24 or wider"},
		{name: "IPv6 subnet", subnet: "fc00:f853:ccd:e793::/64", kamailio: "10.89.0.4", want: "not IPv4"},
		{name: "Kamailio outside", subnet: "10.89.0.0/24", kamailio: "10.89.1.4", want: "not IPv4 of /24 or wider with Kamailio's 10.89.1.4"},
		{name: "Kamailio at a UA's address", subnet: "10.89.0.0/24", kamailio: "10.89.0.222", want: "ua-b would have Kamailio's address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CallTopology("n", netip.MustParsePrefix(tc.subnet), netip.MustParseAddr(tc.kamailio))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("CallTopology(%s, %s) = %v, want %q", tc.subnet, tc.kamailio, err, tc.want)
			}
		})
	}
}
