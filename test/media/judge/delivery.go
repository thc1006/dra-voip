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

import "github.com/thc1006/dra-voip/test/media/rtp"

// Delivery judges the delivery column of a port block. Each packet recv
// saw, the relay's leg to the affected UA, is paired by SSRC, sequence
// number and timestamp with the sender's packet up saw on its way to the
// relay; it passed the injection point after up saw it and before the
// earlier of recv and down, which sees the sender's packet past that
// point, if any (8.1). It leaked if up saw it after inj.To, whenever it
// arrived, and passed before the injection if recv or down saw it before
// inj.From. Otherwise, or unpaired, it is uncertain. The sender's packets
// that reached up and no further are its evidence of sending, not leaks,
// and are left out.
func Delivery(legs []rtp.Leg, up, down, recv Sight, inj Interval) []PacketVerdict {
	sent := firstSeen(legs, up.Point, up.Dst)
	past := firstSeen(legs, down.Point, down.Dst)
	s := firstSeen(legs, recv.Point, recv.Dst)
	var out []PacketVerdict
	for _, id := range s.order {
		p := s.first[id]
		v := PacketVerdict{SSRC: id.ssrc, Seq: id.seq, Timestamp: id.ts, At: p.At, Verdict: Uncertain}
		if u, ok := sent.first[id]; ok {
			v.Up = u.At
		}
		passed := p.At
		if d, ok := past.first[id]; ok && d.At.Before(passed) {
			passed = d.At
		}
		switch {
		case passed.Before(inj.From):
			v.Verdict = Clear
		case v.Up.After(inj.To):
			v.Verdict = Violation
		}
		out = append(out, v)
	}
	return out
}
