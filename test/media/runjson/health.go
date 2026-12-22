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

package runjson

import "time"

// captureHealth checks that each capture has one health entry and
// recomputes its oks. G0a smoke runs may still leave it out.
func (c *checker) captureHealth(r *Run) {
	if len(r.NotStarted) > 0 && len(r.CaptureHealth) > 0 {
		c.add("captureHealth", "must be empty for a run that did not start (notStarted)")
	}
	byID := map[ID]Capture{}
	for _, cp := range r.Captures {
		byID[cp.ID] = cp
	}
	seen := map[ID]bool{}
	for i, h := range r.CaptureHealth {
		p := index("captureHealth", i)
		switch cp, ok := byID[h.Capture]; {
		case !ok:
			c.add(join(p, "capture"), "%s is not in captures", h.Capture)
		case dup(seen, h.Capture):
			c.add(join(p, "capture"), "%s is listed twice", h.Capture)
		default:
			c.health(p, cp, h)
		}
	}
	need := len(r.CaptureHealth) > 0 || len(r.NotStarted) == 0 && !r.failed("run") && (!r.g0a() || r.Purpose != "smoke")
	for _, cp := range r.Captures {
		if need && !seen[cp.ID] {
			c.add("captureHealth", "capture %s has no entry", cp.ID)
		}
	}
}

// health checks the health of one capture.
func (c *checker) health(p string, cp Capture, h CaptureHealth) {
	if at, end := h.Ready.ConnectAt, h.Stop.IntervalEnd; at != nil {
		if at.Before(h.Ready.CallStartAt) {
			c.add(join(p, "ready.connectAt"), "is before callStartAt")
		}
		if end != nil && at.After(*end) {
			c.add(join(p, "ready.connectAt"), "is after stop.intervalEnd")
		}
	}
	// readyOK trusts these without a call; captures checks the filter.
	if (h.Expect == "ng-backend" || h.Expect == "relay-vm") && cp.Filter == "" {
		c.add(join(p, "expect"), "is %s, but only a relay VM's filtered capture expects it", h.Expect)
	}
	for _, f := range []struct {
		name    string
		ok, got bool
	}{
		{"ready.ok", h.Ready.OK, readyOK(h)},
		{"stop.ok", h.Stop.OK, stopOK(cp, h.Stop)},
		{"drops.ok", h.Drops.OK, dropsOK(cp)},
	} {
		if f.ok != f.got {
			c.add(join(p, f.name), "is %v, recomputed %v", f.ok, f.got)
		}
	}
	c.continuity(join(p, "continuity"), cp, h)
	var note DeliveryNote
	if tx := cp.TxDropped; tx != nil && tx.After > tx.Before {
		note = "may-not-be-delivered"
	}
	switch {
	case h.DeliveryNote == note:
	case note != "":
		c.add(join(p, "deliveryNote"), "is empty, want %s: tx_dropped grew from %d to %d", note, cp.TxDropped.Before, cp.TxDropped.After)
	default:
		c.add(join(p, "deliveryNote"), "is %s, but tx_dropped did not grow", h.DeliveryNote)
	}
}

// readyOK reports whether tcpdump listened before the first INVITE and
// the capture holds the INVITE and its 200 OK where SIP passes, else RTP
// both ways. A relay VM's capture need only listen before the INVITE.
func readyOK(h CaptureHealth) bool {
	r := h.Ready
	return r.ListeningAt != nil && r.ListeningAt.Before(r.CallStartAt) &&
		(h.Expect == "ng-backend" || h.Expect == "relay-vm" || r.CarriesSIP && r.InviteAndOK || !r.CarriesSIP && r.RTPBothWays)
}

// stopOK reports whether tcpdump in immediate mode got SIGINT or SIGTERM at
// least a second after the first BYE, wrote a packet after it, printed its
// statistics, exited 0 and left a whole last record; and the capture ran
// past the BYE, as evidence.Assess requires too.
func stopOK(cp Capture, s StopHealth) bool {
	end := s.IntervalEnd
	return end != nil && (cp.Stop.Signal == "SIGINT" || cp.Stop.Signal == "SIGTERM") && cp.ImmediateMode &&
		cp.Stop.At != nil && !cp.Stop.At.Before(end.Add(time.Second)) &&
		cp.LastPacketAt != nil && cp.LastPacketAt.After(*end) && !cp.End.Before(*end) &&
		cp.StatsPrinted && cp.TailComplete && cp.Stop.ExitCode == 0
}

// dropsOK reports whether tcpdump printed 0 kernel drops.
func dropsOK(cp Capture) bool { return cp.KernelDrops != nil && *cp.KernelDrops == 0 }

// maxGap is the longest pause of the control traffic that leaves a
// capture whole.
const maxGap = 100 * time.Millisecond

// continuity checks the markers and the gaps of the control traffic.
func (c *checker) continuity(p string, cp Capture, h CaptureHealth) {
	sides := map[MarkerSide]bool{}
	for i, m := range h.Continuity.Markers {
		q := index(join(p, "markers"), i)
		if m.ID == "" {
			c.add(join(q, "id"), "is required")
		}
		if dup(sides, m.Side) {
			c.add(join(q, "side"), "%s is listed twice", m.Side)
		}
	}
	gaps := h.Continuity.Gaps
	switch {
	case len(gaps) == 0:
	case h.Continuity.Control == "":
		c.add(join(p, "gaps"), "are set, but there is no control traffic")
	case h.Ready.ConnectAt == nil:
		c.add(join(p, "gaps"), "are set, but the call did not connect")
	}
	for i, g := range gaps {
		q := index(join(p, "gaps"), i)
		if g.To.Sub(g.From) <= maxGap {
			c.add(q, "is not over 100 ms")
		}
		if i > 0 && g.From.Before(gaps[i-1].To) {
			c.add(q, "starts before the earlier gap ends")
		}
		if g.From.Before(cp.Start) {
			c.add(join(q, "from"), "is before the capture started")
		}
		if g.To.After(cp.End) {
			c.add(join(q, "to"), "is after the capture ended")
		}
	}
}

// Whole reports whether h's capture is whole from the connect to the
// first BYE: its oks hold and no gap lasts over 100 ms within that
// interval. Only the part of a gap inside it counts, as in
// evidence.Health.Complete.
func (h CaptureHealth) Whole() bool {
	if !h.Ready.OK || !h.Stop.OK || !h.Drops.OK {
		return false
	}
	from, to := h.Ready.ConnectAt, h.Stop.IntervalEnd
	if from == nil || to == nil {
		return true
	}
	for _, g := range h.Continuity.Gaps {
		start, end := g.From, g.To
		if start.Before(*from) {
			start = *from
		}
		if end.After(*to) {
			end = *to
		}
		if end.Sub(start) > maxGap {
			return false
		}
	}
	return true
}

// captureIncomplete checks that each loss count lists exactly the captures
// that were not whole. run.json does not say which captures a count used,
// so each count lists every such capture.
func (c *checker) captureIncomplete(r *Run) {
	ids := setOf(r.Captures, func(cp Capture) ID { return cp.ID })
	broken := map[ID]bool{}
	for _, h := range r.CaptureHealth {
		broken[h.Capture] = !h.Whole()
	}
	for i, d := range r.Directions {
		for _, l := range []struct {
			name string
			list []ID
		}{{"senderToRelay", d.Loss.SenderToRelay.CaptureIncomplete}, {"relayToReceiver", d.Loss.RelayToReceiver.CaptureIncomplete}, {"endToEnd", d.Loss.EndToEnd.CaptureIncomplete}} {
			p := join(index("directions", i), "loss."+l.name+".captureIncomplete")
			listed := map[ID]bool{}
			for j, id := range l.list {
				switch bad, known := broken[id]; {
				case !ids[id]:
					c.add(index(p, j), "%s is not in captures", id)
				case dup(listed, id):
					c.add(index(p, j), "%s is listed twice", id)
				case known && !bad:
					c.add(index(p, j), "%s is complete", id)
				}
			}
			for _, cp := range r.Captures {
				if broken[cp.ID] && !listed[cp.ID] {
					c.add(p, "lacks %s, which was not whole from the connect to the first BYE", cp.ID)
				}
			}
		}
	}
}
