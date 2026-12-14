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
	"testing"

	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestBehind(t *testing.T) {
	n, ua, err := Behind(topology.G0a(), "ua-a", Rewrite)
	want := g0aNAT(Rewrite)
	want.Router = netip.MustParseAddr("10.77.11.2")
	if err != nil || n != want {
		t.Errorf("NAT %+v, %v; want %+v", n, err, want)
	}
	if ua.Name != "ua-a" || ua.IP != netip.MustParseAddr("10.77.11.21") || ua.RTPPort != 4000 {
		t.Errorf("UA %+v; want ua-a at 10.77.11.21 with RTP port 4000", ua)
	}
	wide := topology.G0a()
	wide.Subnet = netip.MustParsePrefix("10.77.0.0/16")
	last := topology.G0a()
	last.Subnet = netip.MustParsePrefix("10.77.255.0/24")
	for name, c := range map[string]struct {
		t    topology.Topology
		ua   string
		mode Mode
	}{
		"no UA":   {topology.G0a(), "ua-x", Preserve},
		"no mode": {topology.G0a(), "ua-a", "masquerade"},
		"wide":    {wide, "ua-a", Preserve},
		"no next": {last, "ua-a", Preserve},
	} {
		if n, _, err := Behind(c.t, c.ua, c.mode); err == nil {
			t.Errorf("%s: %+v, no error", name, n)
		}
	}
}
