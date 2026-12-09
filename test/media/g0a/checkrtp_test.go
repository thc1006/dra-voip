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
	"encoding/binary"
	"math"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/gopacket/gopacket/layers"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// rtpLegs are the RTP addresses of sipSteps.
var rtpLegs = Legs{Caller: netip.MustParseAddrPort("10.77.10.21:4000"), Callee: netip.MustParseAddrPort("10.77.10.22:4000"),
	RelayForCaller: netip.MustParseAddrPort("10.77.10.11:20002"), RelayForCallee: netip.MustParseAddrPort("10.77.10.11:20000")}

// rtpUDP is an RTP datagram with a 12-byte header and 160 bytes of payload.
func rtpUDP(src, dst netip.AddrPort, pt uint8, ssrc uint32, seq uint16) capture.UDP {
	b := make([]byte, 12+160)
	b[0], b[1] = 0x80, pt
	binary.BigEndian.PutUint16(b[2:], seq)
	binary.BigEndian.PutUint32(b[4:], uint32(seq)*160)
	binary.BigEndian.PutUint32(b[8:], ssrc)
	return capture.UDP{Src: src, Dst: dst, Payload: b, IfIndex: -1, CaptureInterface: -1}
}

// rtpFlow is 60 PCMU packets on each leg of rtpLegs, in the order ua-a to
// relay, relay to ua-a, ua-b to relay and relay to ua-b, then two RTCP
// datagrams.
func rtpFlow() []capture.UDP { return rtpFlowOf(rtpLegs, 0) }

// rtpFlowOf is rtpFlow for the call with legs l, its SSRCs counted from
// base+1.
func rtpFlowOf(l Legs, base uint32) []capture.UDP {
	var out []capture.UDP
	for i, leg := range [][2]netip.AddrPort{{l.Caller, l.RelayForCaller}, {l.RelayForCaller, l.Caller},
		{l.Callee, l.RelayForCallee}, {l.RelayForCallee, l.Callee}} {
		for seq := range 60 {
			out = append(out, rtpUDP(leg[0], leg[1], 0, base+uint32(i+1), uint16(seq)))
		}
	}
	rtcp := func(a, b netip.AddrPort) capture.UDP {
		next := func(p netip.AddrPort) netip.AddrPort { return netip.AddrPortFrom(p.Addr(), p.Port()+1) }
		return capture.UDP{Src: next(a), Dst: next(b), Payload: []byte{0x80, 200, 0, 1, 0, 0, 0, 1}, IfIndex: -1, CaptureInterface: -1}
	}
	return append(out, rtcp(l.Caller, l.RelayForCaller), rtcp(l.RelayForCallee, l.Callee))
}

var ethernet = capture.Stats{LinkType: layers.LinkTypeEthernet.String()}

func checkRTP(udps []capture.UDP, st capture.Stats, legs Legs) map[string]error {
	return failed(CheckRTP(udps, st, topology.G0a(), m01, legs))
}

func TestCheckRTPGood(t *testing.T) {
	checks := CheckRTP(rtpFlow(), ethernet, topology.G0a(), m01, rtpLegs)
	if f := failed(checks); len(checks) != 7 || len(f) > 0 {
		t.Errorf("%d checks, want 7; failed: %v", len(checks), f)
	}
}

func TestCheckRTPMissingLeg(t *testing.T) {
	udps := slices.DeleteFunc(rtpFlow(), func(u capture.UDP) bool { return u.Src == rtpLegs.Callee })
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp ua-b to relay-1", "10.77.10.22:4000", "10.77.10.11:20000")
	// Fewer than 50 packets.
	udps = slices.Delete(rtpFlow(), 120, 131)
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp ua-b to relay-1", "49 distinct packets")
}

func TestCheckRTPCopies(t *testing.T) {
	// ua-b's leg holds 30 packets, each captured twice.
	udps := slices.DeleteFunc(rtpFlow(), func(u capture.UDP) bool { return u.Src == rtpLegs.Callee })
	for seq := range 30 {
		u := rtpUDP(rtpLegs.Callee, rtpLegs.RelayForCallee, 0, 3, uint16(seq))
		udps = append(udps, u, u)
	}
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp ua-b to relay-1", "30 distinct packets", "want at least 50")

	checks := CheckRTP(rtpFlow(), ethernet, topology.G0a(), m01, rtpLegs)
	i := slices.IndexFunc(checks, func(c Check) bool { return c.Name == "rtp ua-a to relay-1" })
	if d, want := checks[i].Detail, "60 packets, 60 distinct, timestamps span 9440 (1.18 s), SSRC 0x1"; d != want {
		t.Errorf("detail %q, want %q", d, want)
	}
	// The same leg with timestamps that wrap, its first two packets
	// swapped: the span is the same.
	udps = rtpFlow()
	for i := range 60 {
		binary.BigEndian.PutUint32(udps[i].Payload[4:], 0xffffffff-800+uint32(i)*160)
	}
	udps[0], udps[1] = udps[1], udps[0]
	checks = CheckRTP(udps, ethernet, topology.G0a(), m01, rtpLegs)
	if d := checks[i].Detail; !strings.Contains(d, "span 9440 (1.18 s)") {
		t.Errorf("detail %q, want a span of 9440", d)
	}
}

func TestCheckRTPMediaTime(t *testing.T) {
	// One timestamp on every packet of ua-a's leg: no media time.
	udps := rtpFlow()
	for i := range 60 {
		binary.BigEndian.PutUint32(udps[i].Payload[4:], 1234)
	}
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp ua-a to relay-1", "span 0", "want at least 7840")
	// Header-only packets on ua-a's leg.
	udps = rtpFlow()
	for i := range 60 {
		udps[i].Payload = udps[i].Payload[:12]
	}
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp ua-a to relay-1", "60 packets", "no payload")
}

func TestSlots(t *testing.T) {
	// 2^31 samples apart, more than an int32 difference holds.
	if n := slots([]int32{0, math.MinInt32}); n != 2 {
		t.Errorf("slots across 2^31 = %d, want 2", n)
	}
}

func TestCheckRTPTimestamps(t *testing.T) {
	// 59 packets on one timestamp and one 7840 later span enough but fill
	// only two 20 ms slots.
	udps := rtpFlow()
	for i := range 60 {
		binary.BigEndian.PutUint32(udps[i].Payload[4:], 1234)
	}
	binary.BigEndian.PutUint32(udps[59].Payload[4:], 1234+7840)
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp ua-a to relay-1", "2 slots of 20 ms", "want at least 50")

	// 59 timestamps a sample apart and one 7840 after the first: as many
	// timestamps, still two 20 ms slots.
	udps = rtpFlow()
	for i := range 59 {
		binary.BigEndian.PutUint32(udps[i].Payload[4:], 1234+uint32(i))
	}
	binary.BigEndian.PutUint32(udps[59].Payload[4:], 1234+7840)
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp ua-a to relay-1", "2 slots of 20 ms")

	// ua-a's leg cut to its first 50 packets spans 49*160 = 7840 and
	// passes; one sample less fails.
	udps = slices.Delete(rtpFlow(), 50, 60)
	if f := checkRTP(udps, ethernet, rtpLegs); len(f) > 0 {
		t.Errorf("span 7840: failed %v", f)
	}
	binary.BigEndian.PutUint32(udps[49].Payload[4:], 7839)
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp ua-a to relay-1", "span 7839")

	// The same 50 packets captured in reverse order fill the same slots.
	udps = slices.Delete(rtpFlow(), 50, 60)
	slices.Reverse(udps[:50])
	if f := checkRTP(udps, ethernet, rtpLegs); len(f) > 0 {
		t.Errorf("reversed: failed %v", f)
	}

	// The same 50 packets with the second 159 after the first: 49 slots.
	udps = slices.Delete(rtpFlow(), 50, 60)
	binary.BigEndian.PutUint32(udps[1].Payload[4:], 159)
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp ua-a to relay-1", "49 slots of 20 ms")
}

func TestCheckRTPNoLegs(t *testing.T) {
	f := checkRTP(rtpFlow(), ethernet, Legs{})
	for _, n := range []string{"rtp ua-a to relay-1", "rtp relay-1 to ua-a", "rtp ua-b to relay-1", "rtp relay-1 to ua-b"} {
		if err := f[n]; err == nil || !strings.Contains(err.Error(), "SDP") {
			t.Errorf("%s: %v, want it failed for want of addresses from the SDP", n, err)
		}
	}
}

func TestCheckRTPPayloadType(t *testing.T) {
	udps := rtpFlow()
	udps[70] = rtpUDP(rtpLegs.RelayForCaller, rtpLegs.Caller, 8, 2, 10)
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp relay-1 to ua-a", "payload type 8")
}

func TestCheckRTPDirect(t *testing.T) {
	udps := rtpFlow()
	for seq := range 10 {
		udps = append(udps, rtpUDP(rtpLegs.Caller, rtpLegs.Callee, 0, 9, uint16(seq)))
	}
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp no direct path", "10")
	udps = append(rtpFlow(), rtpUDP(rtpLegs.Callee, rtpLegs.Caller, 0, 9, 1))
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp no direct path", "1 datagrams")
}

func TestCheckRTPTwoSSRC(t *testing.T) {
	udps := rtpFlow()
	udps[200] = rtpUDP(rtpLegs.RelayForCallee, rtpLegs.Callee, 0, 7, 20)
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp relay-1 to ua-b", "2 SSRCs")
}

func TestCheckRTPLinkType(t *testing.T) {
	st := capture.Stats{LinkType: layers.LinkTypeLinuxSLL2.String()}
	wantFailed(t, checkRTP(rtpFlow(), st, rtpLegs), "rtp link type", st.LinkType)
}

func TestCheckRTPOtherRelay(t *testing.T) {
	relay2 := netip.MustParseAddrPort("10.77.10.12:20000")
	udps := append(rtpFlow(), rtpUDP(rtpLegs.Caller, relay2, 0, 1, 1))
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp no other relay", "relay-2")
	udps = append(rtpFlow(), rtpUDP(relay2, rtpLegs.Callee, 0, 1, 1))
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp no other relay", "relay-2")
	udps = append(rtpFlow(), rtpUDP(rtpLegs.Caller, netip.MustParseAddrPort("10.77.10.12:20255"), 0, 1, 1))
	wantFailed(t, checkRTP(udps, ethernet, rtpLegs), "rtp no other relay", "relay-2")
}

func TestCheckRTPTwoCalls(t *testing.T) {
	// ua-c calls ua-d through relay-2 while ua-a calls ua-b through relay-1.
	cd := Call{"ua-c", "ua-d", m01.Duration}
	legsCD := Legs{Caller: netip.MustParseAddrPort("10.77.10.23:4000"), Callee: netip.MustParseAddrPort("10.77.10.24:4000"),
		RelayForCaller: netip.MustParseAddrPort("10.77.10.12:20002"), RelayForCallee: netip.MustParseAddrPort("10.77.10.12:20000")}
	both := slices.Concat(rtpFlow(), rtpFlowOf(legsCD, 10))
	check := func(udps []capture.UDP, c Call, legs Legs) map[string]error {
		return failed(CheckRTP(udps, ethernet, topology.G0a(), c, legs))
	}
	if f, g := check(both, m01, rtpLegs), check(both, cd, legsCD); len(f)+len(g) > 0 {
		t.Errorf("two good calls: ua-a's failed %v, ua-c's failed %v", f, g)
	}
	// Some of ua-a's call goes to relay-2: from ua-a's RTP port, from
	// another of its ports, or from its relay-1 address. Only ua-a's call
	// fails.
	relay2 := netip.MustParseAddrPort("10.77.10.12:20004")
	for _, src := range []netip.AddrPort{rtpLegs.Caller, netip.MustParseAddrPort("10.77.10.21:4001"), rtpLegs.RelayForCaller} {
		bad := append(slices.Clone(both), rtpUDP(src, relay2, 0, 1, 1))
		wantFailed(t, check(bad, m01, rtpLegs), "rtp no other relay", "relay-2")
		if g := check(bad, cd, legsCD); len(g) > 0 {
			t.Errorf("ua-c's call failed for ua-a's from %s: %v", src, g)
		}
	}
	// ua-a's media leaves relay-1 for relay-2 from a port not in the SDP,
	// and comes back: no UA or SDP address, but ua-a's SSRC.
	r1, r2 := netip.MustParseAddrPort("10.77.10.11:20010"), netip.MustParseAddrPort("10.77.10.12:20004")
	bad := append(slices.Clone(both), rtpUDP(r1, r2, 0, 1, 1), rtpUDP(r2, r1, 0, 1, 1))
	wantFailed(t, check(bad, m01, rtpLegs), "rtp no other relay", "relay-2")
	if g := check(bad, cd, legsCD); len(g) > 0 {
		t.Errorf("ua-c's call failed for ua-a's relay-to-relay media: %v", g)
	}
	// ua-c and ua-d talk directly: only their call fails.
	bad = append(slices.Clone(both), rtpUDP(legsCD.Caller, legsCD.Callee, 0, 9, 1))
	wantFailed(t, check(bad, cd, legsCD), "rtp no direct path", "10.77.10.23")
	if f := check(bad, m01, rtpLegs); len(f) > 0 {
		t.Errorf("ua-a's call failed for ua-c's: %v", f)
	}
}

func TestCheckRTPNotRelay(t *testing.T) {
	// The offer reached ua-b unrewritten, and the UAs talk directly.
	legs := rtpLegs
	legs.RelayForCallee = legs.Caller
	var udps []capture.UDP
	for seq := range 60 {
		udps = append(udps, rtpUDP(legs.Callee, legs.Caller, 0, 3, uint16(seq)), rtpUDP(legs.Caller, legs.Callee, 0, 4, uint16(seq)))
	}
	f := checkRTP(append(rtpFlow()[:120], udps...), ethernet, legs)
	for _, n := range []string{"rtp ua-b to relay-1", "rtp relay-1 to ua-b"} {
		if err := f[n]; err == nil || !strings.Contains(err.Error(), "10.77.10.21:4000") {
			t.Errorf("%s: %v, want it failed for an address off relay-1", n, err)
		}
	}
}
