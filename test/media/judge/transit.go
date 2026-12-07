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

package judge

import (
	"net/netip"
	"time"

	"github.com/thc1006/dra-voip/test/media/rtp"
)

// DirKey is the oracle's key of a direction's transit bound.
func DirKey(sender, relay, receiver string) string {
	return sender + "/" + relay + "/" + receiver
}

// Transit is how long a direction's packets took from the sender's
// capture point to the receiver's.
type Transit struct {
	Key string
	// Times are the receiver's capture time minus the sender's, per packet
	// seen at both, in the sender's order.
	Times []time.Duration
	Max   time.Duration
	// SentOnly and ReceivedOnly count packets seen at one end only.
	SentOnly, ReceivedOnly int
}

// packetID tells a packet apart; the timestamp separates sequence
// numbers that wrapped.
type packetID struct {
	ssrc uint32
	seq  uint16
	ts   uint32
}

// DirTransit pairs the packets sent to up, the relay's address for the
// sender, as capture point from saw them, with those sent to down, the
// receiver's address, as capture point to saw them, by SSRC and sequence
// number. Copies count from the first at each point.
func DirTransit(key string, legs []rtp.Leg, from string, up netip.AddrPort, to string, down netip.AddrPort) Transit {
	sent := firstSeen(legs, from, up)
	received := firstSeen(legs, to, down)
	tr := Transit{Key: key, ReceivedOnly: len(received.first)}
	for _, id := range sent.order {
		r, ok := received.first[id]
		if !ok {
			tr.SentOnly++
			continue
		}
		d := r.At.Sub(sent.first[id].At)
		tr.Times = append(tr.Times, d)
		tr.ReceivedOnly--
		if len(tr.Times) == 1 || d > tr.Max {
			tr.Max = d
		}
	}
	return tr
}

type seen struct {
	first map[packetID]rtp.Packet
	order []packetID
}

// firstSeen returns the first copy that point captured of each packet to
// dst.
func firstSeen(legs []rtp.Leg, point string, dst netip.AddrPort) seen {
	s := seen{first: map[packetID]rtp.Packet{}}
	for _, l := range legs {
		if l.Key.CapturePoint != point || l.Key.Dst != dst {
			continue
		}
		for _, p := range l.Packets {
			id := packetID{l.Key.SSRC, p.Seq, p.Timestamp}
			first, ok := s.first[id]
			if !ok {
				s.order = append(s.order, id)
				s.first[id] = p
			} else if p.At.Before(first.At) {
				s.first[id] = p
			}
		}
	}
	return s
}
