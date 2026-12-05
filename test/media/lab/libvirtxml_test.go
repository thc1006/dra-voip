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
