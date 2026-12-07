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
	"cmp"
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"os"
	"syscall"
	"testing"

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
		"MSG_TRUNC":            {replies: [][]byte{sockMsg, done(1, 0)}, trunc: true},
		"message past the end": {replies: [][]byte{cut}},
		"not from the kernel":  {replies: [][]byte{sockMsg, done(1, 0), done(2, 0)}, sender: 4242},
	} {
		t.Run(name, func(t *testing.T) {
			d, err := read(t.Context(), c, UDP)
			if err == nil || d.Complete {
				t.Fatalf("complete %t, err %v", d.Complete, err)
			}
		})
	}
	whole := &fakeConn{replies: [][]byte{sockMsg, done(1, 0), done(2, 0)}}
	if d, err := read(t.Context(), whole, UDP); err != nil || !d.Complete || len(d.Sockets) != 1 {
		t.Fatalf("whole dump: %+v, %v", d, err)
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

func TestReadCanceled(t *testing.T) {
	requireModules(t, "inet_diag", "udp_diag")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if d, err := Read(ctx, UDP); err == nil || d.Complete {
		t.Fatalf("complete %t, err %v", d.Complete, err)
	}
}
