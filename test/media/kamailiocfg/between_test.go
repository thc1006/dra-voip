//go:build g0a && linux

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

package kamailiocfg_test

import (
	"bytes"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// between forwards the SIP and media of a UA, which has the SIP port 5060 and
// the media ports 4000 and 4001 of ua. The UA sees Kamailio and the relay at
// in, and they see the UA at out.
type between struct {
	ua, in, out netip.Addr
	reject      atomic.Bool // answer INVITEs to the UA with 488

	mu    sync.Mutex
	final sipResponse   // the last final one to an INVITE of the UA
	media []capture.UDP // from ua to in and back
}

type sipResponse struct {
	at    time.Time
	start string
}

// newBetween returns a between on loopback addresses of its own, which
// forwards until t ends.
func newBetween(t *testing.T, kamailio netip.AddrPort, relay topology.Relay) *between {
	t.Helper()
	// Not in the relays' 127.77.0.0/16, and none the start of another.
	x, y := byte(80+rand.IntN(100)), byte(rand.IntN(256))
	ip := func(last byte) netip.Addr { return netip.AddrFrom4([4]byte{127, x, y, last}) }
	b := &between{ua: ip(11), in: ip(12), out: ip(13)}

	in, out := listenAt(t, b.in, 5060), listenAt(t, b.out, 5060)
	up := strings.NewReplacer(b.ua.String(), b.out.String(), b.in.String()+":5060", kamailio.String(), b.in.String(), kamailio.String())
	down := strings.NewReplacer(b.out.String(), b.ua.String(), kamailio.String(), b.in.String()+":5060", relay.IP.String(), b.in.String())
	go forward(in, func(p []byte, _ uint16) {
		if m, err := sipua.Parse([]byte(up.Replace(string(p)))); err == nil {
			_, _ = out.WriteToUDPAddrPort(m.Bytes(), kamailio)
		}
	})
	go forward(out, func(p []byte, _ uint16) {
		m, err := sipua.Parse([]byte(down.Replace(string(p))))
		switch {
		case err != nil:
		case b.reject.Load() && strings.HasPrefix(m.Start, "ACK "):
		case b.reject.Load() && strings.HasPrefix(m.Start, "INVITE "):
			_, _ = out.WriteToUDPAddrPort(rejection(p), kamailio)
		default:
			if sipua.Is("INVITE", true)(m) {
				b.mu.Lock()
				b.final = sipResponse{time.Now(), m.Start}
				b.mu.Unlock()
			}
			_, _ = in.WriteToUDPAddrPort(m.Bytes(), netip.AddrPortFrom(b.ua, 5060))
		}
	})

	ins, outs := map[uint16]*net.UDPConn{}, map[uint16]*net.UDPConn{4000: listenAt(t, b.out, 4000), 4001: listenAt(t, b.out, 4001)}
	for port := relay.MediaMin; port <= relay.MediaMax; port++ {
		ins[port] = listenAt(t, b.in, port)
	}
	for port, c := range ins {
		go forward(c, func(p []byte, from uint16) {
			b.record(p, netip.AddrPortFrom(b.ua, from), netip.AddrPortFrom(b.in, port))
			_, _ = outs[from].WriteToUDPAddrPort(p, netip.AddrPortFrom(relay.IP, port))
		})
	}
	for port, c := range outs {
		go forward(c, func(p []byte, from uint16) {
			b.record(p, netip.AddrPortFrom(b.in, from), netip.AddrPortFrom(b.ua, port))
			_, _ = ins[from].WriteToUDPAddrPort(p, netip.AddrPortFrom(b.ua, port))
		})
	}
	return b
}

func listenAt(t *testing.T, ip netip.Addr, port uint16) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, port)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// forward calls send with each datagram that c gets and the port it is from,
// until c is closed.
func forward(c *net.UDPConn, send func(p []byte, from uint16)) {
	buf := make([]byte, 65535)
	for {
		n, from, err := c.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		send(bytes.Clone(buf[:n]), from.Port())
	}
}

// rejection is a 488 to the request p.
func rejection(p []byte) []byte {
	m, _ := sipua.Parse(p)
	return sipua.Reply(m, "488 Not Acceptable Here", "", "", "").Bytes()
}

func (b *between) record(p []byte, src, dst netip.AddrPort) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.media = append(b.media, capture.UDP{At: time.Now(), Src: src, Dst: dst, Payload: p})
}

// recorded returns the media so far and the last final response.
func (b *between) recorded() ([]capture.UDP, sipResponse) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.media), b.final
}

// between changes the addresses in SIP both ways, answers an INVITE itself
// once reject is set, and records the media that it forwards.
func TestBetween(t *testing.T) {
	relay := topology.Relay{Host: topology.Host{IP: netip.MustParseAddr("127.78.0.1")}, MediaMin: 20000, MediaMax: 20001}
	kamailio := listenAt(t, netip.MustParseAddr("127.0.0.1"), 0)
	sip := kamailio.LocalAddr().(*net.UDPAddr).AddrPort()
	b := newBetween(t, sip, relay)
	ua, uaMedia, relayMedia := listenAt(t, b.ua, 5060), listenAt(t, b.ua, 4000), listenAt(t, relay.IP, 20000)
	in, out := b.in.String(), b.out.String()
	invite := func(uri, addr string) string {
		return string(sipua.Msg{Start: "INVITE sip:callee@" + uri + " SIP/2.0", Hdrs: [][2]string{{"cseq", "2 INVITE"}}, Body: "c=IN IP4 " + addr}.Bytes())
	}
	reply := func(status, addr string) string {
		return string(sipua.Msg{Start: "SIP/2.0 " + status, Hdrs: [][2]string{{"cseq", "2 INVITE"}}, Body: addr}.Bytes())
	}
	for _, tc := range []struct {
		name       string
		from       *net.UDPConn
		ip         netip.Addr
		port       uint16
		to         *net.UDPConn
		sent, want string
	}{
		{"INVITE to Kamailio", ua, b.in, 5060, kamailio, invite(in+":5060", b.ua.String()), invite(sip.String(), out)},
		{"200 to the UA", kamailio, b.out, 5060, ua, reply("200 OK", relay.IP.String()), reply("200 OK", in)},
		{"INVITE to the UA", kamailio, b.out, 5060, ua, invite(out, relay.IP.String()), invite(b.ua.String(), in)},
		{"rejected INVITE", kamailio, b.out, 5060, kamailio, invite(out, relay.IP.String()), reply("488 Not Acceptable Here", "")},
		{"media to the relay", uaMedia, b.in, 20000, relayMedia, "up", "up"},
		{"media to the UA", relayMedia, b.out, 4000, uaMedia, "down", "down"},
	} {
		b.reject.Store(tc.name == "rejected INVITE")
		if _, err := tc.from.WriteToUDPAddrPort([]byte(tc.sent), netip.AddrPortFrom(tc.ip, tc.port)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 2048)
		_ = tc.to.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, err := tc.to.Read(buf)
		if got := string(buf[:n]); err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v, want %q", tc.name, got, err, tc.want)
		}
	}
	media, final := b.recorded()
	if final.start != "SIP/2.0 200 OK" {
		t.Errorf("last final response %q, want the 200", final.start)
	}
	uaAt, inAt := netip.AddrPortFrom(b.ua, 4000), netip.AddrPortFrom(b.in, 20000)
	if len(media) != 2 || media[0].Src != uaAt || media[0].Dst != inAt || media[1].Src != inAt || media[1].Dst != uaAt {
		t.Errorf("recorded %v, want a packet from %v to %v and one back", media, uaAt, inAt)
	}
}
