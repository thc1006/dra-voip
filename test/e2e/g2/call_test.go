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
	top, err := CallTopology("dravoip-g2-e2e", netip.MustParsePrefix("10.89.0.1/24"), cp, 2)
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
	four, err := CallTopology("n", netip.MustParsePrefix("10.89.0.0/24"), cp, 4)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := UAList(four), "1 10.89.0.221 32 5060\n1 10.89.0.222 32 5060\n1 10.89.0.223 32 5060\n1 10.89.0.224 32 5060\n"; got != want {
		t.Errorf("UA list of 4 %q, want %q", got, want)
	}
	if d, err := four.UA("ua-d"); err != nil || d.Tone != 3 {
		t.Errorf("ua-d %+v, %v; want G0a's tone 3", d, err)
	}
	six, err := CallTopology("n", netip.MustParsePrefix("10.89.0.0/24"), cp, 6)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := UAList(six), UAList(four)+"1 10.89.0.225 32 5060\n1 10.89.0.226 32 5060\n"; got != want {
		t.Errorf("UA list of 6 %q, want %q", got, want)
	}
	if e, err := six.UA("ua-e"); err != nil || e.Tone != 0 {
		t.Errorf("ua-e %+v, %v; want ua-a's tone 0", e, err)
	}
	if f, err := six.UA("ua-f"); err != nil || f.Tone != 1 {
		t.Errorf("ua-f %+v, %v; want ua-b's tone 1", f, err)
	}
	ten, err := CallTopology("n", netip.MustParsePrefix("10.89.0.0/24"), cp, 10)
	if err != nil {
		t.Fatal(err)
	}
	if h, err := ten.UA("ua-h"); err != nil || h.Tone != 3 || h.IP != netip.MustParseAddr("10.89.0.228") {
		t.Errorf("ua-h %+v, %v; want ua-d's tone 3 at .228", h, err)
	}
	if j, err := ten.UA("ua-j"); err != nil || j.Tone != 1 || j.IP != netip.MustParseAddr("10.89.0.230") {
		t.Errorf("ua-j %+v, %v; want ua-b's tone 1 at .230", j, err)
	}
	if _, err := ExtraUAs(six, []string{"225:5060"}); err == nil || !strings.Contains(err.Error(), "at the address of a UA") {
		t.Errorf("extra UA at ua-e's address: %v", err)
	}
	for _, tc := range []struct {
		name, subnet, kamailio string
		uas                    int
		want                   string
	}{
		{name: "narrow subnet", subnet: "10.89.0.0/25", kamailio: "10.89.0.4", uas: 2, want: "not IPv4 of /24 or wider"},
		{name: "IPv6 subnet", subnet: "fc00:f853:ccd:e793::/64", kamailio: "10.89.0.4", uas: 2, want: "not IPv4"},
		{name: "Kamailio outside", subnet: "10.89.0.0/24", kamailio: "10.89.1.4", uas: 2, want: "not IPv4 of /24 or wider with Kamailio's 10.89.1.4"},
		{name: "Kamailio at a UA's address", subnet: "10.89.0.0/24", kamailio: "10.89.0.222", uas: 2, want: "ua-b would have Kamailio's address"},
		{name: "Kamailio at ua-d's address", subnet: "10.89.0.0/24", kamailio: "10.89.0.224", uas: 4, want: "ua-d would have Kamailio's address"},
		{name: "Kamailio at ua-f's address", subnet: "10.89.0.0/24", kamailio: "10.89.0.226", uas: 6, want: "ua-f would have Kamailio's address"},
		{name: "no UA", subnet: "10.89.0.0/24", kamailio: "10.89.0.4", uas: 0, want: "0 UAs, want 1 to 10"},
		{name: "more UAs than ua-j", subnet: "10.89.0.0/24", kamailio: "10.89.0.4", uas: 11, want: "11 UAs, want 1 to 10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CallTopology("n", netip.MustParsePrefix(tc.subnet), netip.MustParseAddr(tc.kamailio), tc.uas)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("CallTopology(%s, %s) = %v, want %q", tc.subnet, tc.kamailio, err, tc.want)
			}
		})
	}
}
