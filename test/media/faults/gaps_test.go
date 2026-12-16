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
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestSendGaps(t *testing.T) {
	r := topology.Relay{Host: topology.Host{Name: "relay-1", IP: relay}, NGPort: 25001, MediaMin: 20000, MediaMax: 20255}
	a, b := netip.MustParseAddrPort("10.77.0.21:4000"), netip.MustParseAddrPort("10.77.0.22:4000")
	rtcpA := netip.AddrPortFrom(a.Addr(), 4001)
	rtpPkt, rtcpPkt := []byte{0x80, 0x00, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1}, []byte{0x80, 200, 0, 6, 0, 0, 0, 1}
	at := func(ms int, src netip.AddrPort, port uint16, p []byte) capture.UDP {
		return capture.UDP{At: t0.Add(time.Duration(ms) * time.Millisecond), Src: src, Dst: netip.AddrPortFrom(relay, port), Payload: p}
	}
	media := []capture.UDP{
		at(0, a, 20000, rtpPkt),
		at(20, a, 20000, rtpPkt),
		at(1000, rtcpA, 20001, rtcpPkt),
		at(2000, a, 25001, rtpPkt),                              // to the NG port
		at(3000, a, 20000, []byte{0x80, 0, 0}),                  // not RTP
		at(4000, a, 20000, append([]byte{0x40}, rtpPkt[1:]...)), // version 1
		at(5000, a, 20000, rtpPkt),
		at(5000, b, 20002, rtpPkt),
		at(6500, rtcpA, 20001, rtcpPkt),
		{At: t0.Add(9 * time.Second), Src: netip.AddrPortFrom(relay, 20000), Dst: a, Payload: rtpPkt}, // from the relay
		at(12000, rtcpA, 20001, rtcpPkt), // as long as the gap before
	}
	ms := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Millisecond) }
	gap := func(src netip.Addr, kind string, n, from, to, first, last int) Gap {
		return Gap{Src: src, Kind: kind, Packets: n, From: ms(from), To: ms(to), First: ms(first), Last: ms(last)}
	}
	want := []Gap{
		gap(a.Addr(), "all", 6, 6500, 12000, 0, 12000),
		gap(a.Addr(), "rtp", 3, 20, 5000, 0, 5000),
		gap(a.Addr(), "rtcp", 3, 1000, 6500, 1000, 12000),
		gap(b.Addr(), "all", 1, 5000, 5000, 5000, 5000),
		gap(b.Addr(), "rtp", 1, 5000, 5000, 5000, 5000),
	}
	if got := SendGaps(media, r); !slices.Equal(got, want) {
		t.Errorf("SendGaps:\n got %+v\nwant %+v", got, want)
	}
	if got := want[2].Longest(); got != 5500*time.Millisecond {
		t.Errorf("Longest of %+v = %v, want 5.5s", want[2], got)
	}
}

func TestMediaKind(t *testing.T) {
	for _, tc := range []struct {
		name string
		b    []byte
		want string
	}{
		{"RTP with the marker bit", []byte{0x80, 0x80, 0, 1, 0, 0, 0, 0}, "rtp"},
		{"RTP of type 96 with the marker bit", []byte{0x80, 224, 0, 1, 0, 0, 0, 0}, "rtp"},
		{"RTP of type 63 with the marker bit", []byte{0x80, 191, 0, 1, 0, 0, 0, 0}, "rtp"},
		{"RTCP type 192", []byte{0x80, 192, 0, 1, 0, 0, 0, 0}, "rtcp"},
		{"RTCP type 223", []byte{0x80, 223, 0, 1, 0, 0, 0, 0}, "rtcp"},
		{"seven bytes", []byte{0x80, 200, 0, 1, 0, 0, 0}, ""},
		{"four bytes", []byte{0x80, 0, 0, 1}, ""},
		{"version 1", []byte{0x40, 0, 0, 1, 0, 0, 0, 0}, ""},
	} {
		if got := mediaKind(tc.b); got != tc.want {
			t.Errorf("%s: mediaKind = %q, want %q", tc.name, got, tc.want)
		}
	}
}
