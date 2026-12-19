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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// rtpAt is RTP of ssrc with sequence number seq from src to dst, ms
// milliseconds after t0.
func rtpAt(ms int, src, dst string, ssrc, seq byte) capture.UDP {
	return capture.UDP{At: t0.Add(time.Duration(ms) * time.Millisecond), Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst),
		Payload: []byte{0x80, 0, 0, seq, 0, 0, 0, 0, 0, 0, 0, ssrc}}
}

func TestPortReuse(t *testing.T) {
	r := topology.Relay{Host: topology.Host{Name: "relay-1", IP: relay}, MediaMin: 20000, MediaMax: 20255}
	old, uaD := netip.MustParseAddrPort("10.77.0.22:4000"), netip.MustParseAddr("10.77.0.24")
	invite, ok, bye := "INVITE sip:b@x SIP/2.0", "SIP/2.0 200 OK", "BYE sip:d@x SIP/2.0"
	udps := []capture.UDP{
		sipAt(0, "c1", invite, "10.77.0.11", 20000),
		sipAt(0, "c1", ok, "10.77.0.11", 20002),
		sipAt(5, "c2", invite, "10.77.0.11", 20004),
		sipAt(10, "c3", invite, "10.77.0.11", 20000),
		rtpAt(0, "10.77.0.21:4000", "10.77.0.11:20002", 0xa, 1), // not the old sender
	}
	for s := 1; s <= 20; s++ {
		udps = append(udps, rtpAt(s*1000, "10.77.0.22:4000", "10.77.0.11:20000", 0xb, byte(s)))
	}
	rtcp := rtpAt(13500, "10.77.0.11:20006", "10.77.0.24:4000", 0xe, 1)
	rtcp.Payload[1] = 200
	udps = append(udps,
		rtpAt(9000, "10.77.0.24:4000", "10.77.0.11:20000", 0xd, 1),  // before the later call
		rtpAt(11000, "10.77.0.24:4000", "10.77.0.11:20006", 0xd, 2), // to another port
		rtpAt(11900, "10.77.0.22:4000", "10.77.0.11:20000", 0xb, 100),
		rtpAt(12000, "10.77.0.11:20006", "10.77.0.24:4000", 0xb, 12),
		rtpAt(12000, "10.77.0.24:4000", "10.77.0.11:20000", 0xd, 3),   // the later UA's first packet on the port
		rtpAt(12100, "10.77.0.11:20006", "10.77.0.24:4000", 0xb, 100), // in before it, out after
		rtpAt(13000, "10.77.0.24:4000", "10.77.0.11:20000", 0xd, 4),
		rtpAt(13000, "10.77.0.11:20006", "10.77.0.24:4000", 0xc, 1),
		rtcp,
		rtpAt(14000, "10.77.0.11:20006", "10.77.0.24:4000", 0xb, 14), // in after it
		rtpAt(13000, "10.77.0.11:20006", "10.77.0.23:4000", 0xb, 13), // not to a later UA
		rtpAt(16000, "10.77.0.11:20006", "10.77.0.24:4000", 0xb, 16), // after the BYE
		sipAt(12, "c2", bye, "", 0),
		sipAt(15, "c3", bye, "", 0),
		rtpAt(21000, "10.77.0.21:4000", "10.77.0.11:20002", 0xa, 2),
	)
	got := PortReuse(udps, r, old, []netip.Addr{uaD})
	if got.FirstCall != "c1" || got.OldPort != netip.MustParseAddrPort("10.77.0.11:20000") || got.Reuse == nil ||
		got.Reuse.Later.CallID != "c3" || got.Reuse.First.At != t0 || !got.LaterEnd.Equal(t0.Add(15*time.Second)) ||
		got.Stale != 7 || got.Forwarded != 3 || !got.Learned.Equal(t0.Add(12*time.Second)) || got.ForwardedAfter != 1 ||
		len(got.LaterMedia) != 1 || got.LaterMedia[0] != 1 || got.NotCovered != "" {
		t.Errorf("PortReuse = %+v, reuse %+v; want c3 reusing c1's 20000 from 10 s to 15 s, 7 stale, 3 forwarded, "+
			"the later UA from 12 s, 1 forwarded after, 1 RTP packet of its own", got, got.Reuse)
	}

	for _, tc := range []struct {
		name string
		udps []capture.UDP
		want string
	}{
		{"no old RTP", udps[1:3], "no call through the relay, or no RTP from the old sender to it"},
		{"no later use", append(udps[:3:3], udps[4:]...), "no later call got the old sender's relay port"},
		{"first call without the port", append([]capture.UDP{sipAt(0, "c0", invite, "10.77.0.11", 20008)}, udps...),
			"the first call through the relay did not get the old sender's relay port"},
		{"old sender stopped", udps[:14], "no packet of the old sender reached its relay port while the later call lasted"},
	} {
		if got := PortReuse(tc.udps, r, old, []netip.Addr{uaD}); got.NotCovered != tc.want {
			t.Errorf("%s: not covered %q, want %q", tc.name, got.NotCovered, tc.want)
		}
	}
}
