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
	"fmt"
	"time"
)

// Column is one column of a negative check: its packet verdicts and the
// capture points it needs.
type Column struct {
	Verdicts []PacketVerdict
	Points   []Point
	Void     string // why the column cannot be judged, if so
}

// judge judges c as NotSeen does, or as void when c.Void says why.
func (c Column) judge(k Kind, d Direction) []Judgment {
	if c.Void != "" {
		return []Judgment{{Direction: d, Kind: k, Result: Void, Reasons: []string{c.Void}}}
	}
	return NotSeen(k, d, Count(c.Verdicts), c.Points)
}

// NegativeNetwork judges the network side of an injection on direction d:
// the arrival column, and for a port block the delivery column; a relay
// stop has none and passes nil. Each column is judged on its own, as
// NotSeen does. A packet that breaks the arrival rule though the delivery
// column saw it reach the relay before inj.From was in transit beyond the
// calibrated range, and the fail says so. txDropped is how far the
// bridge's tx_dropped rose over the capture; when it rose, a fail notes
// that the packets may not have reached the UA. G0a has no capture in
// the receiving VM, so that column is noted as not covered.
func NegativeNetwork(d Direction, arrival Column, delivery *Column, inj Interval, txDropped int) []Judgment {
	js := arrival.judge(NegativeArrival, d)
	if delivery != nil {
		if n := inTransit(arrival.Verdicts, delivery.Verdicts, inj.From); n > 0 && js[0].Result == Fail {
			js[0].Reasons = append(js[0].Reasons, AcceptanceDDir.Reason(fmt.Sprintf(
				"in transit beyond the calibrated range: %d of them reached the relay before E_min", n)))
		}
		js = append(js, delivery.judge(NegativeDelivery, d)...)
	}
	for i := range js {
		js[i].Notes = append(js[i].Notes, "receiving VM: not covered")
		if js[i].Result == Fail && txDropped > 0 {
			js[i].Notes = append(js[i].Notes, fmt.Sprintf("bridge tx_dropped rose by %d: the packets may not have reached the UA", txDropped))
		}
	}
	return js
}

// inTransit counts the arrival violations whose delivery verdict saw them
// on the sender's side before eMin.
func inTransit(arrival, delivery []PacketVerdict, eMin time.Time) int {
	up := map[packetID]time.Time{}
	for _, v := range delivery {
		up[packetID{v.SSRC, v.Seq, v.Timestamp}] = v.Up
	}
	n := 0
	for _, v := range arrival {
		u := up[packetID{v.SSRC, v.Seq, v.Timestamp}]
		if v.Verdict == Violation && !u.IsZero() && u.Before(eMin) {
			n++
		}
	}
	return n
}
