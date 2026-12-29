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
	"maps"
	"net/netip"
	"slices"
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
	// Backend is the port RTPengine takes NG on from the gate, on the G2
	// path.
	Backend uint16
	// PodUID is the UID of the relay's Pod on the G2 path.
	PodUID string `json:",omitempty"`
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
	// Auth, if set, is the UA's login at the topology's Registrar.
	Auth *Auth
	// SIPPort, if set, is the UA's in place of the topology's.
	SIPPort uint16 `json:",omitempty"`
}

// Auth is a SIP user's digest credentials. A pointer to it prints as
// an address, so a UA prints without the password. JSON leaves it out.
type Auth struct {
	User     string
	Password string `json:"-"`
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
	// G2 says Kamailio runs g2.cfg, the chart's, not g0.cfg.
	G2 bool
	// Registrar, if valid, is the SIP server where each UA registers and
	// sends its calls, in place of Kamailio. Realm is its digest realm and
	// the domain of the UAs' URIs.
	Registrar netip.Addr
	Realm     string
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
	t := Topology{Network: network, Subnet: subnet, SIPPort: G0a().SIPPort, Sets: map[string]int{}, RelaysOutside: true}
	t.Kamailio = Host{"kamailio", t.host(205)}
	t.addUA("ua-a", 221)
	t.addUA("ua-b", 222)
	if err := t.addRelay(ng, mediaMin, mediaMax); err != nil {
		return Topology{}, err
	}
	return t, nil
}

// AddRelay returns kind topology t with a second relay, relay-2 of set 2,
// at ng's address, taking NG on ng's port and media on mediaMin to
// mediaMax, and ua-c and ua-d at .223 and .224, whose calls go through it
// as in G0a. On relay-1's address it must not share relay-1's NG port or
// a media port, or the checks could not tell their packets apart.
func (t Topology) AddRelay(ng netip.AddrPort, mediaMin, mediaMax uint16) (Topology, error) {
	if !t.RelaysOutside || len(t.Relays) != 1 {
		return Topology{}, fmt.Errorf("%s is not a kind topology with one relay", t.Network)
	}
	a := t.Relays[0]
	if a.IP == ng.Addr() && (a.NGPort == ng.Port() || a.MediaMin <= mediaMax && mediaMin <= a.MediaMax) {
		return Topology{}, fmt.Errorf("relay %v shares a port with relay-1", ng)
	}
	t.Relays, t.UAs, t.Sets = slices.Clone(t.Relays), slices.Clone(t.UAs), maps.Clone(t.Sets)
	t.addUA("ua-c", 223)
	t.addUA("ua-d", 224)
	if err := t.addRelay(ng, mediaMin, mediaMax); err != nil {
		return Topology{}, err
	}
	return t, nil
}

// host is the address of t's subnet that ends in last.
func (t Topology) host(last byte) netip.Addr {
	a := t.Subnet.Addr().As4()
	a[3] = last
	return netip.AddrFrom4(a)
}

// addUA adds G0a's UA name at host last of the subnet, in G0a's set.
func (t *Topology) addUA(name string, last byte) {
	u, _ := G0a().UA(name)
	u.IP = t.host(last)
	t.UAs, t.Sets[name] = append(t.UAs, u), G0a().Sets[name]
}

// addRelay adds the next relay, of the next set, at ng's address.
func (t *Topology) addRelay(ng netip.AddrPort, mediaMin, mediaMax uint16) error {
	ip := ng.Addr()
	switch {
	case ng.Port() == 0:
		return fmt.Errorf("relay %v has no NG port", ng)
	case mediaMin > mediaMax:
		return fmt.Errorf("relay media %d-%d ends before it starts", mediaMin, mediaMax)
	case !t.Subnet.Contains(ip), ip == t.Subnet.Addr(), !t.Subnet.Contains(ip.Next()):
		return fmt.Errorf("relay %v is not a host of %v", ip, t.Subnet)
	case ip == t.Kamailio.IP, slices.ContainsFunc(t.UAs, func(u UA) bool { return u.IP == ip }):
		return fmt.Errorf("relay %v is the address of Kamailio or a UA", ip)
	}
	n := len(t.Relays) + 1
	t.Relays = append(t.Relays, Relay{Host: Host{fmt.Sprintf("relay-%d", n), ip}, SetID: n,
		NGPort: ng.Port(), MediaMin: mediaMin, MediaMax: mediaMax})
	return nil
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

// WithAnyRelay returns t with each of callers whose set has no relay in the
// set of t's first.
func (t Topology) WithAnyRelay(callers []string) Topology {
	sets := map[string]int{}
	maps.Copy(sets, t.Sets)
	for _, c := range callers {
		if _, err := t.Relay(sets[c]); err != nil && len(t.Relays) > 0 {
			sets[c] = t.Relays[0].SetID
		}
	}
	t.Sets = sets
	return t
}
