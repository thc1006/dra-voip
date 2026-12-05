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
	"net/netip"

	"github.com/thc1006/dra-voip/test/media/capture"
)

// Key identifies one leg at one capture point. IfIndex and
// CaptureInterface split a capture of several interfaces, where a bridged
// packet appears once per interface.
type Key struct {
	CapturePoint              string
	IfIndex, CaptureInterface int
	Src, Dst                  netip.AddrPort
	SSRC                      uint32
}

// Leg is the RTP packets of one key, in capture order.
type Leg struct {
	Key     Key
	Packets []Packet
}

// Group sorts the RTP datagrams of one capture into legs, ordered by their
// first packet, and counts the datagrams that are not RTP, RTCP among them.
// Packets are not deduplicated: a packet seen twice on one interface is a
// duplicate.
func Group(capturePoint string, udps []capture.UDP) (legs []Leg, notRTP int) {
	index := map[Key]int{}
	for _, u := range udps {
		h, payload, err := Parse(u.Payload)
		if err != nil {
			notRTP++
			continue
		}
		k := Key{
			CapturePoint:     capturePoint,
			IfIndex:          u.IfIndex,
			CaptureInterface: u.CaptureInterface,
			Src:              u.Src,
			Dst:              u.Dst,
			SSRC:             h.SSRC,
		}
		i, ok := index[k]
		if !ok {
			i = len(legs)
			index[k] = i
			legs = append(legs, Leg{Key: k})
		}
		legs[i].Packets = append(legs[i].Packets, Packet{At: u.At, PayloadType: h.PayloadType, Seq: h.Seq, Timestamp: h.Timestamp, Payload: payload})
	}
	return legs, notRTP
}
