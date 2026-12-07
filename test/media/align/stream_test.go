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

package align_test

import (
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

var (
	t0      = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	relayB  = netip.MustParseAddrPort("10.77.10.11:20170")
	uaB     = netip.MustParseAddrPort("10.77.10.22:4000")
	relayD  = netip.MustParseAddrPort("10.77.10.11:20200")
	uaD     = netip.MustParseAddrPort("10.77.10.24:4000")
	injectr = netip.MustParseAddrPort("10.77.10.30:9")
)

// leg returns n PCMU packets of 160 bytes from src to dst with ssrc, the
// first at at, 20 ms apart.
func leg(src, dst netip.AddrPort, ssrc uint32, at time.Time, n int) rtp.Leg {
	l := rtp.Leg{Key: rtp.Key{CapturePoint: "bridge", Src: src, Dst: dst, SSRC: ssrc}}
	for i := range n {
		p := make([]byte, 160)
		for j := range p {
			p[j] = byte(i + j)
		}
		l.Packets = append(l.Packets, rtp.Packet{At: at.Add(time.Duration(i) * 20 * time.Millisecond), Seq: uint16(100 + i), Timestamp: uint32(1000 + 160*i), Payload: p})
	}
	return l
}

func TestStreamPeerSSRC(t *testing.T) {
	// pjsua takes the SSRC of the first packet it receives on the 5-tuple.
	seven := leg(relayB, uaB, 7, t0, 3)
	nine := leg(relayB, uaB, 9, t0.Add(time.Millisecond), 1)
	s, rest := align.PeerStream([]rtp.Leg{nine, seven}, relayB, uaB)
	if s.Key.SSRC != 7 || len(s.Pkts) != 3 {
		t.Errorf("stream = SSRC %d with %d packets, want SSRC 7 with 3", s.Key.SSRC, len(s.Pkts))
	}
	if len(rest) != 1 || rest[0].Key.SSRC != 9 {
		t.Errorf("rest = %+v, want the SSRC 9 leg", rest)
	}
}

func TestStreamOtherCall(t *testing.T) {
	ours := leg(relayB, uaB, 7, t0, 2)
	// The relay's other call, and the reverse direction of this one.
	other := leg(relayD, uaD, 7, t0.Add(-time.Second), 2)
	reverse := leg(uaB, relayB, 5, t0.Add(-time.Second), 2)
	// Another source to this UA goes to the packet checks only.
	inj := leg(injectr, uaB, 7, t0.Add(-time.Second), 1)
	s, rest := align.PeerStream([]rtp.Leg{other, reverse, inj, ours}, relayB, uaB)
	if s.Key != ours.Key || len(s.Pkts) != 2 {
		t.Errorf("stream = %+v, want %+v", s.Key, ours.Key)
	}
	if len(rest) != 1 || rest[0].Key != inj.Key {
		t.Errorf("rest = %+v, want only the injector's leg", rest)
	}

	none, rest := align.PeerStream([]rtp.Leg{other, reverse}, relayB, uaB)
	if len(none.Pkts) != 0 || none.Key.Src != relayB || none.Key.Dst != uaB || len(rest) != 0 {
		t.Errorf("no packets: stream %+v, rest %+v", none, rest)
	}
}

func TestStreamDecode(t *testing.T) {
	l := leg(relayB, uaB, 7, t0, 3)
	l.Packets[1].PayloadType = 120
	s := align.FromLeg(l)
	if s.Key != l.Key || s.Other != 1 || len(s.Pkts) != 2 {
		t.Fatalf("stream = %+v, want 2 PCMU packets and 1 other", s)
	}
	for i, j := range []int{0, 2} {
		p, q := s.Pkts[i], l.Packets[j]
		if !p.At.Equal(q.At) || p.Seq != q.Seq || p.TS != q.Timestamp || !slices.Equal(p.Payload, q.Payload) {
			t.Errorf("packet %d = %+v, want %+v", i, p, q)
		}
		if want := g711.Decode(nil, q.Payload); !slices.Equal(p.Samples, want) {
			t.Errorf("packet %d samples differ from the table decoding", i)
		}
	}
}
