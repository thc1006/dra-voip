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

package topology_test

import (
	"net/netip"
	"testing"

	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestG0aAddresses(t *testing.T) {
	g := topology.G0a()
	if g.Network != "dravoip-g0a" || g.Subnet != netip.MustParsePrefix("10.77.10.0/24") || g.SIPPort != 5060 {
		t.Fatalf("network %q %v SIP port %d", g.Network, g.Subnet, g.SIPPort)
	}
	want := map[string]string{
		"kamailio": "10.77.10.5",
		"relay-1":  "10.77.10.11",
		"relay-2":  "10.77.10.12",
		"ua-a":     "10.77.10.21",
		"ua-b":     "10.77.10.22",
		"ua-c":     "10.77.10.23",
		"ua-d":     "10.77.10.24",
		"injector": "10.77.10.30",
	}
	hosts := []topology.Host{g.Kamailio, g.Injector}
	for _, r := range g.Relays {
		hosts = append(hosts, r.Host)
	}
	for _, u := range g.UAs {
		hosts = append(hosts, u.Host)
	}
	if len(hosts) != len(want) {
		t.Fatalf("%d hosts, want %d", len(hosts), len(want))
	}
	gateway := g.Subnet.Addr().Next()
	broadcast := netip.MustParseAddr("10.77.10.255")
	seen := map[netip.Addr]string{}
	for _, h := range hosts {
		if w, ok := want[h.Name]; !ok || h.IP != netip.MustParseAddr(w) {
			t.Errorf("%s is %v, want %s", h.Name, h.IP, w)
		}
		if !g.Subnet.Contains(h.IP) {
			t.Errorf("%s %v outside %v", h.Name, h.IP, g.Subnet)
		}
		if h.IP == g.Subnet.Addr() || h.IP == broadcast || h.IP == gateway {
			t.Errorf("%s uses reserved address %v", h.Name, h.IP)
		}
		if o, dup := seen[h.IP]; dup {
			t.Errorf("%s and %s share %v", h.Name, o, h.IP)
		}
		seen[h.IP] = h.Name
	}
}

func TestG0aRelays(t *testing.T) {
	g := topology.G0a()
	if len(g.Relays) != 2 {
		t.Fatalf("%d relays, want 2", len(g.Relays))
	}
	for i, r := range g.Relays {
		if r.SetID != i+1 {
			t.Errorf("%s set %d, want %d", r.Name, r.SetID, i+1)
		}
		if r.NGPort != 25001 || r.MediaMin != 20000 || r.MediaMax != 20255 {
			t.Errorf("%s ports NG %d media %d to %d", r.Name, r.NGPort, r.MediaMin, r.MediaMax)
		}
	}
}

func TestG0aSets(t *testing.T) {
	g := topology.G0a()
	want := map[string]int{"ua-a": 1, "ua-b": 1, "ua-c": 2, "ua-d": 2}
	if len(g.Sets) != len(want) {
		t.Fatalf("Sets = %v, want %v", g.Sets, want)
	}
	for user, set := range g.Sets {
		if want[user] != set {
			t.Errorf("%s in set %d, want %d", user, set, want[user])
		}
		if _, err := g.UA(user); err != nil {
			t.Errorf("Sets key %s: %v", user, err)
		}
		if _, err := g.Relay(set); err != nil {
			t.Errorf("Sets value %d: %v", set, err)
		}
	}
	for _, u := range g.UAs {
		if u.RTPPort != 4000 {
			t.Errorf("%s RTP port %d, want 4000", u.Name, u.RTPPort)
		}
	}
}

func TestG0aTones(t *testing.T) {
	// Tones A to D, one per UA.
	want := map[string]int{"ua-a": 0, "ua-b": 1, "ua-c": 2, "ua-d": 3}
	g := topology.G0a()
	if len(g.UAs) != len(want) {
		t.Fatalf("%d UAs, want %d", len(g.UAs), len(want))
	}
	for _, u := range g.UAs {
		if w, ok := want[u.Name]; !ok || u.Tone != w {
			t.Errorf("%s plays tone %d, want %d", u.Name, u.Tone, w)
		}
	}
}

func TestLookup(t *testing.T) {
	g := topology.G0a()
	u, err := g.UA("ua-b")
	if err != nil || u.IP != netip.MustParseAddr("10.77.10.22") || u.RTPPort != 4000 {
		t.Errorf(`UA("ua-b") = %+v, %v`, u, err)
	}
	r, err := g.Relay(2)
	if err != nil || r.Name != "relay-2" || r.IP != netip.MustParseAddr("10.77.10.12") {
		t.Errorf("Relay(2) = %+v, %v", r, err)
	}
	if _, err := g.UA("ua-x"); err == nil {
		t.Error(`UA("ua-x") did not fail`)
	}
	if _, err := g.Relay(0); err == nil {
		t.Error("Relay(0) did not fail")
	}
}
