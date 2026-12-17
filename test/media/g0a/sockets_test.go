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
	"math/rand/v2"
	"net"
	"net/netip"
	"testing"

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
		if n, err := MediaSockets(r); n != tc.want || err != nil {
			t.Errorf("ports %d to %d: %d sockets (%v), want %d", tc.first, tc.last, n, err, tc.want)
		}
	}
}
