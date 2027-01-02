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

package sockdiag

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/hex"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// nlmsg builds one netlink message as the kernel sends it.
func nlmsg(typ, flags uint16, seq uint32, body []byte) []byte {
	b := make([]byte, unix.NLMSG_HDRLEN, unix.NLMSG_HDRLEN+len(body)+3)
	binary.NativeEndian.PutUint32(b[0:], uint32(unix.NLMSG_HDRLEN+len(body)))
	binary.NativeEndian.PutUint16(b[4:], typ)
	binary.NativeEndian.PutUint16(b[6:], flags)
	binary.NativeEndian.PutUint32(b[8:], seq)
	b = append(b, body...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

// diagMsg is an inet_diag_msg for a socket bound to a, followed by attrs.
func diagMsg(a netip.AddrPort, state uint8, ino uint32, attrs ...byte) []byte {
	b := make([]byte, 72, 72+len(attrs))
	b[0], b[1] = unix.AF_INET, state
	if a.Addr().Is6() {
		b[0] = unix.AF_INET6
	}
	binary.BigEndian.PutUint16(b[4:], a.Port())
	copy(b[8:24], a.Addr().AsSlice())
	binary.NativeEndian.PutUint32(b[68:], ino)
	return append(b, attrs...)
}

func done(seq uint32, code int32) []byte {
	return nlmsg(unix.NLMSG_DONE, unix.NLM_F_MULTI, seq, binary.NativeEndian.AppendUint32(nil, uint32(code)))
}

var sockMsg = nlmsg(unix.SOCK_DIAG_BY_FAMILY, unix.NLM_F_MULTI, 1, diagMsg(netip.MustParseAddrPort("10.77.0.5:30000"), 7, 99))

func TestParse(t *testing.T) {
	var d Dump
	end, err := parse(append(append([]byte(nil), sockMsg...), done(1, 0)...), 1, UDP, &d)
	want := Socket{Family: unix.AF_INET, Proto: UDP, Local: netip.MustParseAddrPort("10.77.0.5:30000"), Inode: 99, State: 7}
	if err != nil || !end || len(d.Sockets) != 1 || d.Sockets[0] != want {
		t.Fatalf("end %t, %+v, %v", end, d.Sockets, err)
	}
	eperm := int32(unix.EPERM)
	nlerr := nlmsg(unix.NLMSG_ERROR, 0, 1, append(binary.NativeEndian.AppendUint32(nil, uint32(-eperm)), make([]byte, 16)...))
	for name, b := range map[string][]byte{
		"other sequence":   nlmsg(unix.SOCK_DIAG_BY_FAMILY, unix.NLM_F_MULTI, 2, diagMsg(netip.MustParseAddrPort("10.77.0.5:30000"), 7, 99)),
		"NLMSG_ERROR":      nlerr,
		"NLMSG_DONE error": done(1, -eperm),
		"NLM_F_DUMP_INTR":  nlmsg(unix.SOCK_DIAG_BY_FAMILY, unix.NLM_F_MULTI|unix.NLM_F_DUMP_INTR, 1, diagMsg(netip.MustParseAddrPort("10.77.0.5:30000"), 7, 99)),
		"short message":    nlmsg(unix.SOCK_DIAG_BY_FAMILY, unix.NLM_F_MULTI, 1, make([]byte, 40)),
		"other type":       nlmsg(unix.NLMSG_NOOP, 0, 1, nil),
		"past the end":     sockMsg[:40],
		"short header":     sockMsg[:8],
		"length 0":         make([]byte, unix.NLMSG_HDRLEN),
		"short error code": nlmsg(unix.NLMSG_DONE, 0, 1, []byte{0, 0}),
		"other family":     nlmsg(unix.SOCK_DIAG_BY_FAMILY, 0, 1, append([]byte{unix.AF_UNIX}, make([]byte, 71)...)),
		"attribute of 2":   nlmsg(unix.SOCK_DIAG_BY_FAMILY, 0, 1, diagMsg(netip.MustParseAddrPort("[::1]:30000"), 7, 99, 2, 0, 11, 0)),
	} {
		var d Dump
		if _, err := parse(b, 1, UDP, &d); err == nil {
			t.Errorf("%s: no error, sockets %+v", name, d.Sockets)
		}
	}
}

// fakeConn replays datagrams; after the last one it returns err, or times
// out like a socket that never gets NLMSG_DONE.
type fakeConn struct {
	replies [][]byte
	trunc   bool
	sender  uint32
	err     error
}

func (c *fakeConn) send([]byte) error { return nil }
func (c *fakeConn) recv(b []byte) (int, bool, uint32, error) {
	if len(c.replies) == 0 {
		return 0, false, 0, cmp.Or(c.err, os.ErrDeadlineExceeded)
	}
	n := copy(b, c.replies[0])
	c.replies = c.replies[1:]
	return n, c.trunc, c.sender, nil
}

func TestTruncatedDumpUnknown(t *testing.T) {
	cut := append([]byte(nil), sockMsg...)
	binary.NativeEndian.PutUint32(cut, uint32(len(sockMsg)+8))
	for name, c := range map[string]*fakeConn{
		"no NLMSG_DONE":        {replies: [][]byte{sockMsg}},
		"done only for IPv4":   {replies: [][]byte{sockMsg, done(1, 0)}},
		"MSG_TRUNC":            {replies: [][]byte{sockMsg, done(1, 0), done(2, 0)}, trunc: true},
		"message past the end": {replies: [][]byte{cut}},
		"not from the kernel":  {replies: [][]byte{sockMsg, done(1, 0), done(2, 0)}, sender: 4242},
	} {
		t.Run(name, func(t *testing.T) {
			d, err := read(t.Context(), c, UDP, nil)
			if err == nil || d.Complete {
				t.Fatalf("complete %t, err %v", d.Complete, err)
			}
		})
	}
	whole := &fakeConn{replies: [][]byte{sockMsg, done(1, 0), done(2, 0)}}
	if d, err := read(t.Context(), whole, UDP, nil); err != nil || !d.Complete || len(d.Sockets) != 1 {
		t.Fatalf("whole dump: %+v, %v", d, err)
	}
}

// The bytecode ss 6.15 sends for "sport >= :20000 and sport <= :20099 and
// (src 10.77.0.11 or src 0.0.0.0 or src [::])", on a little-endian host.
func TestFilter(t *testing.T) {
	if native.Uint16([]byte{1, 0}) != 1 {
		t.Skip("big-endian host")
	}
	want, err := hex.DecodeString("02085800" + "0000204e" + "03085000" + "0000834e" +
		"07101400" + "02200000" + "ffffffff" + "0a4d000b" + "01041400" +
		"07101400" + "02200000" + "ffffffff" + "00000000" + "01042000" +
		"071c2000" + "0a800000" + "ffffffff" + strings.Repeat("00", 16))
	if err != nil {
		t.Fatal(err)
	}
	if got := filter(netip.MustParseAddr("10.77.0.11"), 20000, 20099); !bytes.Equal(got, want) {
		t.Errorf("got  %x\nwant %x", got, want)
	}
	want, err = hex.DecodeString("02082400" + "0000204e" + "03081c00" + "0000834e" +
		"07101400" + "02200000" + "ffffffff" + "0a4d000b")
	if err != nil {
		t.Fatal(err)
	}
	if got := boundFilter(netip.MustParseAddr("10.77.0.11"), 20000, 20099); !bytes.Equal(got, want) {
		t.Errorf("without wildcards: got  %x\nwant %x", got, want)
	}
}

func TestFilteredDumpFitsOneDatagram(t *testing.T) {
	long := bytes.Repeat(sockMsg, maxFiltered/len(sockMsg)+1)
	for _, tc := range []struct {
		name    string
		replies [][]byte
		bc      []byte
		want    bool
	}{
		{"short", [][]byte{sockMsg, done(1, 0), done(2, 0)}, filter(loopback, 1, 2), true},
		{"long", [][]byte{long, done(1, 0), done(2, 0)}, filter(loopback, 1, 2), false},
		{"long, not filtered", [][]byte{long, done(1, 0), done(2, 0)}, nil, true},
	} {
		d, err := read(t.Context(), &fakeConn{replies: tc.replies}, UDP, tc.bc)
		if err != nil || d.Complete != tc.want || len(d.Sockets) == 0 {
			t.Errorf("%s: complete %t, want %t, %d sockets, err %v", tc.name, d.Complete, tc.want, len(d.Sockets), err)
		}
	}
}

func FuzzParseMessage(f *testing.F) {
	f.Add(sockMsg)
	f.Add(nlmsg(unix.SOCK_DIAG_BY_FAMILY, unix.NLM_F_MULTI, 1, diagMsg(netip.MustParseAddrPort("[2001:db8::1]:5060"), 10, 1, 5, 0, 11, 0, 1, 0, 0, 0)))
	f.Add(done(1, 0))
	f.Add(done(1, -int32(unix.EPERM)))
	f.Add(nlmsg(unix.NLMSG_ERROR, 0, 1, make([]byte, 20)))
	f.Fuzz(func(t *testing.T, b []byte) {
		var d Dump
		if _, err := parse(b, 1, UDP, &d); err != nil {
			return
		}
		for _, s := range d.Sockets {
			if !s.Local.IsValid() || s.Proto != UDP {
				t.Fatalf("bad socket %+v", s)
			}
		}
	})
}

// requireModules skips when a module is not loaded: a dump would make the
// kernel load it. CI runners may load it.
func requireModules(t *testing.T, names ...string) {
	t.Helper()
	if os.Getenv("CI") == "true" {
		return
	}
	for _, n := range names {
		if _, err := os.Stat("/sys/module/" + n); err != nil {
			t.Skipf("kernel module %s is not loaded: %v", n, err)
		}
	}
}

func inode(t *testing.T, c syscall.Conn) uint64 {
	t.Helper()
	rc, err := c.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	var serr error
	if err := rc.Control(func(fd uintptr) { serr = unix.Fstat(int(fd), &st) }); err != nil || serr != nil {
		t.Fatal(err, serr)
	}
	return st.Ino
}

// find returns the socket with inode ino in a complete dump.
func find(t *testing.T, p Proto, ino uint64) Socket {
	t.Helper()
	d, err := Read(t.Context(), p)
	if err != nil || !d.Complete {
		t.Fatalf("Read: complete %t, %v", d.Complete, err)
	}
	for _, s := range d.Sockets {
		if s.Inode == ino {
			return s
		}
	}
	t.Fatalf("inode %d not among %d sockets", ino, len(d.Sockets))
	return Socket{}
}

func TestUDPSocketSeen(t *testing.T) {
	requireModules(t, "inet_diag", "udp_diag")
	for _, tc := range []struct {
		network, addr string
		family        uint8
	}{
		{"udp4", "127.0.0.1", unix.AF_INET},
		{"udp6", "::1", unix.AF_INET6},
	} {
		t.Run(tc.network, func(t *testing.T) {
			ip := netip.MustParseAddr(tc.addr)
			c, err := net.ListenUDP(tc.network, net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			s := find(t, UDP, inode(t, c))
			want := netip.AddrPortFrom(ip, c.LocalAddr().(*net.UDPAddr).AddrPort().Port())
			if s.Local != want || s.Family != tc.family || s.Proto != UDP {
				t.Fatalf("got %+v, want %v family %d", s, want, tc.family)
			}
		})
	}
}

// udpRow binds a UDP socket on each of addrs, on ports in a row below the
// ephemeral range, and returns the first port and the inodes.
func udpRow(t *testing.T, addrs ...string) (uint16, []uint64) {
	t.Helper()
	var err error
	for range 100 {
		first := uint16(10000 + rand.IntN(10000))
		var inodes []uint64
		for i, a := range addrs {
			ip, network := netip.MustParseAddr(a), "udp4"
			if ip.Is6() {
				network = "udp" // dual stack
			}
			var c *net.UDPConn
			if c, err = net.ListenUDP(network, net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, first+uint16(i)))); err != nil {
				break
			}
			t.Cleanup(func() { _ = c.Close() })
			inodes = append(inodes, inode(t, c))
		}
		if len(inodes) == len(addrs) {
			return first, inodes
		}
	}
	t.Fatalf("no free ports in a row: %v", err)
	return 0, nil
}

var row = netip.MustParseAddr("127.77.0.1")

// ReadPorts sees the sockets on both ends of the range and no others. Its
// answer for twelve sockets is too long to be Complete, but still holds
// the range.
func TestReadPortsKeepsRange(t *testing.T) {
	requireModules(t, "inet_diag", "udp_diag")
	first, inodes := udpRow(t, slices.Repeat([]string{row.String()}, 12)...)
	d, err := ReadPorts(t.Context(), UDP, row, first+1, first+2)
	if err != nil || !d.Complete {
		t.Fatalf("ReadPorts: complete %t, %v", d.Complete, err)
	}
	for i, ino := range inodes {
		seen := slices.ContainsFunc(d.Sockets, func(s Socket) bool { return s.Inode == ino })
		if want := i == 1 || i == 2; seen != want {
			t.Errorf("port %d: seen %t, want %t", first+uint16(i), seen, want)
		}
	}
	d, err = ReadPorts(t.Context(), UDP, row, first, first+11)
	if ok, retry := Occupied(d, row, UDP, first, first+11).Grantable(); err != nil || d.Complete || ok || retry {
		t.Errorf("twelve sockets: complete %t, ok %t, retry %t, %v", d.Complete, ok, retry, err)
	}
	for _, bind := range []netip.Addr{netip.IPv4Unspecified(), netip.IPv6Loopback()} {
		_, err := ReadPorts(t.Context(), UDP, bind, first, first+11)
		if err == nil || !strings.Contains(err.Error(), "is not an IPv4 address other than 0.0.0.0") {
			t.Errorf("ReadPorts for %v: %v, want it refused", bind, err)
		}
	}
}

// ReadPorts leaves out sockets bound to another address, however many,
// and keeps those bound to 0.0.0.0 or ::.
func TestReadPortsKeepsAddresses(t *testing.T) {
	requireModules(t, "inet_diag", "udp_diag")
	addrs := append(slices.Repeat([]string{"127.77.0.2"}, 12), "0.0.0.0", "::")
	first, inodes := udpRow(t, addrs...)
	d, err := ReadPorts(t.Context(), UDP, row, first, first+13)
	if err != nil || !d.Complete {
		t.Fatalf("ReadPorts: complete %t, %v", d.Complete, err)
	}
	for i, ino := range inodes {
		seen := slices.ContainsFunc(d.Sockets, func(s Socket) bool { return s.Inode == ino })
		if want := i >= 12; seen != want {
			t.Errorf("%s:%d: seen %t, want %t", addrs[i], first+uint16(i), seen, want)
		}
	}
}

// ReadBound leaves out sockets on 0.0.0.0 and ::, however many.
func TestReadBoundLeavesOutWildcards(t *testing.T) {
	requireModules(t, "inet_diag", "udp_diag")
	addrs := append(slices.Repeat([]string{"0.0.0.0", "::"}, 12), row.String())
	first, inodes := udpRow(t, addrs...)
	last := first + uint16(len(addrs)-1)
	d, err := ReadBound(t.Context(), UDP, row, first, last)
	if err != nil || !d.Complete || len(d.Sockets) != 1 || d.Sockets[0].Inode != inodes[len(inodes)-1] {
		t.Errorf("ReadBound: %+v, %v; want the socket on %v only", d, err, row)
	}
}

func TestReadCanceled(t *testing.T) {
	requireModules(t, "inet_diag", "udp_diag")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if d, err := Read(ctx, UDP); err == nil || d.Complete {
		t.Fatalf("complete %t, err %v", d.Complete, err)
	}
}

const (
	stateEstablished = 1
	stateSynSent     = 2
	stateTimeWait    = 6
	stateListen      = 10
)

// rawTCP4 returns a TCP socket bound to 127.0.0.1 and its inode and port.
func rawTCP4(t *testing.T) (int, uint64, uint16) {
	t.Helper()
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	if err := unix.Bind(fd, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	sa, err := unix.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		t.Fatal(err)
	}
	return fd, st.Ino, uint16(sa.(*unix.SockaddrInet4).Port)
}

func TestTCPBoundOnlySeen(t *testing.T) {
	requireModules(t, "inet_diag", "tcp_diag")
	_, ino, port := rawTCP4(t)
	s := find(t, TCP, ino)
	if s.Local != netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port) || s.Proto != TCP {
		t.Fatalf("got %+v, want 127.0.0.1:%d", s, port)
	}
}

func TestTCPListenSeen(t *testing.T) {
	requireModules(t, "inet_diag", "tcp_diag")
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	s := find(t, TCP, inode(t, l.(*net.TCPListener)))
	if s.Local != l.Addr().(*net.TCPAddr).AddrPort() || s.State != stateListen || s.Family != unix.AF_INET6 || s.UID != uint32(os.Getuid()) {
		t.Fatalf("got %+v, want %v listening, uid %d", s, l.Addr(), os.Getuid())
	}
}

// TestOtherStatesSeen covers the TCP and UDP states a dump with every state
// bit must list: connected, SYN_SENT and TIME_WAIT, which has no inode.
func TestOtherStatesSeen(t *testing.T) {
	requireModules(t, "inet_diag", "tcp_diag", "udp_diag")
	// A backlog of 0 takes one connection; the next SYN is dropped.
	lfd, _, port := rawTCP4(t)
	if err := unix.Listen(lfd, 0); err != nil {
		t.Fatal(err)
	}
	addr := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port).String()
	first, err := net.Dial("tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	if s := find(t, TCP, inode(t, first.(*net.TCPConn))); s.State != stateEstablished {
		t.Errorf("connected: state %d", s.State)
	}
	sfd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(sfd) }()
	if err := unix.Connect(sfd, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}, Port: int(port)}); err != unix.EINPROGRESS {
		t.Fatalf("connect: %v", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(sfd, &st); err != nil {
		t.Fatal(err)
	}
	if s := find(t, TCP, st.Ino); s.State != stateSynSent {
		t.Errorf("syn sent: state %d", s.State)
	}

	// The side that closes first goes to TIME_WAIT once the peer closes too.
	nfd, _, err := unix.Accept(lfd)
	if err != nil {
		t.Fatal(err)
	}
	local := first.LocalAddr().(*net.TCPAddr).AddrPort()
	_ = first.Close()
	_ = unix.Close(nfd)
	if !waitFor(t, func(s Socket) bool { return s.Local == local && s.State == stateTimeWait && s.Inode == 0 }) {
		t.Errorf("no TIME_WAIT socket at %v", local)
	}

	u, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:0")))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = u.Close() }()
	c, err := net.DialUDP("udp4", nil, u.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if s := find(t, UDP, inode(t, c)); s.State != stateEstablished {
		t.Errorf("connected UDP: state %d", s.State)
	}
}

// waitFor dumps TCP sockets until one matches, for up to 5 s.
func waitFor(t *testing.T, match func(Socket) bool) bool {
	t.Helper()
	for range 50 {
		d, err := Read(t.Context(), TCP)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(d.Sockets, match) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}
