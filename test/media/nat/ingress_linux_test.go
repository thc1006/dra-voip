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

package nat_test

import (
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/nat"
)

const ingressEnv = "DRAVOIP_INGRESS_NETNS_CHILD"

// TestIngressInNetns moves a port range between two relays under live
// flows, as root of a new user namespace. It runs only with CI=true.
func TestIngressInNetns(t *testing.T) {
	if os.Getenv(ingressEnv) != "" {
		moveRange(t)
		return
	}
	if os.Getenv("CI") != "true" {
		t.Skip("creates network namespaces and nftables objects; runs only with CI=true")
	}
	why, err := g0a.MissingModules("nf_tables", "nf_conntrack", "nf_nat", "nft_chain_nat", "nft_nat", "veth")
	if err != nil {
		t.Fatal(err)
	}
	if why != "" {
		t.Fatal(why)
	}
	// Flows would make the kernel load it.
	if why, err = g0a.MissingModules("nf_conntrack_netlink"); err != nil {
		t.Fatal(err)
	}
	if why != "" {
		t.Skip(why)
	}
	cmd := exec.CommandContext(t.Context(), "unshare", "--user", "--map-root-user", "--net", "--",
		os.Args[0], "-test.run=^TestIngressInNetns$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), ingressEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestIngressInNetns") {
		t.Errorf("%v\n%s", err, out)
	}
}

// moveRange keeps 40 flows sending while their range goes from relay A to
// relay B, first with a new ruleset alone, then as Ingress says, with relay
// A sending while the range is dropped. Another range stays there.
func moveRange(t *testing.T) {
	router, ua, relayA, relayB := netns(t), netns(t), netns(t), netns(t)
	for _, l := range []struct{ ns, dev, net string }{{ua, "out0", "10.0.2."}, {relayA, "a0", "10.0.3."}, {relayB, "b0", "10.0.4."}} {
		run(t, "", router, "ip", "link", "add", l.dev, "type", "veth", "peer", "name", "eth0", "netns", l.ns)
		run(t, "", router, "ip", "addr", "add", l.net+"1/24", "dev", l.dev)
		run(t, "", router, "ip", "link", "set", l.dev, "up")
		run(t, "", l.ns, "ip", "addr", "add", l.net+"2/24", "dev", "eth0")
		run(t, "", l.ns, "ip", "link", "set", "eth0", "up")
		run(t, "", l.ns, "ip", "route", "add", "default", "via", l.net+"1")
	}
	run(t, "", router, "sysctl", "-w", "net.ipv4.ip_forward=1")

	public := netip.MustParseAddrPort("10.0.2.1:20000")
	atA, atB := netip.MustParseAddr("10.0.3.2"), netip.MustParseAddr("10.0.4.2")
	kept, atKept := netip.MustParseAddrPort("10.0.2.1:20256"), netip.MustParseAddrPort("10.0.3.2:20256")
	in := nat.Ingress{Public: public.Addr()}
	load := func(to netip.Addr) {
		t.Helper()
		in.Forwards = []nat.Forward{{First: 20000, Last: 20255, To: to}, {First: 20256, Last: 20511, To: atA}}
		rules, err := in.Ruleset()
		if err != nil {
			t.Fatal(err)
		}
		run(t, rules, router, "nft", "-f", "-")
	}
	listen := func(ns string, ip netip.Addr, first, n uint16) []*net.UDPConn {
		t.Helper()
		var cs []*net.UDPConn
		for i := range n {
			cs = append(cs, listenIn(t, ns, netip.AddrPortFrom(ip, first+i)))
		}
		return cs
	}
	const ports = 10
	phoneAddr := netip.MustParseAddrPort("10.0.2.2:4000")
	phones := listen(ua, phoneAddr.Addr(), phoneAddr.Port(), 4)
	a, b, aKept := listen(relayA, atA, public.Port(), ports), listen(relayB, atB, public.Port(), ports), listenIn(t, relayA, atKept)
	write := func(c *net.UDPConn, to netip.AddrPort) {
		t.Helper()
		if _, err := c.WriteToUDPAddrPort([]byte("rtp"), to); err != nil {
			t.Fatal(err)
		}
	}
	send := func() {
		t.Helper()
		for _, c := range phones {
			for i := range uint16(ports) {
				write(c, netip.AddrPortFrom(public.Addr(), public.Port()+i))
			}
		}
	}
	// readAll reads what one send brings to a relay.
	readAll := func(cs []*net.UDPConn) {
		t.Helper()
		for _, c := range cs {
			for range phones {
				if from := read(t, c); from.Addr() != phoneAddr.Addr() {
					t.Errorf("%v got a packet from %v, want the phone's", c.LocalAddr(), from)
				}
			}
		}
	}
	ns, err := os.Open("/proc/" + router + "/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ns.Close() }()
	tracked := func(first, last uint16) []nat.Mapping {
		t.Helper()
		ms, err := nat.Flows(int(ns.Fd()))
		if err != nil {
			t.Fatal(err)
		}
		return in.Tracked(ms, first, last)
	}

	load(atA)
	// Relay A sends first on a port of its own.
	first := netip.AddrPortFrom(public.Addr(), public.Port()+100)
	aFirst := listenIn(t, relayA, netip.AddrPortFrom(atA, first.Port()))
	bFirst := listenIn(t, relayB, netip.AddrPortFrom(atB, first.Port()))
	write(aFirst, phoneAddr)
	if from := read(t, phones[0]); from != first {
		t.Fatalf("relay A's first packet came from %v, want %v", from, first)
	}
	write(phones[0], first)
	read(t, aFirst)

	send()
	readAll(a)
	write(a[0], phoneAddr)
	if from := read(t, phones[0]); from != public {
		t.Fatalf("relay A's answer came from %v, want %v", from, public)
	}
	load(atB)
	send()
	readAll(a) // the flows are in conntrack still
	silent(t, b...)

	write(phones[0], kept)
	read(t, aKept)
	load(netip.Addr{})
	both := func() {
		t.Helper()
		send()
		for _, c := range append(a, aFirst) {
			write(c, phoneAddr)
		}
	}
	both()
	ms := tracked(20000, 20255)
	if want := len(phones)*ports + 1; len(ms) != want {
		t.Errorf("%d flows tracked, want %d", len(ms), want)
	}
	for _, m := range ms {
		if m.Outer != m.Inner && m.Outer != first || m.Timeout == 0 {
			t.Errorf("flow %+v, want the phone's own address or relay A's public one outside, and a timeout", m)
		}
	}
	gone := nat.Mapping{Inner: netip.AddrPortFrom(phoneAddr.Addr(), 4999), Remote: public}
	if err := nat.DeleteFlows(int(ns.Fd()), append([]nat.Mapping{gone}, ms...)); err != nil {
		t.Fatal(err)
	}
	both() // brings no flow of the range back
	if ms := tracked(20000, 20255); len(ms) != 0 {
		t.Errorf("tracked after the deletion: %+v", ms)
	}
	if ms := tracked(20256, 20511); len(ms) != 1 {
		t.Errorf("flows of the other range %+v, want its one", ms)
	}
	silent(t, a...)
	load(atB)
	send()
	readAll(b)
	write(phones[0], first)
	read(t, bFirst)
	silent(t, append(a, aFirst)...)
}

// silent fails if one of cs gets a datagram within 300 ms.
func silent(t *testing.T, cs ...*net.UDPConn) {
	t.Helper()
	wait := 300 * time.Millisecond
	for _, c := range cs {
		if err := c.SetReadDeadline(time.Now().Add(wait)); err != nil {
			t.Fatal(err)
		}
		wait = 10 * time.Millisecond // the first has waited for all
		if _, from, err := c.ReadFromUDPAddrPort(make([]byte, 64)); err == nil {
			t.Errorf("%v got a datagram from %v", c.LocalAddr(), from)
		}
	}
}
