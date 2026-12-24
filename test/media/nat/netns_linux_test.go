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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/nat"
)

const childEnv = "DRAVOIP_NAT_NETNS_CHILD"

var (
	uaAddr  = netip.MustParseAddrPort("10.0.1.2:4000")
	srvAddr = netip.MustParseAddrPort("10.0.2.2:5000")
)

// TestNATInNetns sends a datagram and its echo through the ruleset of
// each mode, as root of a new user namespace. It runs only with CI=true,
// never loads a kernel module and fails when one is missing.
func TestNATInNetns(t *testing.T) {
	if m := os.Getenv(childEnv); m != "" {
		mode, drop := strings.CutSuffix(m, "+drop")
		throughNAT(t, nat.Mode(mode), drop)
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
	for _, m := range []string{"preserve", "rewrite", "rewrite+drop"} {
		cmd := exec.CommandContext(t.Context(), "unshare", "--user", "--map-root-user", "--net", "--",
			os.Args[0], "-test.run=^TestNATInNetns$", "-test.count=1", "-test.v")
		cmd.Env = append(os.Environ(), childEnv+"="+m)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestNATInNetns") {
			t.Errorf("mode %s: %v\n%s", m, err, out)
		}
	}
}

// throughNAT links a UA's network namespace and a server's to a NAT's,
// loads mode m's ruleset in the NAT and checks the mapping the server
// sees and the one in conntrack. With drop the NAT drops the echo.
func throughNAT(t *testing.T, m nat.Mode, drop bool) {
	n := nat.NAT{Mode: m, Inside: netip.MustParsePrefix("10.0.1.0/24"), Outside: netip.MustParseAddr("10.0.2.1")}
	if drop {
		n.DropReturn = uaAddr
	}
	router, ua, srv := netns(t), netns(t), netns(t)
	for _, c := range [][]string{
		{router, "ip", "link", "add", "in0", "type", "veth", "peer", "name", "eth0", "netns", ua},
		{router, "ip", "link", "add", "out0", "type", "veth", "peer", "name", "eth0", "netns", srv},
		{router, "ip", "addr", "add", "10.0.1.1/24", "dev", "in0"},
		{router, "ip", "addr", "add", "10.0.2.1/24", "dev", "out0"},
		{router, "ip", "link", "set", "in0", "up"},
		{router, "ip", "link", "set", "out0", "up"},
		{ua, "ip", "addr", "add", "10.0.1.2/24", "dev", "eth0"},
		{ua, "ip", "link", "set", "eth0", "up"},
		{ua, "ip", "route", "add", "default", "via", "10.0.1.1"},
		{srv, "ip", "addr", "add", "10.0.2.2/24", "dev", "eth0"},
		{srv, "ip", "link", "set", "eth0", "up"},
	} {
		run(t, "", c[0], c[1:]...)
	}
	for k, v := range nat.Sysctls {
		run(t, "", router, "sysctl", "-w", k+"="+v)
	}
	rules, err := n.Ruleset()
	if err != nil {
		t.Fatal(err)
	}
	run(t, rules, router, "nft", "-f", "-")

	server, client := listenIn(t, srv, srvAddr), listenIn(t, ua, uaAddr)
	if _, err := client.WriteToUDPAddrPort([]byte("ping"), srvAddr); err != nil {
		t.Fatal(err)
	}
	from := read(t, server)
	if _, err := server.WriteToUDPAddrPort([]byte("pong"), from); err != nil {
		t.Fatal(err)
	}
	if drop {
		if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, back, err := client.ReadFromUDPAddrPort(make([]byte, 64)); err == nil {
			t.Errorf("the echo came back from %v through a dropped return path", back)
		}
	} else if back := read(t, client); back != srvAddr {
		t.Errorf("the echo came from %v, want %v", back, srvAddr)
	}
	if err := n.Check(uaAddr, from); err != nil {
		t.Error(err)
	}
	// Kernels built without CONFIG_NF_CONNTRACK_PROCFS have no such file.
	ct := run(t, "", router, "sh", "-c", "test -e /proc/net/nf_conntrack || { echo absent; exit; }; cat /proc/net/nf_conntrack")
	if ct == "absent\n" {
		t.Log("no /proc/net/nf_conntrack; the conntrack entry is not checked")
		return
	}
	ms, err := nat.ParseConntrack(ct)
	if i := slices.IndexFunc(ms, func(m nat.Mapping) bool { return m.Inner == uaAddr && m.Remote == srvAddr }); err != nil || i < 0 || ms[i].Outer != from {
		t.Errorf("conntrack %+v, %v; want %v to %v mapped to %v", ms, err, uaAddr, srvAddr, from)
	}
}

// netns starts a process in a new network namespace and returns its pid.
func netns(t *testing.T) string {
	cmd := exec.CommandContext(t.Context(), "sleep", "infinity")
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNET}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return strconv.Itoa(cmd.Process.Pid)
}

// run runs args with stdin in the network namespace of process pid and
// returns their output.
func run(t *testing.T, stdin, pid string, args ...string) string {
	t.Helper()
	args = append([]string{"nsenter", "--net=/proc/" + pid + "/ns/net"}, args...)
	cmd := exec.CommandContext(t.Context(), args[0], args[1:]...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%q: %v\n%s", args, err, out)
	}
	return string(out)
}

// listenIn opens a UDP socket on a in the network namespace of process pid.
func listenIn(t *testing.T, pid string, a netip.AddrPort) *net.UDPConn {
	t.Helper()
	runtime.LockOSThread()
	self, err := os.Open("/proc/thread-self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = self.Close() }()
	ns, err := os.Open("/proc/" + pid + "/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ns.Close() }()
	if err := unix.Setns(int(ns.Fd()), unix.CLONE_NEWNET); err != nil {
		t.Fatal(err)
	}
	c, lerr := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(a))
	// A thread left in the other namespace ends with the test's goroutine.
	if err := unix.Setns(int(self.Fd()), unix.CLONE_NEWNET); err != nil {
		t.Fatal(err)
	}
	runtime.UnlockOSThread()
	if lerr != nil {
		t.Fatal(lerr)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func read(t *testing.T, c *net.UDPConn) netip.AddrPort {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	_, from, err := c.ReadFromUDPAddrPort(buf)
	if err != nil {
		t.Fatalf("on %v: %v", c.LocalAddr(), err)
	}
	return from
}
