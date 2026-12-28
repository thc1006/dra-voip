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

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCaptureHealthRefs(t *testing.T) {
	checkChanges(t, "g0a-baseline", []change{
		{"unknown capture", func(r *Run) { r.CaptureHealth[0].Capture = "tap" }, "captureHealth[0].capture", "tap is not in captures"},
		{"twice", func(r *Run) { r.CaptureHealth = append(r.CaptureHealth, r.CaptureHealth[0]) }, "captureHealth[1].capture", "twice"},
		{"missing", func(r *Run) { r.CaptureHealth = nil }, "captureHealth", "bridge has no entry"},
	})
	checkChanges(t, "g0a-smoke", []change{
		{"not started", func(r *Run) { notStarted(r, "precondition/bridge-netfilter: loaded") }, "", ""},
		{"not started with health", func(r *Run) {
			notStarted(r, "precondition/bridge-netfilter: loaded")
			r.CaptureHealth = fixture(t, "g0a-baseline").CaptureHealth
		}, "captureHealth", "did not start"},
	})
}

// toG0bSmoke turns the G0b baseline into a smoke run of M01, whose run
// check is ok.
func toG0bSmoke(r *Run) {
	r.Purpose, r.CaseID, r.Variant, r.Outcome, r.OracleSHA256 = "smoke", "M01", "", nil, ""
	r.Smoke = []SmokeCheck{{Name: "run", OK: true, Detail: "1 call"}}
	r.Injections, r.Events.FaultInjections = nil, 0
	// No relay is stopped, so worker-a leaves the clock set.
	if c := r.Clocks; c != nil {
		c.Set = slices.DeleteFunc(c.Set, func(n Name) bool { return n == "worker-a" })
		c.Clocksource = slices.DeleteFunc(c.Clocksource, func(s Clocksource) bool { return s.Host == "worker-a" })
		c.Probes = slices.DeleteFunc(c.Probes, func(p Probes) bool { return p.VM == "worker-a" })
		c.Chronyd = slices.DeleteFunc(c.Chronyd, func(ch Chronyd) bool { return ch.Host == "worker-a" })
		if c.Convergence != nil {
			c.Convergence.VMs = slices.DeleteFunc(c.Convergence.VMs, func(v VMConvergence) bool { return v.VM == "worker-a" })
		}
	}
}

func TestSmokeRunFailedHealth(t *testing.T) {
	// G0a smoke runs may leave captureHealth out for now, so a G0b one
	// tests the exception.
	failed := func(r *Run) { toG0bSmoke(r); r.Smoke[0].OK, r.Smoke[0].Error = false, "pjsua exited" }
	checkChanges(t, "g0b-baseline", []change{
		{"ok", toG0bSmoke, "", ""},
		{"ok without health", func(r *Run) { toG0bSmoke(r); r.CaptureHealth = nil }, "captureHealth", "has no entry"},
		{"run failed without health", func(r *Run) { failed(r); r.CaptureHealth = nil }, "", ""},
	})
}

func TestConnectAt(t *testing.T) {
	ready := func(r *Run) *Ready { return &r.CaptureHealth[0].Ready }
	checkChanges(t, "g0a-baseline", []change{
		{"before the INVITE", func(r *Run) { ready(r).ConnectAt = new(ready(r).CallStartAt.Add(-1)) }, "captureHealth[0].ready.connectAt", "before callStartAt"},
		{"at the INVITE", func(r *Run) { ready(r).ConnectAt = new(ready(r).CallStartAt) }, "", ""},
		{"after the BYE", func(r *Run) { ready(r).ConnectAt = new(r.CaptureHealth[0].Stop.IntervalEnd.Add(1)) }, "captureHealth[0].ready.connectAt", "after stop.intervalEnd"},
		{"null", func(r *Run) { ready(r).ConnectAt = nil }, "", ""},
	})
	data := readFile(t, "testdata/g0a-baseline.json")
	old := `        "connectAt": "2026-12-04T15:00:02.75Z",` + "\n"
	if !bytes.Contains(data, []byte(old)) {
		t.Fatalf("%q is not in g0a-baseline", old)
	}
	_, err := Decode(bytes.NewReader(bytes.Replace(data, []byte(old), nil, 1)))
	if err == nil || !strings.Contains(err.Error(), "captureHealth[0].ready.connectAt: missing") {
		t.Errorf("without connectAt: err = %v", err)
	}
}

func TestReadyOK(t *testing.T) {
	ready := func(r *Run) *Ready { return &r.CaptureHealth[0].Ready }
	const path, want = "captureHealth[0].ready.ok", "recomputed false"
	checkChanges(t, "g0a-baseline", []change{
		{"listening after the INVITE", func(r *Run) { ready(r).ListeningAt = new(ready(r).CallStartAt.Add(1)) }, path, want},
		{"listening at the INVITE", func(r *Run) { ready(r).ListeningAt = new(ready(r).CallStartAt) }, path, want},
		{"never listening", func(r *Run) { ready(r).ListeningAt = nil }, path, want},
		{"SIP without INVITE and OK", func(r *Run) { ready(r).InviteAndOK = false }, path, want},
		{"no SIP, RTP one way", func(r *Run) { ready(r).CarriesSIP, ready(r).RTPBothWays = false, false }, path, want},
		{"no SIP, RTP both ways", func(r *Run) { ready(r).CarriesSIP, ready(r).InviteAndOK = false, false }, "", ""},
		{"recomputed false", func(r *Run) { ready(r).InviteAndOK = false; settle(r) }, "", ""},
		{"false recorded true", func(r *Run) { ready(r).OK = false }, path, "recomputed true"},
	})
}

func TestStopNotNormal(t *testing.T) {
	end := func(r *Run) time.Time { return *r.CaptureHealth[0].Stop.IntervalEnd }
	const path, want = "captureHealth[0].stop.ok", "recomputed false"
	checkChanges(t, "g0a-baseline", []change{
		{"no immediate mode", func(r *Run) { r.Captures[0].ImmediateMode = false }, path, want},
		{"signal 999 ms after the BYE", func(r *Run) { r.Captures[0].Stop.At = new(end(r).Add(999 * time.Millisecond)) }, path, want},
		{"last packet at the BYE", func(r *Run) { r.Captures[0].LastPacketAt = new(end(r)) }, path, want},
		{"no packets", func(r *Run) { r.Captures[0].LastPacketAt = nil }, path, want},
		{"no statistics", func(r *Run) { r.Captures[0].StatsPrinted, r.Captures[0].KernelDrops = false, nil }, path, want},
		{"half a record", func(r *Run) { r.Captures[0].TailComplete = false }, path, want},
		{"exit code 1", func(r *Run) { r.Captures[0].Stop.ExitCode = 1 }, path, want},
		{"no signal", func(r *Run) { r.Captures[0].Stop.Signal, r.Captures[0].Stop.At = "none", nil }, path, want},
		{"no BYE", func(r *Run) { r.CaptureHealth[0].Stop.IntervalEnd = nil }, path, want},
		{"capture ended before the BYE", func(r *Run) { r.CaptureHealth[0].Stop.IntervalEnd = new(r.Captures[0].End.Add(1)) }, path, want},
		{"a second after the BYE, packet after it", func(r *Run) {
			r.Captures[0].Stop.At = new(end(r).Add(time.Second))
			r.Captures[0].LastPacketAt = new(end(r).Add(1))
		}, "", ""},
	})
}

func TestDropsUnknown(t *testing.T) {
	const path = "captureHealth[0].drops.ok"
	checkChanges(t, "g0a-baseline", []change{
		{"null", func(r *Run) { r.Captures[0].KernelDrops = nil }, path, "recomputed false"},
		{"3", func(r *Run) { *r.Captures[0].KernelDrops = 3 }, path, "recomputed false"},
		{"3, not ok", func(r *Run) { *r.Captures[0].KernelDrops = 3; settle(r) }, "", ""},
		{"frames cut short", func(r *Run) { r.Captures[0].Lost = "has 1 frames cut short" }, path, "recomputed false"},
		{"frames cut short, not ok", func(r *Run) { r.Captures[0].Lost = "has 1 frames cut short"; settle(r) }, "", ""},
	})
}

func TestDeliveryNote(t *testing.T) {
	const path = "captureHealth[0].deliveryNote"
	checkChanges(t, "g0a-baseline", []change{
		{"5 to 7 without note", func(r *Run) {
			r.Captures[0].TxDropped.Before, r.Captures[0].TxDropped.After = 5, 7
			r.CaptureHealth[0].DeliveryNote = ""
		}, path, "want may-not-be-delivered"},
		{"5 to 7 with note", func(r *Run) {
			r.Captures[0].TxDropped.Before, r.Captures[0].TxDropped.After = 5, 7
			r.CaptureHealth[0].DeliveryNote = "may-not-be-delivered"
		}, "", ""},
		{"unchanged with note", func(r *Run) { r.Captures[0].TxDropped.After = r.Captures[0].TxDropped.Before }, path, "tx_dropped did not grow"},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"g0b with note", func(r *Run) { r.CaptureHealth[0].DeliveryNote = "may-not-be-delivered" }, path, "tx_dropped did not grow"},
	})
}

func TestCaptureExpect(t *testing.T) {
	const path = "captureHealth[0].expect"
	checkChanges(t, "g0b-baseline", []change{
		{"carrier", func(r *Run) { r.CaptureHealth[0].Expect = "carrier" }, "", ""},
		{"idle", func(r *Run) { r.CaptureHealth[0].Expect = "idle" }, "", ""},
		{"maybe", func(r *Run) { r.CaptureHealth[0].Expect = "maybe" }, path, "not one of"},
		{"ng-backend without SIP or RTP", func(r *Run) { noCall(&r.CaptureHealth[0]); r.CaptureHealth[0].Expect = "ng-backend" }, "", ""},
		{"relay-vm without SIP or RTP", func(r *Run) { noCall(&r.CaptureHealth[0]); r.CaptureHealth[0].Expect = "relay-vm" }, "", ""},
		{"carrier without SIP or RTP", func(r *Run) { noCall(&r.CaptureHealth[0]) }, "captureHealth[0].ready.ok", "recomputed false"},
		{"ng-backend listening after the call", func(r *Run) {
			h := &r.CaptureHealth[0]
			noCall(h)
			h.Expect, h.Ready.ListeningAt = "ng-backend", new(h.Ready.CallStartAt.Add(time.Second))
		}, "captureHealth[0].ready.ok", "recomputed false"},
	})
}

// noCall makes h a capture that saw neither SIP nor RTP, such as one of
// the gate's NG connection.
func noCall(h *CaptureHealth) {
	h.Ready.CarriesSIP, h.Ready.InviteAndOK, h.Ready.RTPBothWays = false, false, false
}

// healthOf returns a health entry for cp that is ok: tcpdump listened 0.5 s
// after it started, the call started at 2 s and connected at 2.5 s, and
// the first BYE was 250 ms before the last packet.
func healthOf(cp Capture) CaptureHealth {
	end := cp.LastPacketAt.Add(-250 * time.Millisecond)
	return CaptureHealth{
		Capture: cp.ID,
		Ready: Ready{ListeningAt: new(cp.Start.Add(500 * time.Millisecond)), CallStartAt: cp.Start.Add(2 * time.Second),
			ConnectAt: new(cp.Start.Add(2500 * time.Millisecond)), CarriesSIP: true, InviteAndOK: true, RTPBothWays: true, OK: true},
		Stop:  StopHealth{IntervalEnd: &end, OK: true},
		Drops: Drops{OK: true},
	}
}

// settle sets what Validate recomputes from the captures, for changes
// that test other rules: the oks, then the incomplete captures of each
// loss count.
func settle(r *Run) {
	for i := range r.CaptureHealth {
		h := &r.CaptureHealth[i]
		for _, cp := range r.Captures {
			if cp.ID == h.Capture {
				h.Ready.OK, h.Stop.OK = readyOK(*h), stopOK(cp, h.Stop)
				h.Drops.OK = dropsOK(cp)
			}
		}
	}
	for i := range r.Directions {
		l := &r.Directions[i].Loss
		for _, res := range []*LossResult{&l.SenderToRelay, &l.RelayToReceiver, &l.EndToEnd} {
			res.CaptureIncomplete = nil
		}
	}
	for _, h := range r.CaptureHealth {
		if !h.Whole() {
			incomplete(r, h.Capture)
		}
	}
}

// incomplete lists capture id as incomplete in every loss count.
func incomplete(r *Run, id ID) {
	for i := range r.Directions {
		l := &r.Directions[i].Loss
		for _, res := range []*LossResult{&l.SenderToRelay, &l.RelayToReceiver, &l.EndToEnd} {
			res.CaptureIncomplete = append(res.CaptureIncomplete, id)
		}
	}
}

// gap adds a pause of the control traffic from a to b after connectAt.
func gap(r *Run, a, b time.Duration) {
	h := &r.CaptureHealth[0]
	at := *h.Ready.ConnectAt
	h.Continuity.Gaps = append(h.Continuity.Gaps, Gap{at.Add(a), at.Add(b)})
}

func TestCaptureIncompleteFromConnect(t *testing.T) {
	const path = "directions[0].loss.senderToRelay.captureIncomplete"
	checkChanges(t, "g0a-baseline", []change{
		{"2 s before the connect", func(r *Run) { gap(r, -2*time.Second, 0) }, "", ""},
		{"2 s before the connect, listed", func(r *Run) { gap(r, -2*time.Second, 0); incomplete(r, "bridge") }, path + "[0]", "bridge is complete"},
		{"3 s after the connect", func(r *Run) { gap(r, time.Second, 4*time.Second) }, path, "lacks bridge"},
		{"3 s after the connect, listed", func(r *Run) { gap(r, time.Second, 4*time.Second); incomplete(r, "bridge") }, "", ""},
	})
}

func TestCaptureIncomplete(t *testing.T) {
	const path = "directions[1].loss.endToEnd.captureIncomplete"
	end := func(r *Run) time.Duration {
		return r.CaptureHealth[0].Stop.IntervalEnd.Sub(*r.CaptureHealth[0].Ready.ConnectAt)
	}
	checkChanges(t, "g0a-baseline", []change{
		{"stopped abnormally", func(r *Run) { r.Captures[0].Stop.ExitCode, r.CaptureHealth[0].Stop.OK = 1, false }, path, "lacks bridge"},
		{"stopped abnormally, listed", func(r *Run) { r.Captures[0].Stop.ExitCode = 1; settle(r) }, "", ""},
		{"not ready, listed", func(r *Run) { r.CaptureHealth[0].Ready.InviteAndOK = false; settle(r) }, "", ""},
		{"drops unknown, listed", func(r *Run) { r.Captures[0].KernelDrops = new(2); settle(r) }, "", ""},
		{"listed in one count only", func(r *Run) {
			r.Captures[0].Stop.ExitCode = 1
			settle(r)
			r.Directions[1].Loss.EndToEnd.CaptureIncomplete = nil
		}, path, "lacks bridge"},
		{"gap after the BYE", func(r *Run) { gap(r, end(r), end(r)+time.Second) }, "", ""},
		// Only the part of a gap inside [connectAt, intervalEnd] counts.
		{"20 ms before the BYE", func(r *Run) { gap(r, end(r)-20*time.Millisecond, end(r)+time.Second) }, "", ""},
		{"120 ms before the BYE", func(r *Run) { gap(r, end(r)-120*time.Millisecond, end(r)+time.Second) }, path, "lacks bridge"},
		{"20 ms after the connect", func(r *Run) { gap(r, -time.Second, 20*time.Millisecond) }, "", ""},
		{"120 ms after the connect", func(r *Run) { gap(r, -time.Second, 120*time.Millisecond) }, path, "lacks bridge"},
		{"not connected", func(r *Run) { r.CaptureHealth[0].Ready.ConnectAt = nil }, "", ""},
		{"unknown capture", func(r *Run) { incomplete(r, "tap") }, "directions[0].loss.senderToRelay.captureIncomplete[0]", "tap is not in captures"},
		{"twice", func(r *Run) {
			r.Captures[0].Stop.ExitCode = 1
			settle(r)
			incomplete(r, "bridge")
		}, "directions[0].loss.senderToRelay.captureIncomplete[1]", "twice"},
	})
}

func TestContinuityGap(t *testing.T) {
	const path = "captureHealth[0].continuity.gaps[0]"
	checkChanges(t, "g0a-baseline", []change{
		{"100 ms", func(r *Run) { gap(r, time.Second, time.Second+100*time.Millisecond) }, path, "not over 100 ms"},
		{"backwards", func(r *Run) { gap(r, 2*time.Second, time.Second) }, path, "not over 100 ms"},
		{"before the capture", func(r *Run) { gap(r, -time.Hour, 0) }, join(path, "from"), "before the capture"},
		{"after the capture", func(r *Run) { gap(r, time.Second, time.Hour) }, join(path, "to"), "after the capture"},
		{"not connected", func(r *Run) { gap(r, time.Second, 2*time.Second); r.CaptureHealth[0].Ready.ConnectAt = nil }, "captureHealth[0].continuity.gaps", "did not connect"},
		{"overlapping", func(r *Run) {
			gap(r, time.Second, 3*time.Second)
			gap(r, 2*time.Second, 4*time.Second)
			incomplete(r, "bridge")
		}, "captureHealth[0].continuity.gaps[1]", "earlier"},
	})
}

func TestContinuityMarkers(t *testing.T) {
	mark := func(r *Run, side MarkerSide) {
		c := &r.CaptureHealth[0].Continuity
		at := r.CaptureHealth[0].Ready.CallStartAt
		c.Markers = append(c.Markers, Marker{ID: "m-" + string(side), Side: side, SentAt: at, SeenAt: &at})
	}
	checkChanges(t, "g0a-baseline", []change{
		{"both", func(r *Run) { mark(r, "before"); mark(r, "after") }, "", ""},
		{"after only, no control", func(r *Run) { mark(r, "after"); r.CaptureHealth[0].Continuity.Control = "" }, "", ""},
		{"before twice", func(r *Run) { mark(r, "before"); mark(r, "before") }, "captureHealth[0].continuity.markers[1].side", "twice"},
		{"no id", func(r *Run) { mark(r, "before"); r.CaptureHealth[0].Continuity.Markers[0].ID = "" }, "captureHealth[0].continuity.markers[0].id", "required"},
		{"side", func(r *Run) { mark(r, "middle") }, "captureHealth[0].continuity.markers[0].side", "not one of"},
		{"gaps without control", func(r *Run) {
			gap(r, time.Second, 2*time.Second)
			incomplete(r, "bridge")
			r.CaptureHealth[0].Continuity.Control = ""
		}, "captureHealth[0].continuity.gaps", "no control traffic"},
	})
}
