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
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const uanatChild = "DRAVOIP_LAB_UANAT_CHILD"

// TestUANatInNetns puts ua-a behind the NAT, as root of new user, network
// and mount namespaces that stand for its VM, sends from it to a peer at
// relay-1's address, and removes the NAT. Like TestNATInNetns it runs only
// with CI=true, loads no module and fails when one is missing.
func TestUANatInNetns(t *testing.T) {
	if os.Getenv(uanatChild) == "1" {
		uanatInNetns(t)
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
	cmd := exec.CommandContext(t.Context(), "unshare", "--user", "--map-root-user", "--net", "--mount", "--",
		os.Args[0], "-test.run=^TestUANatInNetns$", "-test.count=1", "-test.v")
	// sysctl and nft may be only there, as sudo's path on the VM has it.
	cmd.Env = append(os.Environ(), uanatChild+"=1", "PATH="+os.Getenv("PATH")+":/usr/sbin:/sbin")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestUANatInNetns") {
		t.Fatalf("in new namespaces: %v\n%s", err, out)
	}
}

func uanatInNetns(t *testing.T) {
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%q: %v\n%s", args, err, out)
		}
	}
	if err := unix.Mount("tmpfs", "/run", "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	// The VM's lab-media address, and relay-1 on the far end.
	run("install", "-d", "-m", "0755", "/run/netns")
	run("ip", "netns", "add", "peer")
	run("ip", "link", "add", "media0", "type", "veth", "peer", "name", "media0", "netns", "peer")
	run("ip", "addr", "add", "10.77.0.21/24", "dev", "media0")
	run("ip", "link", "set", "media0", "up")
	run("ip", "-n", "peer", "addr", "add", "10.77.0.11/24", "dev", "media0")
	run("ip", "-n", "peer", "link", "set", "media0", "up")

	// A new namespace may take forwarding from the host; a VM has none.
	run("sysctl", "-w", "net.ipv4.ip_forward=0")

	n, ua, err := nat.Behind(topology.G0b(), "ua-a", nat.Preserve)
	if err != nil {
		t.Fatal(err)
	}
	up, err := UANatUp(n, ua.IP)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range up {
		run(c...)
	}
	var peer, sender *net.UDPConn
	inNetns(t, "peer", func() (err error) {
		peer, err = net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.MustParseAddrPort("10.77.0.11:9")))
		return err
	})
	defer func() { _ = peer.Close() }()
	inNetns(t, UANatNetns, func() (err error) {
		from := net.UDPAddrFromAddrPort(netip.AddrPortFrom(ua.IP, ua.RTPPort))
		sender, err = net.DialUDP("udp", from, peer.LocalAddr().(*net.UDPAddr))
		return err
	})
	defer func() { _ = sender.Close() }()
	if _, err := sender.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := peer.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, got, err := peer.ReadFromUDPAddrPort(make([]byte, 16))
	if want := netip.AddrPortFrom(n.Outside, ua.RTPPort); err != nil || got != want {
		t.Errorf("the peer got a datagram from %v (%v), want %v", got, err, want)
	}
	for _, c := range UANatDown() {
		run(c...)
	}
	if _, err := os.Stat("/run/netns/" + UANatNetns); err == nil {
		t.Errorf("namespace %s is left", UANatNetns)
	}
	if err := exec.CommandContext(t.Context(), "nft", "list", "table", "ip", nat.Table).Run(); err == nil {
		t.Errorf("table %s is left", nat.Table)
	}
}

// inNetns runs f on a thread in network namespace name.
func inNetns(t *testing.T, name string, f func() error) {
	t.Helper()
	runtime.LockOSThread()
	self, err := os.Open("/proc/thread-self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = self.Close() }()
	ns, err := os.Open("/run/netns/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ns.Close() }()
	if err := unix.Setns(int(ns.Fd()), unix.CLONE_NEWNET); err != nil {
		t.Fatal(err)
	}
	err = f()
	// A thread left in ns dies with the goroutine.
	if serr := unix.Setns(int(self.Fd()), unix.CLONE_NEWNET); serr != nil {
		t.Fatal(serr)
	}
	runtime.UnlockOSThread()
	if err != nil {
		t.Fatal(err)
	}
}
