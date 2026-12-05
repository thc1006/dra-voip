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

package kamailiocfg_test

import (
	"bytes"
	"net/netip"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const wantG0aSets = `# Generated from the G0 topology; do not edit.
listen=udp:10.77.10.5:5060
modparam("rtpengine", "rtpengine_sock", "1 == udp:10.77.10.11:25001")
modparam("rtpengine", "rtpengine_sock", "2 == udp:10.77.10.12:25001")

route[SET_OF_USER] {
	$var(set) = 0;
	if ($fU == "ua-a") { $var(set) = 1; }
	if ($fU == "ua-b") { $var(set) = 1; }
	if ($fU == "ua-c") { $var(set) = 2; }
	if ($fU == "ua-d") { $var(set) = 2; }
}
`

func TestWriteSetsG0a(t *testing.T) {
	var b bytes.Buffer
	if err := kamailiocfg.WriteSets(&b, topology.G0a()); err != nil {
		t.Fatal(err)
	}
	if b.String() != wantG0aSets {
		t.Errorf("got\n%s\nwant\n%s", b.String(), wantG0aSets)
	}
}

func TestWriteSetsRefuses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*topology.Topology)
	}{
		{"set 0", func(g *topology.Topology) { g.Sets["ua-a"] = 0 }},
		{"set without relay", func(g *topology.Topology) { g.Sets["ua-a"] = 3 }},
		{"quote in name", func(g *topology.Topology) { g.Sets[`ua"a`] = 1 }},
		{"space in name", func(g *topology.Topology) { g.Sets["ua a"] = 1 }},
		{"kamailio without IP", func(g *topology.Topology) { g.Kamailio.IP = netip.Addr{} }},
		{"kamailio IPv6", func(g *topology.Topology) { g.Kamailio.IP = netip.MustParseAddr("fd00::5") }},
		{"no SIP port", func(g *topology.Topology) { g.SIPPort = 0 }},
		{"relay IPv6", func(g *topology.Topology) { g.Relays[0].IP = netip.MustParseAddr("fd00::11") }},
		{"no NG port", func(g *topology.Topology) { g.Relays[0].NGPort = 0 }},
		{"relay set 0", func(g *topology.Topology) {
			g.Relays[1].SetID = 0
			delete(g.Sets, "ua-c")
			delete(g.Sets, "ua-d")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := topology.G0a()
			tc.change(&g)
			var b bytes.Buffer
			err := kamailiocfg.WriteSets(&b, g)
			if err == nil {
				t.Fatalf("no error; wrote\n%s", b.String())
			}
			if strings.Contains(b.String(), "SET_OF_USER") {
				t.Errorf("wrote a partial file:\n%s", b.String())
			}
		})
	}
}
