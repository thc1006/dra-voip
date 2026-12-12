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

// Package topology holds the addresses of the G0 lab networks.
package topology

import (
	"fmt"
	"net/netip"
)

// Host is a container with a fixed address.
type Host struct {
	Name string
	IP   netip.Addr
}

// Relay is an RTPengine instance, alone in its set.
type Relay struct {
	Host
	SetID              int
	NGPort             uint16
	MediaMin, MediaMax uint16
}

// InMedia reports whether a is one of r's media ports.
func (r Relay) InMedia(a netip.AddrPort) bool {
	return a.Addr() == r.IP && a.Port() >= r.MediaMin && a.Port() <= r.MediaMax
}

// UA is a pjsua instance.
type UA struct {
	Host
	RTPPort uint16
	// Tone indexes tone.Frequencies.
	Tone int
}

// Topology is one lab network.
type Topology struct {
	Network  string
	Subnet   netip.Prefix
	SIPPort  uint16
	Kamailio Host
	Relays   []Relay
	UAs      []UA
	Injector Host
	// Sets maps a caller's SIP user name to the relay set of its calls.
	Sets map[string]int
	// RelaysOutside says the network and relays outlive a run, as on kind.
	RelaysOutside bool
}

// G0a is the single-host podman network of stage G0a.
func G0a() Topology {
	ip := func(last byte) netip.Addr { return netip.AddrFrom4([4]byte{10, 77, 10, last}) }
	relay := func(name string, last byte, set int) Relay {
		return Relay{Host: Host{name, ip(last)}, SetID: set, NGPort: 25001, MediaMin: 20000, MediaMax: 20255}
	}
	ua := func(name string, last byte, tone int) UA {
		return UA{Host: Host{name, ip(last)}, RTPPort: 4000, Tone: tone}
	}
	return Topology{
		Network:  "dravoip-g0a",
		Subnet:   netip.PrefixFrom(ip(0), 24),
		SIPPort:  5060,
		Kamailio: Host{"kamailio", ip(5)},
		Relays:   []Relay{relay("relay-1", 11, 1), relay("relay-2", 12, 2)},
		UAs:      []UA{ua("ua-a", 21, 0), ua("ua-b", 22, 1), ua("ua-c", 23, 2), ua("ua-d", 24, 3)},
		Injector: Host{"injector", ip(30)},
		Sets:     map[string]int{"ua-a": 1, "ua-b": 1, "ua-c": 2, "ua-d": 2},
	}
}

// G0b is the libvirt lab of stage G0b, whose hosts run on five VMs. Network
// only names the UA containers and the Kamailio log; there is no podman
// network. The relay sets of the callers and the UA tones are those of
// G0a.
func G0b() Topology {
	ip := func(last byte) netip.Addr { return netip.AddrFrom4([4]byte{10, 77, 0, last}) }
	relay := func(name string, last byte, set int) Relay {
		return Relay{Host: Host{name, ip(last)}, SetID: set, NGPort: 25001, MediaMin: 20000, MediaMax: 20255}
	}
	tones := map[string]int{}
	for _, u := range G0a().UAs {
		tones[u.Name] = u.Tone
	}
	ua := func(name string, last byte) UA {
		return UA{Host: Host{name, ip(last)}, RTPPort: 4000, Tone: tones[name]}
	}
	return Topology{
		Network:  "dravoip-g0b",
		Subnet:   netip.PrefixFrom(ip(0), 24),
		SIPPort:  5060,
		Kamailio: Host{"kamailio", ip(10)},
		Relays:   []Relay{relay("relay-1", 11, 1), relay("relay-2", 12, 2)},
		UAs:      []UA{ua("ua-a", 21), ua("ua-b", 22), ua("ua-c", 23), ua("ua-d", 24)},
		Injector: Host{"injector", ip(25)},
		Sets:     G0a().Sets,
	}
}

// Kind is the podman network of a G1 kind cluster for the demo call:
// Kamailio, ua-a and ua-b at .205, .221 and .222, above the addresses
// podman hands the nodes from .2, and the relay of set 1 is the node at
// ng's address, taking NG on ng's port and media on mediaMin to mediaMax.
func Kind(network string, subnet netip.Prefix, ng netip.AddrPort, mediaMin, mediaMax uint16) (Topology, error) {
	subnet = subnet.Masked()
	if !subnet.Addr().Is4() || subnet.Bits() > 24 {
		return Topology{}, fmt.Errorf("subnet %v is not IPv4 of /24 or wider", subnet)
	}
	ip := func(last byte) netip.Addr {
		a := subnet.Addr().As4()
		a[3] = last
		return netip.AddrFrom4(a)
	}
	relayIP := ng.Addr()
	switch {
	case ng.Port() == 0:
		return Topology{}, fmt.Errorf("relay %v has no NG port", ng)
	case mediaMin > mediaMax:
		return Topology{}, fmt.Errorf("relay media %d-%d ends before it starts", mediaMin, mediaMax)
	case !subnet.Contains(relayIP), relayIP == subnet.Addr(), !subnet.Contains(relayIP.Next()):
		return Topology{}, fmt.Errorf("relay %v is not a host of %v", relayIP, subnet)
	case relayIP == ip(205), relayIP == ip(221), relayIP == ip(222):
		return Topology{}, fmt.Errorf("relay %v is the address of Kamailio or a UA", relayIP)
	}
	g := G0a()
	ua := func(name string, last byte) UA {
		u, _ := g.UA(name)
		u.IP = ip(last)
		return u
	}
	return Topology{
		Network:       network,
		Subnet:        subnet,
		SIPPort:       g.SIPPort,
		Kamailio:      Host{"kamailio", ip(205)},
		Relays:        []Relay{{Host: Host{"relay-1", relayIP}, SetID: 1, NGPort: ng.Port(), MediaMin: mediaMin, MediaMax: mediaMax}},
		UAs:           []UA{ua("ua-a", 221), ua("ua-b", 222)},
		Sets:          map[string]int{"ua-a": 1, "ua-b": 1},
		RelaysOutside: true,
	}, nil
}

// UA returns the UA with the given name.
func (t Topology) UA(name string) (UA, error) {
	for _, u := range t.UAs {
		if u.Name == name {
			return u, nil
		}
	}
	return UA{}, fmt.Errorf("no UA %q in %s", name, t.Network)
}

// Relay returns the relay of the given set.
func (t Topology) Relay(setID int) (Relay, error) {
	for _, r := range t.Relays {
		if r.SetID == setID {
			return r, nil
		}
	}
	return Relay{}, fmt.Errorf("no relay for set %d in %s", setID, t.Network)
}
