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

// Package align places the received RTP of a G0 call in the recording:
// the time markers, then every packet, and checks the recording against
// the log.
package align

import (
	"net/netip"
	"time"

	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// Pkt is one PCMU packet as a capture point saw it.
type Pkt struct {
	At      time.Time
	Seq     uint16
	TS      uint32
	Payload []byte
	// Samples is Payload decoded with pjmedia's mu-law table.
	Samples []int16
}

// Stream is the PCMU packets of one leg, in capture order.
type Stream struct {
	Key  rtp.Key
	Pkts []Pkt
	// Other counts the leg's packets of other payload types, such as
	// telephone events.
	Other int
}

// pcmu is the static payload type of PCMU (RFC 3551).
const pcmu = 0

// FromLeg decodes the PCMU packets of l.
func FromLeg(l rtp.Leg) Stream {
	s := Stream{Key: l.Key}
	for _, p := range l.Packets {
		if p.PayloadType != pcmu {
			s.Other++
			continue
		}
		s.Pkts = append(s.Pkts, Pkt{At: p.At, Seq: p.Seq, TS: p.Timestamp, Payload: p.Payload, Samples: g711.Decode(nil, p.Payload)})
	}
	return s
}

// PeerStream returns the direction from src to dst that pjsua at dst
// plays: the SDP's 5-tuple, and on it the SSRC of the first packet
// received. pjsua 2.18 plays what comes from the SDP's address whatever
// its SSRC: pjmedia_rtp_session_update2 only flags another SSRC as
// badssrc, and the stream drops only bad packets. So the SDP's a=ssrc
// does not pick the stream; for a relay that echoes the caller's packets
// with their SSRC it would pick none. The other legs to dst, from another
// SSRC or source, are returned for the packet checks; they take no part in
// timing. Without a packet the stream is empty.
func PeerStream(legs []rtp.Leg, src, dst netip.AddrPort) (Stream, []rtp.Leg) {
	first := -1
	for i, l := range legs {
		if l.Key.Src != src || l.Key.Dst != dst || len(l.Packets) == 0 {
			continue
		}
		if first < 0 || l.Packets[0].At.Before(legs[first].Packets[0].At) {
			first = i
		}
	}
	var rest []rtp.Leg
	for i, l := range legs {
		if i != first && l.Key.Dst == dst {
			rest = append(rest, l)
		}
	}
	if first < 0 {
		return Stream{Key: rtp.Key{Src: src, Dst: dst}}, rest
	}
	return FromLeg(legs[first]), rest
}

// maxMisorder is how far behind its origin a frame is put back into
// pjmedia's jitter buffer, as a restart or a reset: 100 frames (jbuf.c
// L486, L514 to L537).
const maxMisorder = 100 * frameSamples

// SteppedBack returns the first packet of s captured after packets whose
// content ends maxMisorder samples or more after its own, by RTP
// timestamp. Without one, no frame is that far behind the buffer's origin,
// which is at most the highest frame put plus one, so none is put back.
func SteppedBack(s Stream) (Pkt, bool) {
	end := int64(-1 << 62)
	for _, p := range s.Pkts {
		c := int64(int32(p.TS - s.Pkts[0].TS))
		if end-c >= maxMisorder {
			return p, true
		}
		end = max(end, c+int64(len(p.Samples)))
	}
	return Pkt{}, false
}
