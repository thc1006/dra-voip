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

package judge_test

import (
	"encoding/binary"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// rtcpPacket returns one RTCP packet: version 2, count rc, type pt, and
// body padded to whole 32-bit words.
func rtcpPacket(rc, pt byte, body []byte) []byte {
	for len(body)%4 != 0 {
		body = append(body, 0)
	}
	b := []byte{0x80 | rc, pt, 0, 0}
	binary.BigEndian.PutUint16(b[2:], uint16(len(body)/4))
	return append(b, body...)
}

func be32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }

// receiverReport is pjsua's RR at stream creation: one report block for
// SSRC 0 (RC=1), then SDES with a 16 hex digit CNAME.
func receiverReport(ssrc uint32) []byte {
	block := append(be32(0), make([]byte, 20)...)
	sdes := append(be32(ssrc), append([]byte{1, 16}, "0123456789abcdef"...)...)
	return append(rtcpPacket(1, 201, append(be32(ssrc), block...)), rtcpPacket(1, 202, append(sdes, 0))...)
}

// senderReport is an SR without report blocks, then SDES; withBye adds a
// BYE.
func senderReport(ssrc uint32, withBye bool) []byte {
	b := rtcpPacket(0, 200, append(be32(ssrc), make([]byte, 20)...))
	b = append(b, rtcpPacket(1, 202, append(be32(ssrc), 1, 16, '0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'a', 'b', 'c', 'd', 'e', 'f', 0))...)
	if withBye {
		b = append(b, rtcpPacket(1, 203, be32(ssrc))...)
	}
	return b
}

// caller's RTP to the relay, SSRC 7, from 1.03 s.
var callerRTP = rtp.Leg{Key: rtp.Key{CapturePoint: "bridge", Src: aRTP, Dst: relayA, SSRC: 7},
	Packets: []rtp.Packet{{At: msAt(1030)}, {At: msAt(1050)}}}

func seen(udps []capture.UDP, legs ...rtp.Leg) judge.Judgment {
	return judge.RTCPSeen(dir, callLegs, udps, legs, "bridge")
}

// TestRTCPPjsuaNormal holds pjsua's own RTCP: two identical RRs with SDES
// 30 ms before its first RTP, an SR every few seconds, and two closing
// compounds with BYE.
func TestRTCPPjsuaNormal(t *testing.T) {
	udps := []capture.UDP{
		datagram(1000, "10.77.10.21:4001", "10.77.10.11:20145", receiverReport(7)),
		datagram(1000, "10.77.10.21:4001", "10.77.10.11:20145", receiverReport(7)),
		datagram(1250, "10.77.10.21:4001", "10.77.10.11:20145", senderReport(7, false)),
		datagram(9250, "10.77.10.21:4001", "10.77.10.11:20145", senderReport(7, false)),
		datagram(20000, "10.77.10.21:4001", "10.77.10.11:20145", senderReport(7, true)),
		datagram(20000, "10.77.10.21:4001", "10.77.10.11:20145", senderReport(7, true)),
		datagram(1100, "10.77.10.11:20145", "10.77.10.21:4001", receiverReport(9)),
	}
	if j := seen(udps, callerRTP); j.Kind != judge.RTCP || j.Result != judge.Holds {
		t.Errorf("%s %s %q, want rtcp holds", j.Kind, j.Result, j.Reasons)
	}
	if j := seen(nil); j.Result != judge.Holds {
		t.Errorf("no RTCP: %s %q, want holds", j.Result, j.Reasons)
	}
}

func TestRTCPSeenViolations(t *testing.T) {
	good := senderReport(7, false)
	padded := slices.Clone(good)
	padded[len(good)-28] |= 0x20 // the SDES, which is last
	for _, tc := range []struct {
		name    string
		u       capture.UDP
		wantKey string
	}{
		{"padding on the last packet", datagram(2000, "10.77.10.21:4001", "10.77.10.11:20145", padded), ""},
		{"to a port not negotiated", datagram(2000, "10.77.10.11:20171", "10.77.10.22:4005", rtcpPacket(0, 201, be32(5))), "content/rtcp-endpoint"},
		{"from a port not negotiated", datagram(2000, "10.77.10.21:4009", "10.77.10.11:20145", good), "content/rtcp-endpoint"},
		{"muxed on RTP", datagram(2000, "10.77.10.21:4000", "10.77.10.11:20144", good), "content/rtcp-mux"},
		{"SDES first", datagram(2000, "10.77.10.21:4001", "10.77.10.11:20145", good[28:]), "content/rtcp-header"},
		{"padding on the first packet", datagram(2000, "10.77.10.21:4001", "10.77.10.11:20145", append([]byte{good[0] | 0x20}, good[1:]...)), "content/rtcp-header"},
		{"a second packet of version 1", datagram(2000, "10.77.10.21:4001", "10.77.10.11:20145", append(slices.Clone(good[:28]), append([]byte{0x41}, good[29:]...)...)), "content/rtcp-header"},
		{"lengths short of the payload", datagram(2000, "10.77.10.21:4001", "10.77.10.11:20145", append(slices.Clone(good), 0, 0, 0, 0)), "content/rtcp-header"},
		{"lengths past the payload", datagram(2000, "10.77.10.21:4001", "10.77.10.11:20145", good[:len(good)-4]), "content/rtcp-header"},
		{"another SSRC", datagram(2000, "10.77.10.21:4001", "10.77.10.11:20145", senderReport(8, false)), "content/rtcp-ssrc"},
		{"shorter than 8 bytes", datagram(2000, "10.77.10.21:4001", "10.77.10.11:20145", rtcpPacket(0, 201, nil)), "content/rtcp-header"},
	} {
		j := seen([]capture.UDP{tc.u}, callerRTP)
		var got []string
		for _, r := range j.Reasons {
			got = append(got, string(judge.KeyOf(r)))
		}
		want, wantRes := []string(nil), judge.Holds
		if tc.wantKey != "" {
			want, wantRes = []string{tc.wantKey}, judge.Fail
		}
		if j.Result != wantRes || !slices.Equal(got, want) {
			t.Errorf("%s: %s %q, want %s %q", tc.name, j.Result, j.Reasons, wantRes, want)
		}
	}
}

// TestRTCPSeenSeveral reports each rule a datagram breaks.
func TestRTCPSeenSeveral(t *testing.T) {
	j := seen([]capture.UDP{datagram(2000, "10.77.10.21:4009", "10.77.10.11:20145", rtcpPacket(0, 202, be32(7)))}, callerRTP)
	var got []judge.Key
	for _, r := range j.Reasons {
		got = append(got, judge.KeyOf(r))
	}
	if want := []judge.Key{judge.ContentRTCPEndpoint, judge.ContentRTCPHeader}; j.Result != judge.Fail || !slices.Equal(got, want) {
		t.Errorf("%s %q, want fail on %q", j.Result, j.Reasons, want)
	}
}

// TestRTCPSeenEvidenceSpan gives a failure the span of the datagrams
// that broke a rule, which run.json needs for a failure.
func TestRTCPSeenEvidenceSpan(t *testing.T) {
	j := seen([]capture.UDP{
		datagram(1250, "10.77.10.21:4001", "10.77.10.11:20145", senderReport(7, false)),
		datagram(2000, "10.77.10.21:4000", "10.77.10.11:20144", senderReport(7, false)),
		datagram(3500, "10.77.10.21:4009", "10.77.10.11:20145", senderReport(7, false)),
		datagram(5000, "10.77.10.21:4001", "10.77.10.11:20145", senderReport(7, false)),
	}, callerRTP)
	if j.Result != judge.Fail || !j.EvidenceFrom.Equal(msAt(2000)) || !j.EvidenceTo.Equal(msAt(3500)) {
		t.Errorf("%s from %v to %v, want fail from %v to %v", j.Result, j.EvidenceFrom, j.EvidenceTo, msAt(2000), msAt(3500))
	}
}

// TestRTCPSSRCPerPoint compares an SSRC with the RTP at the same capture
// point only: ua-a's RTP has SSRC 7 at the bridge and 8 at vm-ua-a.
func TestRTCPSSRCPerPoint(t *testing.T) {
	vmRTP := callerRTP
	vmRTP.Key.CapturePoint, vmRTP.Key.SSRC = "vm-ua-a", 8
	u := []capture.UDP{datagram(2000, "10.77.10.21:4001", "10.77.10.11:20145", senderReport(8, false))}
	bridge := judge.RTCPSeen(dir, callLegs, u, []rtp.Leg{callerRTP, vmRTP}, "bridge")
	vm := judge.RTCPSeen(dir, callLegs, u, []rtp.Leg{callerRTP, vmRTP}, "vm-ua-a")
	if bridge.Result != judge.Fail || vm.Result != judge.Holds {
		t.Errorf("SSRC 8 at the bridge %s %q, at vm-ua-a %s %q, want fail, then holds", bridge.Result, bridge.Reasons, vm.Result, vm.Reasons)
	}
}

// TestRTCPRelayStopped holds when the relay's RTCP and RTP to ua-b stop
// at 8 s, as when the relay is stopped, and ua-b's RTCP goes on.
func TestRTCPRelayStopped(t *testing.T) {
	toB := rtp.Leg{Key: rtp.Key{CapturePoint: "bridge", Src: relayB, Dst: bRTP, SSRC: 7},
		Packets: []rtp.Packet{{At: msAt(1040)}, {At: msAt(7990)}}}
	udps := append(fourLegs(), datagram(6001, "10.77.10.11:20171", "10.77.10.22:4001", senderReport(7, false)))
	for _, ms := range []int{6002, 11002, 16002} {
		udps = append(udps, datagram(ms, "10.77.10.22:4001", "10.77.10.11:20171", senderReport(9, false)))
	}
	if j := seen(udps, callerRTP, toB); j.Result != judge.Holds {
		t.Errorf("%s %q, want holds", j.Result, j.Reasons)
	}
}

// TestRTCPNoRTPOnLeg does not compare SSRCs on a leg with no RTP at the
// capture point, but still checks the endpoints.
func TestRTCPNoRTPOnLeg(t *testing.T) {
	if j := seen([]capture.UDP{datagram(2000, "10.77.10.21:4001", "10.77.10.11:20145", senderReport(8, false))}); j.Result != judge.Holds {
		t.Errorf("no RTP: %s %q, want holds", j.Result, j.Reasons)
	}
	j := seen([]capture.UDP{datagram(2000, "10.77.10.21:4001", "10.77.10.11:20171", senderReport(8, false))})
	if j.Result != judge.Fail || len(j.Reasons) != 1 || judge.KeyOf(j.Reasons[0]) != judge.ContentRTCPEndpoint {
		t.Errorf("wrong endpoint: %s %q, want one rtcp-endpoint fail", j.Result, j.Reasons)
	}
}
