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
	"net"
	"net/netip"
)

// NetSpec is a libvirt network of the lab. An invalid Host means the host
// has no address on the network.
type NetSpec struct {
	Name, Bridge, MAC string
	NAT               bool
	Host              netip.Prefix
}

// Networks returns lab-mgmt, a NAT network on which the host is the
// gateway, and lab-media, an isolated network without a host address.
func (l Lab) Networks() []NetSpec {
	return []NetSpec{
		{Name: MgmtNetwork, Bridge: MgmtBridge, MAC: mac(0x4e, l.MgmtGateway), NAT: true,
			Host: netip.PrefixFrom(l.MgmtGateway, l.MgmtPrefix.Bits())},
		{Name: MediaNetwork, Bridge: MediaBridge, MAC: mac(0x4d, l.MediaPrefix.Addr().Next())},
	}
}

type attr struct {
	Name  string `xml:"name,attr,omitempty"`
	Mode  string `xml:"mode,attr,omitempty"`
	STP   string `xml:"stp,attr,omitempty"`
	Delay string `xml:"delay,attr,omitempty"`
	Addr  string `xml:"address,attr,omitempty"`
	Mask  string `xml:"netmask,attr,omitempty"`
}

type networkXML struct {
	XMLName xml.Name `xml:"network"`
	Name    string   `xml:"name"`
	Forward *attr    `xml:"forward"`
	Bridge  attr     `xml:"bridge"`
	MAC     attr     `xml:"mac"`
	IP      *attr    `xml:"ip"`
}

// NetworkXML returns the virsh net-define XML of n. lab-mgmt has no DHCP;
// libvirt still runs dnsmasq on it, which the VMs use for DNS.
func NetworkXML(n NetSpec) ([]byte, error) {
	x := networkXML{
		Name:   n.Name,
		Bridge: attr{Name: n.Bridge, STP: "off", Delay: "0"},
		MAC:    attr{Addr: n.MAC},
	}
	if n.NAT {
		x.Forward = &attr{Mode: "nat"}
	}
	if n.Host.IsValid() {
		x.IP = &attr{Addr: n.Host.Addr().String(), Mask: net.IP(net.CIDRMask(n.Host.Bits(), 32)).String()}
	}
	return xml.MarshalIndent(x, "", "  ")
}
