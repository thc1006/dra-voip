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
	"net"
	"net/netip"
	"regexp"
	"strings"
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

var buildIDChars = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// CheckBuildID refuses a build ID that is not 1 to 64 letters, digits, '.',
// '_' or '-' after a letter or digit, so that it is never empty, an option
// or a path part such as "..".
func CheckBuildID(id string) error {
	if !buildIDChars.MatchString(id) {
		return fmt.Errorf("build ID %q is not 1 to 64 letters, digits, '.', '_' or '-' after a letter or digit", id)
	}
	return nil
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
	if err := checkNetSpec(n); err != nil {
		return nil, fmt.Errorf("lab network %s: %w", n.Name, err)
	}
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

var qemuMAC = regexp.MustCompile(`^52:54:00(:[0-9a-f]{2}){3}$`)

// checkNetSpec refuses a network that teardown would not see as the lab's
// or that libvirt and the kernel would name or address otherwise.
func checkNetSpec(n NetSpec) error {
	if rest, ok := strings.CutPrefix(n.Name, DomainPrefix); !ok || rest == "" {
		return fmt.Errorf("name does not start with %s and a name", DomainPrefix)
	}
	if !ifName.MatchString(n.Bridge) {
		return fmt.Errorf("bridge name %q is not 1 to 15 lowercase letters, digits or -, with no - first", n.Bridge)
	}
	if !qemuMAC.MatchString(n.MAC) {
		return fmt.Errorf("MAC %q is not 52:54:00 and three lowercase hex bytes", n.MAC)
	}
	if n.Host.IsValid() && !n.Host.Addr().Is4() {
		return fmt.Errorf("host address %v is not IPv4", n.Host)
	}
	return nil
}
