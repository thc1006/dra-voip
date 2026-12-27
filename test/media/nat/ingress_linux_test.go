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

// TestIngressInNetns moves a port range between two relays under one
// flow, as root of a new user namespace. It runs only with CI=true.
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

// moveRange keeps one five-tuple sending while the range goes from relay A
// to relay B, first with a new ruleset alone, then as Ingress says.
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
	run(t, "", router, "sysctl", "-w", "net.ipv4.ip_forward=1", "net.netfilter.nf_conntrack_udp_timeout=2",
		"net.netfilter.nf_conntrack_udp_timeout_stream=2")

	public := netip.MustParseAddrPort("10.0.2.1:20000")
	atA, atB := netip.MustParseAddrPort("10.0.3.2:20000"), netip.MustParseAddrPort("10.0.4.2:20000")
	in := nat.Ingress{Public: public.Addr()}
	load := func(to netip.Addr) {
		t.Helper()
		in.Forwards = []nat.Forward{{First: 20000, Last: 20255, To: to}}
		rules, err := in.Ruleset()
		if err != nil {
			t.Fatal(err)
		}
		run(t, rules, router, "nft", "-f", "-")
	}
	phone, a, b := listenIn(t, ua, netip.MustParseAddrPort("10.0.2.2:4000")), listenIn(t, relayA, atA), listenIn(t, relayB, atB)
	send := func() {
		t.Helper()
		if _, err := phone.WriteToUDPAddrPort([]byte("rtp"), public); err != nil {
			t.Fatal(err)
		}
	}
	ns, err := os.Open("/proc/" + router + "/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ns.Close() }()

	load(atA.Addr())
	send()
	if _, err := a.WriteToUDPAddrPort([]byte("rtp"), read(t, a)); err != nil {
		t.Fatal(err)
	}
	if from := read(t, phone); from != public {
		t.Fatalf("relay A's answer came from %v, want %v", from, public)
	}
	load(atB.Addr())
	send()
	read(t, a) // the flow is in conntrack still
	silent(t, b)

	load(netip.Addr{})
	for deadline := time.Now().Add(20 * time.Second); ; {
		send()
		ms, err := nat.Flows(int(ns.Fd()))
		if err != nil {
			t.Fatal(err)
		}
		ms = in.Tracked(ms, 20000, 20255)
		if len(ms) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still tracked after 20 s without a forward: %+v", ms)
		}
		time.Sleep(100 * time.Millisecond) //nolint:forbidigo // poll interval
	}
	silent(t, a)
	load(atB.Addr())
	send()
	if from := read(t, b); from.Addr() != netip.MustParseAddr("10.0.2.2") {
		t.Errorf("relay B got a packet from %v, want the phone's", from)
	}
	silent(t, a)
}

// silent fails if c gets a datagram within 300 ms.
func silent(t *testing.T, c *net.UDPConn) {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, from, err := c.ReadFromUDPAddrPort(make([]byte, 64)); err == nil {
		t.Errorf("%v got a datagram from %v", c.LocalAddr(), from)
	}
}
