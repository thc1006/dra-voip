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
		{"recomputed false", func(r *Run) { ready(r).InviteAndOK, ready(r).OK = false, false }, "", ""},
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
		{"3, not ok", func(r *Run) { *r.Captures[0].KernelDrops, r.CaptureHealth[0].Drops.OK = 3, false }, "", ""},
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
// that test other rules.
func settle(r *Run) {
	for i := range r.CaptureHealth {
		h := &r.CaptureHealth[i]
		for _, cp := range r.Captures {
			if cp.ID == h.Capture {
				h.Ready.OK, h.Stop.OK = readyOK(h.Ready), stopOK(cp, h.Stop)
				h.Drops.OK = dropsOK(cp)
			}
		}
	}
}
