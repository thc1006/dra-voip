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
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

var (
	localIP  = netip.MustParseAddr("10.77.0.5")
	loopback = netip.MustParseAddr("127.0.0.1")
)

// udp6 binds an IPv6 UDP socket and returns its inode and port.
func udp6(t *testing.T, addr string, v6only int) (uint64, uint16) {
	t.Helper()
	fd, err := unix.Socket(unix.AF_INET6, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	if err := unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_V6ONLY, v6only); err != nil {
		t.Fatal(err)
	}
	if err := unix.Bind(fd, &unix.SockaddrInet6{Addr: netip.MustParseAddr(addr).As16()}); err != nil {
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
	return st.Ino, uint16(sa.(*unix.SockaddrInet6).Port)
}

func dump(t *testing.T, p Proto) Dump {
	t.Helper()
	d, err := Read(t.Context(), p)
	if err != nil || !d.Complete {
		t.Fatalf("Read: complete %t, %v", d.Complete, err)
	}
	return d
}

func hit(socks []Socket, ino uint64) bool {
	return slices.ContainsFunc(socks, func(s Socket) bool { return s.Inode == ino })
}

func sock(p Proto, a string, ino uint64) Socket {
	ap := netip.MustParseAddrPort(a)
	f := uint8(unix.AF_INET)
	if ap.Addr().Is6() {
		f = unix.AF_INET6
	}
	return Socket{Family: f, Proto: p, Local: ap, Inode: ino}
}

func TestV6WildcardWithoutV6OnlyOccupiesV4(t *testing.T) {
	requireModules(t, "inet_diag", "udp_diag", "tcp_diag")
	ino, port := udp6(t, "::", 0)
	if s := Occupied(dump(t, UDP), localIP, UDP, port, port); !s.Complete || !hit(s.Live, ino) {
		t.Errorf("UDP [::]:%d: %+v", port, s)
	}
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	ino, port = inode(t, l.(*net.TCPListener)), uint16(l.Addr().(*net.TCPAddr).Port)
	if s := Occupied(dump(t, TCP), loopback, TCP, port, port); !s.Complete || !hit(s.Live, ino) {
		t.Errorf("TCP [::]:%d: %+v", port, s)
	}
	// Without INET_DIAG_SKV6ONLY the socket counts as dual stack.
	d := Dump{Complete: true, Sockets: []Socket{sock(UDP, "[::]:30000", 7)}}
	if s := Occupied(d, localIP, UDP, 30000, 30001); len(s.Live) != 1 {
		t.Errorf("no attribute: %+v", s)
	}
}

func TestV6OnlyDoesNotOccupyV4(t *testing.T) {
	requireModules(t, "inet_diag", "udp_diag")
	ino, port := udp6(t, "::", 1)
	d := dump(t, UDP)
	if i := slices.IndexFunc(d.Sockets, func(s Socket) bool { return s.Inode == ino }); i < 0 || !d.Sockets[i].V6Only {
		t.Fatalf("socket %d not seen as V6ONLY", ino)
	}
	if s := Occupied(d, localIP, UDP, port, port); !s.Complete || hit(s.Live, ino) {
		t.Errorf("%+v", s)
	}
}

func TestV4MappedOccupiesV4(t *testing.T) {
	requireModules(t, "inet_diag", "udp_diag")
	ino, port := udp6(t, "::ffff:127.0.0.1", 0)
	d := dump(t, UDP)
	if s := Occupied(d, loopback, UDP, port, port); !s.Complete || !hit(s.Live, ino) {
		t.Errorf("127.0.0.1: %+v", s)
	}
	if s := Occupied(d, localIP, UDP, port, port); hit(s.Live, ino) {
		t.Errorf("%v: %+v", localIP, s)
	}
	mapped := Dump{Complete: true, Sockets: []Socket{sock(UDP, "[::ffff:0.0.0.0]:30000", 7)}}
	if s := Occupied(mapped, localIP, UDP, 30000, 30000); len(s.Live) != 1 {
		t.Errorf("mapped wildcard: %+v", s)
	}
}

func TestOccupiedSortsSockets(t *testing.T) {
	d := Dump{Complete: true, Sockets: []Socket{
		sock(TCP, "127.0.0.1:30000", 0),
		sock(TCP, "0.0.0.0:30001", 5),
		sock(UDP, "127.0.0.1:30000", 6),
		sock(TCP, "127.0.0.1:29989", 7),
		sock(TCP, "127.0.0.1:30011", 8),
		sock(TCP, "10.77.0.5:30000", 9),
		sock(TCP, "[::1]:30000", 10),
	}}
	s := Occupied(d, loopback, TCP, 29990, 30010)
	if !s.Complete || len(s.Orphan) != 1 || s.Orphan[0].Inode != 0 || len(s.Live) != 1 || s.Live[0].Inode != 5 {
		t.Errorf("%+v", s)
	}
	// Every IPv4 address collides with 0.0.0.0.
	if s := Occupied(d, netip.IPv4Unspecified(), TCP, 29990, 30010); !s.Complete || len(s.Orphan) != 1 || len(s.Live) != 2 {
		t.Errorf("bind 0.0.0.0: %+v", s)
	}
	if s := Occupied(d, netip.MustParseAddr("2001:db8::1"), TCP, 29990, 30010); s.Complete {
		t.Errorf("IPv6 bind: %+v", s)
	}
}

// The three uses of a scan, each with a complete dump that holds an orphan
// and, where it matters, a live socket too.
var (
	orphan = sock(TCP, "127.0.0.1:30000", 0)
	live   = sock(TCP, "127.0.0.1:30001", 5)
)

func TestCleaningIgnoresOrphans(t *testing.T) {
	for _, tc := range []struct {
		d    Dump
		want bool
	}{
		{Dump{Complete: true, Sockets: []Socket{orphan}}, true},
		{Dump{Complete: true, Sockets: []Socket{orphan, live}}, false},
		{Dump{Complete: false}, false},
	} {
		if got := Occupied(tc.d, loopback, TCP, 30000, 30001).Clear(); got != tc.want {
			t.Errorf("%+v: Clear %t", tc.d, got)
		}
	}
}

func TestGrantRetriesOnOrphans(t *testing.T) {
	for _, tc := range []struct {
		d         Dump
		ok, retry bool
	}{
		{Dump{Complete: true}, true, false},
		{Dump{Complete: true, Sockets: []Socket{orphan}}, false, true},
		{Dump{Complete: true, Sockets: []Socket{orphan, live}}, false, false},
		{Dump{Complete: false}, false, true},
		{Dump{Complete: false, Sockets: []Socket{orphan, live}}, false, false},
	} {
		if ok, retry := Occupied(tc.d, loopback, TCP, 30000, 30001).Grantable(); ok != tc.ok || retry != tc.retry {
			t.Errorf("%+v: ok %t retry %t", tc.d, ok, retry)
		}
	}
}

func TestPeriodicScanSkipsOrphans(t *testing.T) {
	d := Dump{Complete: true, Sockets: []Socket{orphan, live}}
	if got, ok := Occupied(d, loopback, TCP, 30000, 30001).Periodic(); !ok || len(got) != 1 || got[0] != live {
		t.Errorf("got %+v, %t; want the live socket", got, ok)
	}
	d.Complete = false
	if got, ok := Occupied(d, loopback, TCP, 30000, 30001).Periodic(); ok || got != nil {
		t.Errorf("incomplete: %+v, %t", got, ok)
	}
}

func TestOccupiedCountsInodeOnce(t *testing.T) {
	d := Dump{Complete: true, Sockets: []Socket{live, orphan, live, orphan}}
	if s := Occupied(d, loopback, TCP, 30000, 30001); len(s.Live) != 1 || len(s.Orphan) != 2 {
		t.Errorf("live %+v, orphans %+v; want one live socket and two orphans", s.Live, s.Orphan)
	}
}

func TestNetlinkErrorIsUnknown(t *testing.T) {
	a := netip.MustParseAddrPort("10.77.0.5:30000")
	eperm := int32(unix.EPERM)
	nlerr := nlmsg(unix.NLMSG_ERROR, 0, 1, append(binary.NativeEndian.AppendUint32(nil, uint32(-eperm)), make([]byte, 16)...))
	intr := nlmsg(unix.SOCK_DIAG_BY_FAMILY, unix.NLM_F_MULTI|unix.NLM_F_DUMP_INTR, 1, diagMsg(a, 7, 98))
	for name, c := range map[string]*fakeConn{
		"NLMSG_ERROR":         {replies: [][]byte{sockMsg, nlerr}},
		"NLMSG_DONE error":    {replies: [][]byte{sockMsg, done(1, -eperm)}},
		"NLM_F_DUMP_INTR":     {replies: [][]byte{sockMsg, intr, done(1, 0), done(2, 0)}},
		"permission":          {replies: [][]byte{sockMsg}, err: unix.EPERM},
		"I/O":                 {replies: [][]byte{sockMsg}, err: unix.EIO},
		"malformed attribute": {replies: [][]byte{nlmsg(unix.SOCK_DIAG_BY_FAMILY, unix.NLM_F_MULTI, 1, diagMsg(a, 7, 99, 200, 0, 11, 0))}},
	} {
		t.Run(name, func(t *testing.T) {
			d, err := read(t.Context(), c, UDP, nil)
			if err == nil || d.Complete {
				t.Fatalf("complete %t, err %v", d.Complete, err)
			}
			s := Occupied(d, localIP, UDP, 30000, 30000)
			if ok, _ := s.Grantable(); s.Clear() || ok {
				t.Fatalf("scan of a failed dump: %+v", s)
			}
		})
	}
}

// When the answer for a range is too long, Every finds each socket, and
// without it one live socket is enough. One port is completed by the full
// dump.
func TestReaderOccupied(t *testing.T) {
	bind := netip.MustParseAddr("10.77.0.11")
	for _, tc := range []struct {
		name          string
		every         bool
		sockets, port int // port 0: one socket a port
		orphans       bool
		complete      bool
		live          int
	}{
		{"fits", false, 8, 0, false, true, 8},
		{"does not fit", true, 9, 0, false, true, 9},
		{"does not fit, one is enough", false, 9, 0, false, false, 8},
		{"orphans do not fit", false, 9, 0, true, true, 0},
		{"one port does not fit", false, 9, 20005, false, true, 9},
	} {
		var all Dump
		for i := range tc.sockets {
			port := uint16(20000 + i)
			if tc.port != 0 {
				port = uint16(tc.port)
			}
			s := Socket{Proto: UDP, Local: netip.AddrPortFrom(bind, port), Inode: uint64(i + 1)}
			if tc.orphans {
				s.Inode = 0
			}
			all.Sockets = append(all.Sockets, s)
		}
		all.Complete = true
		r := Reader{Every: tc.every,
			All: func(context.Context, Proto) (Dump, error) { return all, nil },
			Ports: func(_ context.Context, _ Proto, _ netip.Addr, first, last uint16) (Dump, error) {
				d := Dump{Complete: true}
				for _, s := range all.Sockets {
					if p := s.Local.Port(); p < first || p > last {
						continue
					}
					if len(d.Sockets) == 8 {
						d.Complete = false
						break
					}
					d.Sockets = append(d.Sockets, s)
				}
				return d, nil
			}}
		first, last := uint16(20000), uint16(20255)
		if tc.port != 0 {
			first, last = uint16(tc.port), uint16(tc.port)
		}
		s, err := r.Occupied(t.Context(), bind, UDP, first, last)
		if err != nil || s.Complete != tc.complete || len(s.Live) != tc.live {
			t.Errorf("%s: %d live, complete %t, %v; want %d, %t", tc.name, len(s.Live), s.Complete, err, tc.live, tc.complete)
		}
		if tc.orphans && len(s.Orphan) != tc.sockets {
			t.Errorf("%s: %d orphans, want %d", tc.name, len(s.Orphan), tc.sockets)
		}
	}
}

// A dump that fails anywhere in the range fails the scan, and a full dump
// that is not Complete leaves it incomplete.
func TestReaderOccupiedFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		port uint16 // whose dump fails
		all  error  // of the full dump
		want error
	}{
		{"lower half", 20000, nil, unix.EIO},
		{"upper half", 20001, nil, unix.EIO},
		{"full dump", 0, unix.EIO, unix.EIO},
		{"full dump incomplete", 0, nil, nil},
	} {
		r := Reader{
			All: func(context.Context, Proto) (Dump, error) { return Dump{}, tc.all },
			Ports: func(_ context.Context, _ Proto, _ netip.Addr, first, last uint16) (Dump, error) {
				if first == last && first == tc.port {
					return Dump{}, unix.EIO
				}
				return Dump{}, nil
			}}
		if s, err := r.Occupied(t.Context(), localIP, UDP, 20000, 20001); s.Complete || !errors.Is(err, tc.want) {
			t.Errorf("%s: complete %t, %v; want an incomplete scan and %v", tc.name, s.Complete, err, tc.want)
		}
	}
}

// bound binds a socket of p to addr, on a port the kernel picks, then sets
// SO_REUSEADDR on it. It returns the port.
func bound(t *testing.T, p Proto, addr string) uint16 {
	t.Helper()
	typ, a := unix.SOCK_DGRAM, netip.MustParseAddr(addr)
	if p == TCP {
		typ = unix.SOCK_STREAM
	}
	family, sa := unix.AF_INET6, unix.Sockaddr(&unix.SockaddrInet6{Addr: a.As16()})
	if a.Is4() {
		family, sa = unix.AF_INET, &unix.SockaddrInet4{Addr: a.As4()}
	}
	fd, err := unix.Socket(family, typ|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	if err := unix.Bind(fd, sa); err != nil {
		t.Fatal(err)
	}
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); err != nil {
		t.Fatal(err)
	}
	if sa, err = unix.Getsockname(fd); err != nil {
		t.Fatal(err)
	}
	if sa, ok := sa.(*unix.SockaddrInet4); ok {
		return uint16(sa.Port)
	}
	return uint16(sa.(*unix.SockaddrInet6).Port)
}

// One port whose answers show no live socket is free only if none is bound
// to an address that collides. The check leaves the port free.
func TestReaderOccupiedChecksPort(t *testing.T) {
	requireModules(t, "inet_diag", "udp_diag", "tcp_diag")
	r := Reader{
		All:   func(context.Context, Proto) (Dump, error) { return Dump{Complete: true}, nil },
		Ports: func(context.Context, Proto, netip.Addr, uint16, uint16) (Dump, error) { return Dump{}, nil },
	}
	for addr, free := range map[string]bool{
		row.String():             false,
		"::ffff:" + row.String(): false,
		"0.0.0.0":                false,
		"::":                     false,
		"127.77.0.2":             true,
	} {
		for _, p := range []Proto{UDP, TCP} {
			port := bound(t, p, addr)
			for range 2 {
				s, err := r.Occupied(t.Context(), row, p, port, port)
				if ok, retry := s.Grantable(); err != nil || ok != free || retry == free || s.Clear() != free {
					t.Errorf("proto %d, %s bound: free %t, retry %t, clear %t, %v; want free %t", p, addr, ok, retry, s.Clear(), err, free)
				}
			}
		}
	}
}
