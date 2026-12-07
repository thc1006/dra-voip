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
	for _, f := range []struct {
		name    string
		ok, got bool
	}{
		{"ready.ok", h.Ready.OK, readyOK(h.Ready)},
		{"stop.ok", h.Stop.OK, stopOK(cp, h.Stop)},
		{"drops.ok", h.Drops.OK, dropsOK(cp)},
	} {
		if f.ok != f.got {
			c.add(join(p, f.name), "is %v, recomputed %v", f.ok, f.got)
		}
	}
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
// both ways.
func readyOK(r Ready) bool {
	return r.ListeningAt != nil && r.ListeningAt.Before(r.CallStartAt) &&
		(r.CarriesSIP && r.InviteAndOK || !r.CarriesSIP && r.RTPBothWays)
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
