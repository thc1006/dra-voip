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
	"bytes"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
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

func TestWithAnyRelay(t *testing.T) {
	g := topology.G0a()
	g.Sets = map[string]int{"ua-b": 2, "ua-c": 9, "ua-d": 9}
	want := map[string]int{"ua-a": 1, "ua-b": 2, "ua-c": 1, "ua-d": 9}
	if got := g.WithAnyRelay([]string{"ua-a", "ua-b", "ua-c"}).Sets; !maps.Equal(got, want) {
		t.Errorf("sets %v, want %v", got, want)
	}
	if want := map[string]int{"ua-b": 2, "ua-c": 9, "ua-d": 9}; !maps.Equal(g.Sets, want) {
		t.Errorf("changed the topology it was given: sets %v, want %v", g.Sets, want)
	}
	g.Relays = nil
	if got := g.WithAnyRelay([]string{"ua-a"}).Sets; !maps.Equal(got, g.Sets) {
		t.Errorf("without relays: sets %v, want %v", got, g.Sets)
	}
}

func TestG0bTopology(t *testing.T) {
	g := topology.G0b()
	if g.Network != "dravoip-g0b" || g.Subnet != netip.MustParsePrefix("10.77.0.0/24") || g.SIPPort != 5060 {
		t.Fatalf("network %q %v SIP port %d", g.Network, g.Subnet, g.SIPPort)
	}
	got := []string{fmt.Sprint(g.Kamailio), fmt.Sprint(g.Injector)}
	for _, r := range g.Relays {
		got = append(got, fmt.Sprint(r))
	}
	for _, u := range g.UAs {
		got = append(got, fmt.Sprint(u))
	}
	want := []string{
		"{kamailio 10.77.0.10}", "{injector 10.77.0.25}",
		"{{relay-1 10.77.0.11} 1 25001 20000 20255 0 }", "{{relay-2 10.77.0.12} 2 25001 20000 20255 0 }",
		"{{ua-a 10.77.0.21} 4000 0 <nil> 0}", "{{ua-b 10.77.0.22} 4000 1 <nil> 0}", "{{ua-c 10.77.0.23} 4000 2 <nil> 0}", "{{ua-d 10.77.0.24} 4000 3 <nil> 0}",
	}
	if !slices.Equal(got, want) {
		t.Errorf("hosts = %q, want %q", got, want)
	}
	if !maps.Equal(g.Sets, topology.G0a().Sets) {
		t.Errorf("Sets = %v, want those of G0a", g.Sets)
	}
	for _, u := range g.UAs {
		if a, err := topology.G0a().UA(u.Name); err != nil || u.Tone != a.Tone {
			t.Errorf("%s plays tone %d, want G0a's: %+v, %v", u.Name, u.Tone, a, err)
		}
	}
}

func TestWriteSetsG0b(t *testing.T) {
	var b bytes.Buffer
	if err := kamailiocfg.WriteSets(&b, topology.G0b()); err != nil {
		t.Fatal(err)
	}
	first := ""
	for l := range strings.Lines(b.String()) {
		if !strings.HasPrefix(l, "#") {
			first = l
			break
		}
	}
	if first != "listen=udp:10.77.0.10:5060\n" {
		t.Errorf("first setting %q in\n%s", first, b.String())
	}
}

func TestRelayInMedia(t *testing.T) {
	r, err := topology.G0a().Relay(1)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"10.77.10.11:20000", true},
		{"10.77.10.11:20255", true},
		{"10.77.10.11:19999", false},
		{"10.77.10.11:20256", false},
		{"10.77.10.12:20000", false},
	} {
		if got := r.InMedia(netip.MustParseAddrPort(tc.addr)); got != tc.want {
			t.Errorf("InMedia(%s) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestKind(t *testing.T) {
	// A block of a seeded demo inventory, not G0a's ports.
	k, err := topology.Kind("dravoip-g1-demo", netip.MustParsePrefix("10.89.1.7/24"), netip.MustParseAddrPort("10.89.1.3:16997"), 2722, 3141)
	if err != nil {
		t.Fatal(err)
	}
	if k.Network != "dravoip-g1-demo" || k.Subnet != netip.MustParsePrefix("10.89.1.0/24") || k.SIPPort != 5060 || !k.RelaysOutside {
		t.Errorf("network %q %v SIP port %d relays outside %v, want dravoip-g1-demo 10.89.1.0/24 5060 true",
			k.Network, k.Subnet, k.SIPPort, k.RelaysOutside)
	}
	var got []string
	for _, h := range []topology.Host{k.Kamailio, k.UAs[0].Host, k.UAs[1].Host} {
		got = append(got, h.Name+" "+h.IP.String())
	}
	if want := []string{"kamailio 10.89.1.205", "ua-a 10.89.1.221", "ua-b 10.89.1.222"}; len(k.UAs) != 2 || !slices.Equal(got, want) {
		t.Errorf("hosts %q, %d UAs; want %q", got, len(k.UAs), want)
	}
	want := topology.Relay{Host: topology.Host{Name: "relay-1", IP: netip.MustParseAddr("10.89.1.3")}, SetID: 1, NGPort: 16997, MediaMin: 2722, MediaMax: 3141}
	if len(k.Relays) != 1 || k.Relays[0] != want {
		t.Errorf("relays %+v, want %+v", k.Relays, want)
	}
	g := topology.G0a()
	for _, u := range k.UAs {
		if gu, _ := g.UA(u.Name); u.Tone != gu.Tone || u.RTPPort != gu.RTPPort || k.Sets[u.Name] != 1 {
			t.Errorf("%s tone %d port %d set %d, want G0a's tone and port and set 1", u.Name, u.Tone, u.RTPPort, k.Sets[u.Name])
		}
	}
	var b bytes.Buffer
	if err := kamailiocfg.WriteSets(&b, k); err != nil || !strings.Contains(b.String(), `"1 == udp:10.89.1.3:16997"`) {
		t.Errorf("WriteSets = %v:\n%s\nwant a line \"1 == udp:10.89.1.3:16997\"", err, b.String())
	}
}

func TestKindRefuses(t *testing.T) {
	for _, tc := range []struct{ subnet, relay string }{
		{"fd00::/64", "fd00::3"},
		{"fd00::/16", "fd00::3"},
		{"10.89.1.0/24", "10.89.0.255"},
		{"10.89.1.0/25", "10.89.1.3"},
		{"10.89.1.0/24", "10.89.2.3"},
		{"10.89.1.0/24", "10.89.1.0"},
		{"10.89.1.0/24", "10.89.1.255"},
		{"10.89.1.0/24", "10.89.1.205"},
		{"10.89.1.0/24", "10.89.1.221"},
		{"10.89.1.0/24", "10.89.1.222"},
	} {
		ng := netip.AddrPortFrom(netip.MustParseAddr(tc.relay), 25001)
		if _, err := topology.Kind("dravoip-g1-demo", netip.MustParsePrefix(tc.subnet), ng, 20000, 20255); err == nil {
			t.Errorf("Kind(%s, %s) succeeded", tc.subnet, tc.relay)
		}
	}
	subnet := netip.MustParsePrefix("10.89.1.0/24")
	if _, err := topology.Kind("dravoip-g1-demo", subnet, netip.MustParseAddrPort("10.89.1.3:0"), 20000, 20255); err == nil {
		t.Error("Kind with NG port 0 succeeded")
	}
	if _, err := topology.Kind("dravoip-g1-demo", subnet, netip.MustParseAddrPort("10.89.1.3:25001"), 20256, 20255); err == nil {
		t.Error("Kind with media 20256-20255 succeeded")
	}
	k, err := topology.Kind("dravoip-g1-demo", netip.MustParsePrefix("10.89.0.0/16"), netip.MustParseAddrPort("10.89.0.2:25001"), 20000, 20255)
	if err != nil || k.Kamailio.IP != netip.MustParseAddr("10.89.0.205") {
		t.Errorf("Kind on a /16: Kamailio %v, %v, want 10.89.0.205", k.Kamailio.IP, err)
	}
}

// TestKindAddRelay: a second relay on relay-1's node, on ports of its
// own, gets G0a's second set and its two UAs.
func TestKindAddRelay(t *testing.T) {
	k, err := topology.Kind("dravoip-g1-demo", netip.MustParsePrefix("10.89.1.0/24"), netip.MustParseAddrPort("10.89.1.3:25002"), 20256, 20511)
	if err == nil {
		k, err = k.AddRelay(netip.MustParseAddrPort("10.89.1.3:25001"), 20000, 20255)
	}
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range k.Relays {
		got = append(got, fmt.Sprintf("%s %v set %d ng %d media %d-%d", r.Name, r.IP, r.SetID, r.NGPort, r.MediaMin, r.MediaMax))
	}
	for _, u := range k.UAs {
		got = append(got, fmt.Sprintf("%s %v set %d", u.Name, u.IP, k.Sets[u.Name]))
	}
	want := []string{"relay-1 10.89.1.3 set 1 ng 25002 media 20256-20511", "relay-2 10.89.1.3 set 2 ng 25001 media 20000-20255",
		"ua-a 10.89.1.221 set 1", "ua-b 10.89.1.222 set 1", "ua-c 10.89.1.223 set 2", "ua-d 10.89.1.224 set 2"}
	if !slices.Equal(got, want) {
		t.Errorf("Kind with AddRelay = %q, want %q", got, want)
	}
	var b bytes.Buffer
	if err := kamailiocfg.WriteSets(&b, k); err != nil || !strings.Contains(b.String(), `"2 == udp:10.89.1.3:25001"`) {
		t.Errorf("WriteSets = %v:\n%s\nwant a line \"2 == udp:10.89.1.3:25001\"", err, b.String())
	}
}

func TestKindAddRelayRefuses(t *testing.T) {
	k, err := topology.Kind("dravoip-g1-demo", netip.MustParsePrefix("10.89.1.0/24"), netip.MustParseAddrPort("10.89.1.3:25001"), 20000, 20255)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		ng      string
		min, mx uint16
	}{
		{"same NG port", "10.89.1.3:25001", 20256, 20511},
		{"media overlaps", "10.89.1.3:25002", 20254, 20511},
		{"at ua-c", "10.89.1.223:25001", 20000, 20255},
		{"no NG port", "10.89.1.4:0", 20000, 20255},
	} {
		if _, err := k.AddRelay(netip.MustParseAddrPort(tc.ng), tc.min, tc.mx); err == nil {
			t.Errorf("%s: AddRelay succeeded", tc.name)
		}
	}
	two, err := k.AddRelay(netip.MustParseAddrPort("10.89.1.4:25001"), 20000, 20255)
	if err != nil {
		t.Fatalf("a relay on another node with the same ports: %v", err)
	}
	if _, err := two.AddRelay(netip.MustParseAddrPort("10.89.1.5:25001"), 20000, 20255); err == nil {
		t.Error("a third relay was added")
	}
	if len(k.Relays) != 1 || len(k.UAs) != 2 || len(k.Sets) != 2 {
		t.Errorf("AddRelay changed the topology it was called on: %d relays, %d UAs, %d sets", len(k.Relays), len(k.UAs), len(k.Sets))
	}
}
