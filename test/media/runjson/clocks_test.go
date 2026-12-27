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
	metal := func(r *Run, source string) {
		r.Build.Platform.BareMetal, r.Clocks.Clocksource[0].Value = true, source
	}
	checkChanges(t, "g0b-baseline", []change{
		{"tsc", func(r *Run) { r.Clocks.Clocksource[1].Value = "tsc" }, "notStarted", "precondition/clocksource"},
		{"tsc, not started", func(r *Run) {
			r.Clocks.Clocksource[1].Value = "tsc"
			notStartedG0b(r, reason)
		}, "", ""},
		{"VM host on tsc", func(r *Run) { r.Clocks.Clocksource[0].Value = "tsc" }, "notStarted", "lab-host uses tsc"},
		{"bare-metal host on tsc", func(r *Run) { metal(r, "tsc") }, "", ""},
		{"bare-metal host on acpi_pm", func(r *Run) { metal(r, "acpi_pm") }, "notStarted", "lab-host uses acpi_pm"},
		{"VM on tsc, bare-metal host", func(r *Run) {
			metal(r, "tsc")
			r.Clocks.Clocksource[1].Value = "tsc"
		}, "notStarted", "ua-1 uses tsc"},
	})
}

func TestPreRun(t *testing.T) {
	pre := func(r *Run) *PreRun { return &probes(r).PreRun }
	checkChanges(t, "g0b-baseline", []change{
		{"9.9 s", func(r *Run) { pre(r).To = pre(r).From.Add(9900 * time.Millisecond) }, "clocks.probes[0].preRun.to", "under 10 s"},
		{"first probe in the window", func(r *Run) { probes(r).FirstAt = pre(r).From.Add(1) }, "clocks.probes[0].firstAt", "after preRun.from"},
		{"no warmup", func(r *Run) { pre(r).WarmupT1 = nil }, "notStarted", "observation-requirement/probe-coverage"},
		{"warmup 51 ms early", func(r *Run) { pre(r).WarmupT1 = new(pre(r).From.Add(-51 * time.Millisecond)) }, "notStarted", "observation-requirement/probe-coverage"},
		{"warmup 50 ms early", func(r *Run) { pre(r).WarmupT1 = new(pre(r).From.Add(-50 * time.Millisecond)) }, "", ""},
		{"no warmup, not started", func(r *Run) {
			pre(r).WarmupT1 = nil
			notStartedG0b(r, "observation-requirement/probe-coverage: no answered probe within 50 ms before the pre-run window")
		}, "", ""},
		{"epsilon 21 ms", func(r *Run) { pre(r).EpsilonMs = 21 }, "notStarted", "declared-limit/epsilon-rel"},
		{"epsilon 20 ms", func(r *Run) { pre(r).EpsilonMs = 20 }, "", ""},
		{"epsilon 21 ms, not started", func(r *Run) {
			pre(r).EpsilonMs = 21
			notStartedG0b(r, "declared-limit/epsilon-rel: 21.000 ms before the run, over 20 ms")
		}, "", ""},
		{"readings, not started", func(r *Run) {
			notStartedG0b(r, "declared-limit/epsilon-rel: 21 ms")
			pre(r).EpsilonMs = 21
			probes(r).LastReadingAt = new(r.End)
		}, "clocks.probes[0].lastReadingAt", "did not start"},
		{"started without readings", func(r *Run) { probes(r).LastReadingAt = nil }, "clocks.probes[0].lastReadingAt", "required"},
		{"smoke run failed without readings", func(r *Run) {
			toG0bSmoke(r)
			r.Smoke[0].OK, r.Smoke[0].Error = false, "pjsua exited"
			probes(r).LastReadingAt, probes(r).MaxEpsilonMs = nil, nil
		}, "", ""},
		{"last probe before the window ends", func(r *Run) { probes(r).LastAt = pre(r).To.Add(-1) }, "clocks.probes[0].lastAt", "before preRun.to"},
		{"warmup at the window", func(r *Run) { pre(r).WarmupT1 = new(pre(r).From) }, "clocks.probes[0].preRun.warmupT1", "not before preRun.from"},
	})
}

func TestStepHappenedRecomputed(t *testing.T) {
	const path = "clocks.probes[0].stepHappened"
	checkChanges(t, "g0b-baseline", []change{
		{"vm steps 3 to 4", func(r *Run) { probes(r).Steps.VMFirst, probes(r).Steps.VMLast = 3, 4 }, path, "recomputed true"},
		{"host steps 0 to 1", func(r *Run) { probes(r).Steps.HostLast = 1 }, path, "recomputed true"},
		// The host's count starts at 0: the probe arms its timer first.
		{"host steps 1 to 1", func(r *Run) { probes(r).Steps.HostFirst, probes(r).Steps.HostLast = 1, 1 }, path, "recomputed true"},
		{"final not reported", func(r *Run) { probes(r).FinalReported = false }, path, "recomputed true"},
		{"identity changed", func(r *Run) { probes(r).IdentityChanged = true }, path, "recomputed true"},
		{"a gap", func(r *Run) { probes(r).Gaps = 1 }, path, "recomputed true"},
		{"a gap, recorded", func(r *Run) { probes(r).Gaps, probes(r).StepHappened = 1, true; r.Judgments = nil }, "", ""},
		{"none, recorded", func(r *Run) { probes(r).StepHappened = true }, path, "recomputed false"},
	})
}

func TestProbesCoverReadings(t *testing.T) {
	// Probes that end too soon void the judgments that use the VM
	// (TestClockVoid); the file itself stays valid, so that the evidence is
	// written.
	checkChanges(t, "g0b-baseline", []change{
		{"99 ms", func(r *Run) {
			probes(r).LastT2 = new(probes(r).LastReadingAt.Add(99 * time.Millisecond))
			r.Judgments = nil
		}, "", ""},
		{"no answered probe", func(r *Run) { probes(r).LastT2 = nil; r.Judgments = nil }, "", ""},
		{"3 uncovered", func(r *Run) { probes(r).UncoveredReadings = 3; r.Judgments = nil }, "", ""},
		{"-1 uncovered", func(r *Run) { probes(r).UncoveredReadings = -1 }, "clocks.probes[0].uncoveredReadings", "negative"},
		{"lost over count", func(r *Run) { probes(r).Lost = probes(r).Count + 1 }, "clocks.probes[0].lost", "over count"},
		{"file kind", func(r *Run) { probes(r).File = r.UAs[0].WAV }, "clocks.probes[0].file", "want clock-probes"},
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
	r.Clocks.DomainEvents, r.Judgments = nil, nil
}

// TestChronydCovers checks the journals. One that does not cover the
// probes, or a reboot, leaves the file valid: it voids the judgments that
// use the machine's clock, which TestClockVoid checks.
func TestChronydCovers(t *testing.T) {
	ch := func(r *Run) *Chronyd { return &r.Clocks.Chronyd[1] }
	first := func(r *Run) time.Time { return r.Clocks.Probes[0].FirstAt }
	last := func(r *Run) time.Time { return r.Clocks.Probes[0].LastAt }
	checkChanges(t, "g0b-baseline", []change{
		{"cursor read after the first probe", func(r *Run) { ch(r).CursorFromAt = first(r).Add(1); r.Judgments = nil }, "", ""},
		{"cursor read before the last probe", func(r *Run) { ch(r).CursorToAt = last(r).Add(-1); r.Judgments = nil }, "", ""},
		{"boot ID changed", func(r *Run) { ch(r).BootIDTo = "9d1b"; r.Judgments = nil }, "", ""},
		{"no boot ID", func(r *Run) { ch(r).BootIDFrom, ch(r).BootIDTo = "", "" }, "clocks.chronyd[1].bootIDFrom", "required"},
		{"no cursor", func(r *Run) { ch(r).CursorTo = "" }, "clocks.chronyd[1].cursorTo", "required"},
		{"another VM", func(r *Run) { ch(r).Host = "cp" }, "clocks.chronyd", "want lab-host and the set"},
		{"no lab host", func(r *Run) { r.Clocks.Chronyd = r.Clocks.Chronyd[1:] }, "clocks.chronyd", "want lab-host and the set"},
		{"stepped", func(r *Run) { ch(r).Stepped = true; r.Judgments = nil }, "", ""},
	})
}

// TestDomainEventsCover checks the domain events; events that do not cover
// the probes void the judgments that compare clocks (TestClockVoid).
func TestDomainEventsCover(t *testing.T) {
	ev := func(r *Run) *DomainEvents { return r.Clocks.DomainEvents }
	checkChanges(t, "g0b-baseline", []change{
		{"from after the first probe", func(r *Run) { ev(r).From = r.Clocks.Probes[0].FirstAt.Add(1); r.Judgments = nil }, "", ""},
		{"count -1", func(r *Run) { ev(r).Count = -1 }, "clocks.domainEvents.count", "negative"},
		{"one pause", func(r *Run) { ev(r).Count = 1; r.Judgments = nil }, "", ""},
		{"missing", func(r *Run) { r.Clocks.DomainEvents = nil }, "clocks.domainEvents", "required"},
	})
}

func TestClockFileKinds(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"probes", func(r *Run) { probes(r).File = r.Captures[0].PCAP }, "clocks.probes[0].file", "want clock-probes"},
		{"tracking", func(r *Run) { r.Clocks.Tracking[0] = r.Captures[0].PCAP }, "clocks.tracking[0]", "want chrony-tracking"},
		{"domain events", func(r *Run) { r.Clocks.DomainEvents.File = r.Clocks.Tracking[0] }, "clocks.domainEvents.file", "want domain-events"},
		{"chronyd", func(r *Run) { r.Clocks.Chronyd[0].Log = r.Clocks.Tracking[0] }, "clocks.chronyd[0].log", "want chronyd-log"},
	})
}
