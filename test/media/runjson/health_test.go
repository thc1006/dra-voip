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
