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

import "testing"

func probes(r *Run) *Probes { return &r.Clocks.Probes[0] }

func TestClocksPresence(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"g0b without", func(r *Run) { r.Clocks = nil }, "clocks", "required in g0b"},
	})
	checkChanges(t, "g0a-baseline", []change{
		{"g0a-podman with", func(r *Run) { r.Clocks = fixture(t, "g0b-baseline").Clocks }, "clocks", "only for g0b and lab"},
	})
}

func TestClockSet(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"empty", func(r *Run) { r.Clocks.Set = nil }, "clocks.set", "at least one VM"},
		{"twice", func(r *Run) { r.Clocks.Set = append(r.Clocks.Set, "ua-1") }, "clocks.set[3]", "twice"},
		{"not a lab VM", func(r *Run) { r.Clocks.Set[0] = "ua-a" }, "clocks.set[0]", "not a lab VM"},
		{"clocksource for another VM", func(r *Run) { r.Clocks.Clocksource[1].Host = "worker-b" }, "clocks.clocksource", "want lab-host and the set"},
		{"clocksource role", func(r *Run) { r.Clocks.Clocksource[1].Role = "lab-host" }, "clocks.clocksource[1].role", "want vm"},
		{"probes of another VM", func(r *Run) { probes(r).VM = "cp" }, "clocks.probes", "want the set"},
		{"no probes", func(r *Run) { r.Clocks.Probes = nil }, "clocks.probes", "want the set"},
		{"r 0", func(r *Run) { r.Clocks.R = 0 }, "clocks.r", "0 to 1"},
		{"limit 0", func(r *Run) { r.Clocks.LimitMs = 0 }, "clocks.limitMs", "positive"},
		// The VMs of the UAs, and the worker of a relay that is stopped.
		{"stop-relay without its worker", func(r *Run) {
			c := r.Clocks
			c.Set, c.Clocksource, c.Probes = c.Set[:2], c.Clocksource[:3], c.Probes[:2]
		}, "clocks.set", "want [ua-1 ua-2 worker-a]"},
		{"an extra VM", func(r *Run) {
			c := r.Clocks
			c.Set = append(c.Set, "worker-b")
			c.Clocksource = append(c.Clocksource, Clocksource{"worker-b", "vm", "kvm-clock"})
			p := c.Probes[0]
			p.VM = "worker-b"
			c.Probes = append(c.Probes, p)
		}, "clocks.set", "want [ua-1 ua-2 worker-a]"},
	})
}

func TestClocksource(t *testing.T) {
	const reason = "precondition/clocksource: ua-1 uses tsc"
	checkChanges(t, "g0b-baseline", []change{
		{"tsc", func(r *Run) { r.Clocks.Clocksource[1].Value = "tsc" }, "notStarted", "precondition/clocksource"},
		{"tsc, not started", func(r *Run) {
			r.Clocks.Clocksource[1].Value = "tsc"
			notStartedG0b(r, reason)
		}, "", ""},
		{"host tsc", func(r *Run) { r.Clocks.Clocksource[0].Value = "tsc" }, "notStarted", "precondition/clocksource"},
	})
}

// notStartedG0b turns a G0b baseline into one that did not start.
func notStartedG0b(r *Run, reasons ...Reason) {
	r.NotStarted, r.Directions, r.Captures, r.CaptureHealth, r.UAs, r.Relays = reasons, nil, nil, nil, nil, nil
	r.Resolved, r.Events, r.NGRequests, r.Injections = Resolved{}, Events{}, nil, nil
	r.OracleSHA256, r.Kamailio = "", nil
	r.Outcome.Holds, r.Outcome.NotCounted, r.Outcome.Reasons = false, reasons, reasons
	r.Lab.BridgeNetfilter.After, r.Lab.BridgeNetfilter.Changed = nil, false
	for i := range r.Clocks.Probes {
		r.Clocks.Probes[i].LastReadingAt, r.Clocks.Probes[i].MaxEpsilonMs = nil, nil
	}
}
