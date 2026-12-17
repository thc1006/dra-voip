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

// rtpAt is RTP of ssrc from src to dst, s seconds after t0.
func rtpAt(s int, src, dst string, ssrc byte) capture.UDP {
	return capture.UDP{At: t0.Add(time.Duration(s) * time.Second), Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst),
		Payload: []byte{0x80, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, ssrc}}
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
		rtpAt(0, "10.77.0.21:4000", "10.77.0.11:20002", 0xa), // not the old sender
	}
	for s := 1; s <= 20; s++ {
		udps = append(udps, rtpAt(s, "10.77.0.22:4000", "10.77.0.11:20000", 0xb))
	}
	udps = append(udps,
		rtpAt(12, "10.77.0.11:20006", "10.77.0.24:4000", 0xb),
		rtpAt(13, "10.77.0.11:20006", "10.77.0.24:4000", 0xc),
		rtpAt(13, "10.77.0.11:20006", "10.77.0.23:4000", 0xb), // not to a later UA
		rtpAt(16, "10.77.0.11:20006", "10.77.0.24:4000", 0xb), // after the BYE
		sipAt(12, "c2", bye, "", 0),
		sipAt(15, "c3", bye, "", 0),
		rtpAt(21, "10.77.0.21:4000", "10.77.0.11:20002", 0xa),
	)
	got := PortReuse(udps, r, old, []netip.Addr{uaD})
	if got.FirstCall != "c1" || got.OldPort != netip.MustParseAddrPort("10.77.0.11:20000") || got.Reuse == nil ||
		got.Reuse.Later.CallID != "c3" || got.Reuse.First.At != t0 || !got.LaterEnd.Equal(t0.Add(15*time.Second)) ||
		got.Stale != 6 || got.Forwarded != 1 || got.NotCovered != "" {
		t.Errorf("PortReuse = %+v, reuse %+v; want c3 reusing c1's 20000 from 10 s to 15 s, 6 stale, 1 forwarded", got, got.Reuse)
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
