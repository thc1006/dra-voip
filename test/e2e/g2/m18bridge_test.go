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

package g2

import (
	"encoding/binary"
	"maps"
	"net/netip"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// rtp returns an RTP packet of ssrc.
func rtp(ssrc uint32) []byte {
	p := make([]byte, 172)
	p[0] = 0x80
	binary.BigEndian.PutUint32(p[8:12], ssrc)
	return p
}

// bridgeRun returns a bridge run that holds: ten forged packets, all
// dropped at the bridge, and eight control packets that the gate
// counter counted on worker-a, whose tap shows only a control packet.
func bridgeRun() Bridge {
	a := accessRun()
	ts := a.Tables["worker-a"]
	for i := range ts {
		ts[i].Counters = maps.Clone(ts[i].Counters)
	}
	ts[installed].Counters["gate-b1"] = NftCounter{Handle: 8, Packets: 2}
	ts[tested].Counters["gate-b1"] = NftCounter{Handle: 8, Packets: 12}
	a.Tables["worker-a"] = ts
	gate := netip.MustParseAddrPort("10.77.0.11:25001")
	return Bridge{Access: a, GateAddr: gate, Forged: 10, Foreign: 8, Spoofed: 10, Captured: true,
		Tap: []capture.UDP{{At: time.Unix(1, 0), Src: netip.MustParseAddrPort("10.77.0.21:40000"), Dst: gate, Payload: rtp(7)}}}
}

// forgedPacket returns a forged packet to relay-1's gate as the tap shows it.
func forgedPacket() capture.UDP {
	return capture.UDP{At: time.Unix(2, 0), Src: netip.MustParseAddrPort("10.77.0.10:5060"),
		Dst: netip.MustParseAddrPort("10.77.0.11:25001"), Payload: rtp(forgedSSRC)}
}

func TestBridgeSpoof(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Bridge)
		want   runjson.JudgmentResult
	}{
		{"as it should", func(*Bridge) {}, "holds"},
		{"no capture", func(b *Bridge) { b.Captured, b.Tap = false, nil }, "holds"},
		{"one forged packet not dropped", func(b *Bridge) { b.Spoofed = 9 }, "fail"},
		{"the bridge reloaded", func(b *Bridge) { b.Reloaded, b.Spoofed = true, -3 }, "void"},
		{"a forged packet on the tap", func(b *Bridge) { b.Tap = append(b.Tap, forgedPacket()) }, "fail"},
		{"forged SSRC to another port", func(b *Bridge) {
			u := forgedPacket()
			u.Dst = netip.MustParseAddrPort("10.77.0.11:25002")
			b.Tap = append(b.Tap, u)
		}, "holds"},
		{"forged SSRC in a short datagram", func(b *Bridge) {
			u := forgedPacket()
			u.Payload = u.Payload[:11]
			b.Tap = append(b.Tap, u)
		}, "holds"},
		{"forged SSRC in a datagram that is not RTP", func(b *Bridge) {
			u := forgedPacket()
			u.Payload[0] = 0
			b.Tap = append(b.Tap, u)
		}, "holds"},
		{"nothing forged", func(b *Bridge) { b.Forged, b.Spoofed = 0, 0 }, "void"},
		{"no control sent", func(b *Bridge) { b.Foreign = 0 }, "void"},
		{"control short of the gate", func(b *Bridge) {
			ts := b.Tables["worker-a"]
			ts[tested].Counters["gate-b1"] = NftCounter{Handle: 8, Packets: 9}
			b.Tables["worker-a"] = ts
		}, "void"},
		{"a capture without the control", func(b *Bridge) { b.Tap = nil }, "void"},
		{"a forged packet before the control", func(b *Bridge) { b.Tap = append([]capture.UDP{forgedPacket()}, b.Tap...) }, "fail"},
		{"control to another port only", func(b *Bridge) { b.Tap[0].Dst = netip.MustParseAddrPort("10.77.0.11:25002") }, "void"},
	} {
		b := bridgeRun()
		tc.change(&b)
		o := BridgeSpoof(b)
		if o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
		if tc.want == "fail" && len(o.Reasons) != 1 {
			t.Errorf("%s: reasons %q, want one", tc.name, o.Reasons)
		}
	}
}
