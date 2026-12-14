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
	"bytes"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const injectorChild = "DRAVOIP_LAB_INJECTOR_CHILD"

// TestInjectorInNetns makes the injection point on a bridge named
// lab-media, as root of new user, network and mount namespaces, sends from
// it through InjectorExec, and removes it. It runs only with CI=true:
// network objects are made only on disposable runners.
func TestInjectorInNetns(t *testing.T) {
	if os.Getenv(injectorChild) == "1" {
		injectorInNetns(t)
		return
	}
	if os.Getenv("CI") != "true" {
		t.Skip("creates network namespaces; runs only with CI=true")
	}
	cmd := exec.CommandContext(t.Context(), "unshare", "--user", "--map-root-user", "--net", "--mount", "--",
		os.Args[0], "-test.run=^TestInjectorInNetns$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), injectorChild+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestInjectorInNetns") {
		t.Fatalf("in new namespaces: %v\n%s", err, out)
	}
}

func injectorInNetns(t *testing.T) {
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), args[0], args[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%q: %v\n%s", args, err, out)
		}
		return string(out)
	}
	// ip netns add needs a /run/netns it can write.
	if err := unix.Mount("tmpfs", "/run", "tmpfs", 0, ""); err != nil {
		t.Fatal(err)
	}
	run("ip", "link", "add", MediaBridge, "type", "bridge")
	run("ip", "link", "set", MediaBridge, "up")
	for _, c := range G0b().InjectorUp() {
		run(c...)
	}
	tap := arpSocket(t, InjectorTap)
	// With no answer to its ARP request, the datagram goes no further.
	run(InjectorExec("bash", "-c", "echo x > /dev/udp/10.77.0.11/9")...)
	if from, mac := tap.request(t, netip.MustParseAddr("10.77.0.11")); from != G0b().Injector || mac != "52:54:00:4d:00:19" {
		t.Errorf("the request for 10.77.0.11 came from %v at %s, want %v at 52:54:00:4d:00:19", from, mac, G0b().Injector)
	}
	for _, c := range InjectorDown() {
		run(c...)
	}
	if _, err := net.InterfaceByName(InjectorTap); err == nil {
		t.Errorf("%s is still there after InjectorDown", InjectorTap)
	}
}

// arpLink reads every protocol on one interface: a bridge port keeps ARP from an ARP socket.
type arpLink int

func htons(v uint16) uint16 { return v<<8 | v>>8 }

func arpSocket(t *testing.T, name string) arpLink {
	t.Helper()
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		t.Fatal(err)
	}
	proto := htons(unix.ETH_P_ALL)
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW|unix.SOCK_CLOEXEC, int(proto))
	if err == nil {
		err = unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: proto, Ifindex: ifi.Index})
	}
	if err == nil {
		err = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Usec: 200000})
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	return arpLink(fd)
}

// request returns the sender address and MAC of the first ARP request for
// target that comes in within 5 s.
func (l arpLink) request(t *testing.T, target netip.Addr) (netip.Addr, string) {
	t.Helper()
	b := make([]byte, 128)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		n, _, err := unix.Recvfrom(int(l), b, 0)
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		// EtherType ARP at 12, then the request: sender MAC at 22, sender
		// address at 28, target address at 38.
		if n >= 42 && b[12] == 0x08 && b[13] == 0x06 && b[21] == 1 && bytes.Equal(b[38:42], target.AsSlice()) {
			from, _ := netip.AddrFromSlice(b[28:32])
			return from, net.HardwareAddr(b[22:28]).String()
		}
	}
	t.Fatalf("no ARP request for %v", target)
	return netip.Addr{}, ""
}
