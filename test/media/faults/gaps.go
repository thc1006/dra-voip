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
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Gap is the longest time, from From to To, between two of the Packets
// datagrams of Kind, "all", "rtp" or "rtcp", that Src sent to a relay's
// media ports, the first at First and the last at Last.
type Gap struct {
	Src     netip.Addr `json:"src"`
	Kind    string     `json:"kind"`
	Packets int        `json:"packets"`
	From    time.Time  `json:"from"`
	To      time.Time  `json:"to"`
	First   time.Time  `json:"first"`
	Last    time.Time  `json:"last"`
}

// Longest is g's length, zero for a single datagram.
func (g Gap) Longest() time.Duration { return g.To.Sub(g.From) }

// SendGaps returns, in the order of their first datagram, the gaps of
// each address that sent RTP or RTCP to relay's media ports in media, a
// capture in time order: of all its datagrams, and of each kind.
func SendGaps(media []capture.UDP, relay topology.Relay) []Gap {
	type key struct {
		src  netip.Addr
		kind string
	}
	at := map[key]int{}
	last := map[key]time.Time{}
	var gaps []Gap
	for _, u := range media {
		kind := mediaKind(u.Payload)
		if kind == "" || !relay.InMedia(u.Dst) {
			continue
		}
		for _, k := range []key{{u.Src.Addr(), "all"}, {u.Src.Addr(), kind}} {
			i, ok := at[k]
			if !ok {
				i, at[k] = len(gaps), len(gaps)
				gaps = append(gaps, Gap{Src: k.src, Kind: k.kind, From: u.At, To: u.At, First: u.At})
			}
			g := &gaps[i]
			g.Packets, g.Last = g.Packets+1, u.At
			if ok && u.At.Sub(last[k]) > g.Longest() {
				g.From, g.To = last[k], u.At
			}
			last[k] = u.At
		}
	}
	return gaps
}

// mediaKind tells RTCP from RTP by the second byte (RFC 5761 section 4);
// "" is neither.
func mediaKind(b []byte) string {
	switch {
	case len(b) < 8 || b[0]>>6 != 2:
		return ""
	case b[1] >= 192 && b[1] <= 223:
		return "rtcp"
	}
	return "rtp"
}
