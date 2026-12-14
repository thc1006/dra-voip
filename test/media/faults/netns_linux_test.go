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

package faults

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

const netnsChild = "DRAVOIP_FAULTS_NETNS_CHILD"

// inNetns runs t again in a network namespace of its own, as root of a
// new user namespace, and reports whether this is that run. A skip there
// skips t. It runs only with CI=true: nftables objects are made only on
// disposable runners.
func inNetns(t *testing.T) bool {
	if os.Getenv(netnsChild) == t.Name() {
		return true
	}
	if os.Getenv("CI") != "true" {
		t.Skip("creates nftables objects; runs only with CI=true")
	}
	cmd := exec.CommandContext(t.Context(), "unshare", "--user", "--map-root-user", "--net", "--",
		os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), netnsChild+"="+t.Name())
	out, err := cmd.CombinedOutput()
	if _, skip, ok := strings.Cut(string(out), "--- SKIP: "+t.Name()); ok && err == nil {
		t.Skipf("in a new network namespace: %s", skip)
	}
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Fatalf("in a new network namespace: %v\n%s", err, out)
	}
	return false
}

// TestHoldsInNetns loads the holds of SIPMatch and MediaMatch into a
// bridge table, sends frames across the bridge and checks what the holds
// drop and count, and that their release lets all through.
func TestHoldsInNetns(t *testing.T) {
	if inNetns(t) {
		holdsInNetns(t)
	}
}

var (
	cp, ua = netip.MustParseAddr("10.77.0.10"), netip.MustParseAddr("10.77.0.22")
	sip    = netip.AddrPortFrom(ua, 5060)
)

func holdsInNetns(t *testing.T) {
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), args[0], args[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%q: %v\n%s", args, err, out)
		}
		return string(out)
	}
	// p-cp and p-ua-2 stand for the VMs, lm-cp and lm-ua-2 for their taps.
	run("ip", "link", "add", "br0", "type", "bridge")
	for _, vm := range []string{"cp", "ua-2"} {
		run("ip", "link", "add", "lm-"+vm, "master", "br0", "type", "veth", "peer", "name", "p-"+vm)
		run("ip", "link", "set", "lm-"+vm, "up")
		run("ip", "link", "set", "p-"+vm, "up")
	}
	run("ip", "link", "set", "br0", "up")
	bye, err := SIPMatch("lm-cp", sip, "BYE ")
	if err != nil {
		t.Fatal(err)
	}
	sdp, err := sipmsg.ParseSDP([]byte("v=0\r\nc=IN IP4 10.77.0.22\r\nm=audio 4000 RTP/AVP 0\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	media, err := MediaMatch("lm-ua-2", sdp)
	if err != nil {
		t.Fatal(err)
	}
	run("nft", "add table bridge dravoip_lab")
	run("nft", "add chain bridge dravoip_lab pre { type filter hook prerouting priority 0; policy accept; }")
	run("nft", `add rule bridge dravoip_lab pre `+bye+` counter drop comment "dravoip:bye-b"`)
	run("nft", `add rule bridge dravoip_lab pre `+media+` counter drop comment "dravoip:media-b"`)

	cpLink, uaLink := linkSocket(t, "p-cp"), linkSocket(t, "p-ua-2")
	send := func() {
		for _, p := range []string{"BYE sip:b@10.77.0.22 SIP/2.0", "BYE sip:b@10.77.0.22 SIP/2.0", "INVITE sip:b@10.77.0.22 SIP/2.0", "SIP/2.0 200 OK"} {
			cpLink.send(t, netip.AddrPortFrom(cp, 5060), sip, p)
		}
		for _, port := range []uint16{4000, 4001, 4002} {
			uaLink.send(t, netip.AddrPortFrom(ua, port), netip.AddrPortFrom(cp, 20000), fmt.Sprint("rtp from ", port))
		}
	}
	send()
	if got, want := uaLink.received(t), []string{"INVITE sip:b@10.77.0.22 SIP/2.0", "SIP/2.0 200 OK"}; !slices.Equal(got, want) {
		t.Errorf("UA got %q, want %q", got, want)
	}
	if got, want := cpLink.received(t), []string{"rtp from 4002"}; !slices.Equal(got, want) {
		t.Errorf("cp got %q, want %q", got, want)
	}
	listing := run("nft", "-a", "list", "table", "bridge", "dravoip_lab")
	for id, n := range map[string]int{"bye-b": 2, "media-b": 2} {
		m := regexp.MustCompile(`counter packets ([0-9]+) .* comment "dravoip:` + id + `" # handle ([0-9]+)`).FindStringSubmatch(listing)
		if m == nil || m[1] != fmt.Sprint(n) {
			t.Fatalf("hold %s did not count %d packets:\n%s", id, n, listing)
		}
		match := map[string]string{"bye-b": bye, "media-b": media}[id]
		run("nft", "replace rule bridge dravoip_lab pre handle "+m[2]+" "+match+` counter comment "dravoip:`+id+`"`)
	}
	send()
	if got := uaLink.received(t); len(got) != 4 {
		t.Errorf("after the release the UA got %q, want all four", got)
	}
	if got := cpLink.received(t); len(got) != 3 {
		t.Errorf("after the release cp got %q, want all three", got)
	}
}

// link is an AF_PACKET socket on one interface.
type link struct {
	fd, index int
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }

func linkSocket(t *testing.T, name string) link {
	t.Helper()
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW|unix.SOCK_CLOEXEC, int(htons(unix.ETH_P_ALL)))
	if err == nil {
		err = unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: htons(unix.ETH_P_ALL), Ifindex: ifi.Index})
	}
	if err == nil {
		err = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Usec: 300000})
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	return link{fd: fd, index: ifi.Index}
}

// send sends payload from src to dst as an Ethernet broadcast, which the
// bridge floods to its other port.
func (l link) send(t *testing.T, src, dst netip.AddrPort, payload string) {
	t.Helper()
	f := []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x02, 0, 0, 0, 0, byte(l.index), 0x08, 0x00}
	ip := []byte{0x45, 0, 0, 0, 0, 0, 0x40, 0, 64, unix.IPPROTO_UDP, 0, 0}
	binary.BigEndian.PutUint16(ip[2:], uint16(20+8+len(payload)))
	ip = append(append(ip, src.Addr().AsSlice()...), dst.Addr().AsSlice()...)
	var sum uint32
	for i := 0; i < len(ip); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(ip[i:]))
	}
	binary.BigEndian.PutUint16(ip[10:], ^uint16(sum+sum>>16))
	udp := binary.BigEndian.AppendUint16(nil, src.Port())
	udp = binary.BigEndian.AppendUint16(udp, dst.Port())
	udp = binary.BigEndian.AppendUint16(udp, uint16(8+len(payload)))
	udp = append(udp, 0, 0) // no checksum
	f = append(append(append(f, ip...), udp...), payload...)
	if err := unix.Sendto(l.fd, f, 0, &unix.SockaddrLinklayer{Ifindex: l.index}); err != nil {
		t.Fatal(err)
	}
}

// received returns the UDP payloads that came in until the socket timed
// out.
func (l link) received(t *testing.T) []string {
	t.Helper()
	var got []string
	b := make([]byte, 2048)
	for {
		n, from, err := unix.Recvfrom(l.fd, b, 0)
		switch {
		case errors.Is(err, unix.EAGAIN):
			return got
		case errors.Is(err, unix.EINTR):
			continue // a signal of the Go runtime cut the wait short
		case err != nil:
			t.Fatal(err)
		}
		in := from.(*unix.SockaddrLinklayer).Pkttype != unix.PACKET_OUTGOING
		if in && n > 42 && binary.BigEndian.Uint16(b[12:]) == unix.ETH_P_IP && b[23] == unix.IPPROTO_UDP {
			got = append(got, string(b[42:n]))
		}
	}
}
