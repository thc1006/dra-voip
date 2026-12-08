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

// Verdict is what a column of a negative check finds of one packet.
type Verdict string

const (
	Clear     Verdict = "clear"
	Uncertain Verdict = "uncertain"
	Violation Verdict = "violation"
)

// PacketVerdict is a column's verdict on one packet, captured At. Up is
// when the sender's capture point saw it on its way to the relay, zero if
// the column does not pair it.
type PacketVerdict struct {
	SSRC      uint32
	Seq       uint16
	Timestamp uint32
	At        time.Time
	Up        time.Time
	Verdict   Verdict
}

// Sight is the packets a capture point saw sent to Dst.
type Sight struct {
	Point string
	Dst   netip.AddrPort
}

// Arrival judges the arrival column of the packets recv saw, the relay's
// leg to the affected UA at its capture point, after the injection inj:
// a packet arriving after inj.To plus dDir breaks the rule, one by
// inj.From plus dDir does not, and one between is uncertain. dDir is the
// direction's own bound. Copies count from the first.
func Arrival(legs []rtp.Leg, recv Sight, inj Interval, dDir time.Duration) []PacketVerdict {
	s := firstSeen(legs, recv.Point, recv.Dst)
	var out []PacketVerdict
	for _, id := range s.order {
		p := s.first[id]
		v := Uncertain
		switch {
		case p.At.After(inj.To.Add(dDir)):
			v = Violation
		case !p.At.After(inj.From.Add(dDir)):
			v = Clear
		}
		out = append(out, PacketVerdict{SSRC: id.ssrc, Seq: id.seq, Timestamp: id.ts, At: p.At, Verdict: v})
	}
	return out
}

// Count returns the definite and uncertain verdicts of vs.
func Count(vs []PacketVerdict) Seen {
	var s Seen
	for _, v := range vs {
		switch v.Verdict {
		case Violation:
			s.Definite++
		case Uncertain:
			s.Uncertain++
		}
	}
	return s
}
