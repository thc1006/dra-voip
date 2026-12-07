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

package rtp

import (
	"encoding/binary"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
)

var (
	ua     = netip.MustParseAddrPort("10.77.10.21:4000")
	relayA = netip.MustParseAddrPort("10.77.10.11:20000")
	relayB = netip.MustParseAddrPort("10.77.10.11:20002")
	ub     = netip.MustParseAddrPort("10.77.10.22:4000")
)

// datagram returns packet i of a 20 ms stream with SSRC 0x1234 as captured
// on ifIndex, d after it was sent.
func datagram(src, dst netip.AddrPort, i, ifIndex int, d time.Duration) capture.UDP {
	b := make([]byte, 12, 15)
	b[0] = 0x80
	binary.BigEndian.PutUint16(b[2:], uint16(1+i))
	binary.BigEndian.PutUint32(b[4:], uint32(160*i))
	binary.BigEndian.PutUint32(b[8:], 0x1234)
	return capture.UDP{
		At:               t0.Add(time.Duration(i)*20*time.Millisecond + d),
		Src:              src,
		Dst:              dst,
		Payload:          append(b, byte(i>>16), byte(i>>8), byte(i)),
		IfIndex:          ifIndex,
		CaptureInterface: -1,
	}
}

// checkDuplicates counts duplicates at a receiver: at a sender they make
// Compare unestimable.
func checkDuplicates(t *testing.T, pkts []Packet, want int) {
	t.Helper()
	if r := ReceiverOnly(pkts, G0); r.Receiver.Duplicates != want {
		t.Errorf("%+v, want %d duplicates", r, want)
	}
}

// The relay forwards SSRC and sequence numbers unchanged, and the bridge
// capture sees both hops.
func TestGroupTwoHopsSameSSRC(t *testing.T) {
	var udps []capture.UDP
	for i := range 50 {
		udps = append(udps, datagram(ua, relayA, i, -1, 0), datagram(relayB, ub, i, -1, 5*time.Millisecond))
	}
	legs, notRTP := Group("bridge", udps)
	if notRTP != 0 || len(legs) != 2 {
		t.Fatalf("%d legs, %d not RTP; want 2, 0", len(legs), notRTP)
	}
	want := Key{CapturePoint: "bridge", IfIndex: -1, CaptureInterface: -1, Src: ua, Dst: relayA, SSRC: 0x1234}
	if legs[0].Key != want {
		t.Errorf("first leg %+v, want %+v", legs[0].Key, want)
	}
	for _, l := range legs {
		if len(l.Packets) != 50 {
			t.Errorf("leg %+v: %d packets, want 50", l.Key, len(l.Packets))
		}
		checkDuplicates(t, l.Packets, 0)
	}

	// Keyed by call, direction and SSRC, the two hops merge into duplicates.
	merged := append(slices.Clone(legs[0].Packets), legs[1].Packets...)
	slices.SortStableFunc(merged, func(a, b Packet) int { return a.At.Compare(b.At) })
	checkDuplicates(t, merged, 50)
}

// tcpdump -i any sees a bridged packet once on each veth.
func TestGroupSplitsInterfaces(t *testing.T) {
	both := func(if1, if2 int) []capture.UDP {
		var udps []capture.UDP
		for i := range 50 {
			udps = append(udps, datagram(ua, relayA, i, if1, 0), datagram(ua, relayA, i, if2, 0))
		}
		return udps
	}
	legs, _ := Group("any", both(3, 5))
	if len(legs) != 2 {
		t.Fatalf("%d legs, want 2", len(legs))
	}
	for _, l := range legs {
		if len(l.Packets) != 50 {
			t.Errorf("leg %+v: %d packets, want 50", l.Key, len(l.Packets))
		}
		checkDuplicates(t, l.Packets, 0)
	}

	// Twice on one interface is a real duplicate.
	legs, _ = Group("any", both(-1, -1))
	if len(legs) != 1 || len(legs[0].Packets) != 100 {
		t.Fatalf("%d legs, want 1 of 100 packets", len(legs))
	}
	checkDuplicates(t, legs[0].Packets, 50)
}

// Each packet keeps its own payload type, without the marker bit.
func TestGroupPayloadType(t *testing.T) {
	var udps []capture.UDP
	for i, b1 := range []byte{0, 8, 0x80 | 8} { // the last with the marker bit
		u := datagram(ua, relayA, i, -1, 0)
		u.Payload[1] = b1
		udps = append(udps, u)
	}
	legs, _ := Group("bridge", udps)
	if len(legs) != 1 {
		t.Fatalf("%d legs, want 1", len(legs))
	}
	var got []uint8
	for _, p := range legs[0].Packets {
		got = append(got, p.PayloadType)
	}
	if want := []uint8{0, 8, 8}; !slices.Equal(got, want) {
		t.Errorf("payload types %v, want %v", got, want)
	}
}

func TestGroupNotRTP(t *testing.T) {
	legs, notRTP := Group("bridge", []capture.UDP{
		{Src: ua, Dst: ub, Payload: []byte("INVITE sip:ua-b@10.77.10.22 SIP/2.0\r\n")},
		{Src: ua, Dst: ub, Payload: []byte{0x80, 0, 0, 1, 2}},
		// RTCP sender and receiver reports.
		{Src: ua, Dst: relayA, Payload: append([]byte{0x80, 200, 0, 6}, make([]byte, 24)...)},
		{Src: ua, Dst: relayA, Payload: append([]byte{0x81, 201, 0, 7}, make([]byte, 28)...)},
	})
	if notRTP != 4 || len(legs) != 0 {
		t.Errorf("%d legs, %d not RTP; want 0, 4", len(legs), notRTP)
	}
}
