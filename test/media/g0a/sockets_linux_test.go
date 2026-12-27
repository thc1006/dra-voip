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

package g0a

import (
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestMediaSockets(t *testing.T) {
	ip := netip.AddrFrom4([4]byte{127, 79, byte(rand.IntN(256)), byte(1 + rand.IntN(254))})
	c, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	port := uint16(c.LocalAddr().(*net.UDPAddr).Port)
	for _, tc := range []struct {
		first, last uint16
		want        int
	}{{port, port, 1}, {port + 1, port + 1, 0}} {
		r := topology.Relay{Host: topology.Host{IP: ip}, MediaMin: tc.first, MediaMax: tc.last}
		if n, err := MediaSockets(t.Context(), r); n != tc.want || err != nil {
			t.Errorf("ports %d to %d: %d sockets (%v), want %d", tc.first, tc.last, n, err, tc.want)
		}
	}
}

// reusePort opens sockets that can share a port.
var reusePort = net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) (err error) {
	if cerr := c.Control(func(fd uintptr) {
		err = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
	}); cerr != nil {
		return cerr
	}
	return err
}}

// Twenty sockets on 0.0.0.0, all on one of the relay's ports, are not
// counted and do not make the count fail.
func TestMediaSocketsWildcard(t *testing.T) {
	ip := netip.AddrFrom4([4]byte{127, 79, byte(rand.IntN(256)), byte(1 + rand.IntN(254))})
	port := func(addr netip.AddrPort) uint16 {
		t.Helper()
		c, err := reusePort.ListenPacket(t.Context(), "udp4", addr.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c.LocalAddr().(*net.UDPAddr).AddrPort().Port()
	}
	own, shared := port(netip.AddrPortFrom(ip, 0)), port(netip.AddrPortFrom(netip.IPv4Unspecified(), 0))
	for range 19 {
		port(netip.AddrPortFrom(netip.IPv4Unspecified(), shared))
	}
	r := topology.Relay{Host: topology.Host{IP: ip}, MediaMin: min(own, shared), MediaMax: max(own, shared)}
	if n, err := MediaSockets(t.Context(), r); n != 1 || err != nil {
		t.Errorf("%d sockets (%v), want 1", n, err)
	}
}

// The kernel also reports a socket on the relay's address mapped into IPv6.
// It is not counted.
func TestMediaSocketsMapped(t *testing.T) {
	ip := netip.AddrFrom4([4]byte{127, 79, byte(rand.IntN(256)), byte(1 + rand.IntN(254))})
	fd, err := unix.Socket(unix.AF_INET6, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()
	if err := unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_V6ONLY, 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.Bind(fd, &unix.SockaddrInet6{Addr: ip.As16()}); err != nil {
		t.Fatal(err)
	}
	sa, err := unix.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(sa.(*unix.SockaddrInet6).Port)
	d, err := sockdiag.ReadBound(t.Context(), sockdiag.UDP, ip, port, port)
	if err != nil || len(d.Sockets) != 1 {
		t.Fatalf("the kernel reports %d sockets (%v), want 1", len(d.Sockets), err)
	}
	r := topology.Relay{Host: topology.Host{IP: ip}, MediaMin: port, MediaMax: port}
	if n, err := MediaSockets(t.Context(), r); n != 0 || err != nil {
		t.Errorf("%d sockets (%v), want 0", n, err)
	}
}

// Twenty sockets, added one by one, outgrow one short answer. The count
// stays right on many ports and becomes an error on one.
func TestMediaSocketsAnswerSize(t *testing.T) {
	for name, onePort := range map[string]bool{"many ports": false, "one port": true} {
		t.Run(name, func(t *testing.T) {
			ip := netip.AddrFrom4([4]byte{127, 79, byte(rand.IntN(256)), byte(1 + rand.IntN(254))})
			r := topology.Relay{Host: topology.Host{IP: ip}}
			fit, tooLong := 0, 0
			for n := 1; n <= 20; n++ {
				port := r.MediaMax
				if n > 1 && !onePort {
					port++
				}
				c, err := reusePort.ListenPacket(t.Context(), "udp4", netip.AddrPortFrom(ip, port).String())
				for ; !onePort && errors.Is(err, unix.EADDRINUSE); port++ {
					c, err = reusePort.ListenPacket(t.Context(), "udp4", netip.AddrPortFrom(ip, port+1).String())
				}
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = c.Close() }()
				r.MediaMax = c.LocalAddr().(*net.UDPAddr).AddrPort().Port()
				if n == 1 {
					r.MediaMin = r.MediaMax
				}
				d, err := sockdiag.ReadBound(t.Context(), sockdiag.UDP, ip, r.MediaMin, r.MediaMax)
				if err != nil {
					t.Fatal(err)
				}
				if d.Complete {
					fit = n
				} else if tooLong == 0 {
					tooLong = n
				}
				got, err := MediaSockets(t.Context(), r)
				if onePort && !d.Complete {
					if err == nil {
						t.Errorf("%d sockets on one port: counted %d, want an error", n, got)
					}
					// Halving a range of two ports must not lose the error.
					lo, hi := r, r
					lo.MediaMax++
					hi.MediaMin--
					for _, r := range []topology.Relay{lo, hi} {
						if got, err := MediaSockets(t.Context(), r); err == nil {
							t.Errorf("%d sockets on one of ports %d and %d: counted %d, want an error", n, r.MediaMin, r.MediaMax, got)
						}
					}
				} else if got != n || err != nil {
					t.Errorf("%d sockets (%v), want %d", got, err, n)
				}
			}
			if fit == 0 || tooLong != fit+1 {
				t.Errorf("%d sockets fit in one answer and %d do not, want both sides of the limit", fit, tooLong)
			}
		})
	}
}

func TestMediaSocketsChurn(t *testing.T) {
	ip := netip.AddrFrom4([4]byte{127, 79, byte(rand.IntN(256)), byte(1 + rand.IntN(254))})
	r := topology.Relay{Host: topology.Host{IP: ip}, MediaMin: 65535}
	const want = 12 // too many for one short answer
	for range want {
		c, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		port := c.LocalAddr().(*net.UDPAddr).AddrPort().Port()
		r.MediaMin, r.MediaMax = min(r.MediaMin, port), max(r.MediaMax, port)
	}
	// Sockets of other addresses on the lowest port open and close while the
	// count runs. The kernel keeps the sockets of a port in one hash slot.
	var stop atomic.Bool
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop.Store(true)
	for i := range 2 {
		wg.Go(func() {
			for !stop.Load() {
				var cs []*net.UDPConn
				for j := range 250 {
					if c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 80, byte(i), byte(j)), Port: int(r.MediaMin)}); err == nil {
						cs = append(cs, c)
					}
				}
				for _, c := range cs {
					_ = c.Close()
				}
			}
		})
	}
	for i := range 200 {
		if n, err := MediaSockets(t.Context(), r); n != want || err != nil {
			t.Fatalf("count %d: %d sockets (%v), want %d", i+1, n, err, want)
		}
	}
}
