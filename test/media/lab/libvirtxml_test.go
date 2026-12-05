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

package lab

import (
	"encoding/xml"
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

// netSummary decodes network XML into one line, "-" for absent elements.
func netSummary(t *testing.T, data []byte) string {
	t.Helper()
	var n struct {
		Name    string `xml:"name"`
		Forward *struct {
			Mode string `xml:"mode,attr"`
		} `xml:"forward"`
		Bridge struct {
			Name  string `xml:"name,attr"`
			STP   string `xml:"stp,attr"`
			Delay string `xml:"delay,attr"`
		} `xml:"bridge"`
		MAC struct {
			Address string `xml:"address,attr"`
		} `xml:"mac"`
		IP []struct {
			Address string    `xml:"address,attr"`
			Netmask string    `xml:"netmask,attr"`
			DHCP    *struct{} `xml:"dhcp"`
		} `xml:"ip"`
	}
	if err := xml.Unmarshal(data, &n); err != nil {
		t.Fatalf("%v in\n%s", err, data)
	}
	fwd, ip := "-", "-"
	if n.Forward != nil {
		fwd = n.Forward.Mode
	}
	for _, i := range n.IP {
		ip = fmt.Sprintf("%s/%s dhcp=%t", i.Address, i.Netmask, i.DHCP != nil)
	}
	return fmt.Sprintf("%s forward=%s bridge=%s stp=%s delay=%s mac=%s ip=%s len(ip)=%d",
		n.Name, fwd, n.Bridge.Name, n.Bridge.STP, n.Bridge.Delay, n.MAC.Address, ip, len(n.IP))
}

func TestNetworkXML(t *testing.T) {
	want := []string{
		"dravoip-lab-mgmt forward=nat bridge=lab-mgmt stp=off delay=0 mac=52:54:00:4e:00:01 ip=10.78.0.1/255.255.255.0 dhcp=false len(ip)=1",
		"dravoip-lab-media forward=- bridge=lab-media stp=off delay=0 mac=52:54:00:4d:00:01 ip=- len(ip)=0",
	}
	nets := G0b().Networks()
	if len(nets) != len(want) {
		t.Fatalf("%d networks, want %d", len(nets), len(want))
	}
	for i, n := range nets {
		data, err := NetworkXML(n)
		if err != nil {
			t.Fatal(err)
		}
		if got := netSummary(t, data); got != want[i] {
			t.Errorf("network %d:\n got %s\nwant %s", i, got, want[i])
		}
	}
}

func TestNetworkXMLRejects(t *testing.T) {
	ok := NetSpec{Name: "dravoip-lab-x", Bridge: "lab-x", MAC: "52:54:00:4d:00:01"}
	if _, err := NetworkXML(ok); err != nil {
		t.Fatal(err)
	}
	for name, n := range map[string]NetSpec{
		"other prefix": {Name: "dravoip-x", Bridge: ok.Bridge, MAC: ok.MAC},
		"prefix only":  {Name: DomainPrefix, Bridge: ok.Bridge, MAC: ok.MAC},
		"no bridge":    {Name: ok.Name, MAC: ok.MAC},
		"long bridge":  {Name: ok.Name, Bridge: "lab-0123456789ab", MAC: ok.MAC},
		"IPv6 host":    {Name: ok.Name, Bridge: ok.Bridge, MAC: ok.MAC, Host: netip.MustParsePrefix("fd00::1/64")},
		"bridge Lab-x": {Name: ok.Name, Bridge: "Lab-x", MAC: ok.MAC},
		"bridge lab_x": {Name: ok.Name, Bridge: "lab_x", MAC: ok.MAC},
		"bridge -x":    {Name: ok.Name, Bridge: "-x", MAC: ok.MAC},
		"no MAC":       {Name: ok.Name, Bridge: ok.Bridge},
		"other OUI":    {Name: ok.Name, Bridge: ok.Bridge, MAC: "52:54:01:4d:00:01"},
		"uppercase":    {Name: ok.Name, Bridge: ok.Bridge, MAC: "52:54:00:4D:00:01"},
		"short MAC":    {Name: ok.Name, Bridge: ok.Bridge, MAC: "52:54:00:4d:00"},
	} {
		if _, err := NetworkXML(n); err == nil {
			t.Errorf("%s: NetworkXML(%+v) did not fail", name, n)
		} else if !strings.HasPrefix(err.Error(), "lab network "+n.Name+": ") {
			t.Errorf("%s: error %q does not start with the network", name, err)
		}
	}
}

func TestCheckBuildID(t *testing.T) {
	for _, id := range []string{"b", "lab-20261206T010203Z-ab12", "a.b_c-d", strings.Repeat("x", 64)} {
		if err := CheckBuildID(id); err != nil {
			t.Errorf("CheckBuildID(%q): %v", id, err)
		}
	}
	for _, id := range []string{"", "..", ".x", "-x", "-rf", "_x", "a/b", "a b", "a\n", strings.Repeat("x", 65)} {
		if err := CheckBuildID(id); err == nil {
			t.Errorf("CheckBuildID(%q) did not fail", id)
		}
	}
}
