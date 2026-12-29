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
	"slices"
	"strings"
	"testing"
	"time"
)

func window(r *Run) *Maintenance { return &r.Lab.Maintenance[0] }

func TestMaintenanceSource(t *testing.T) {
	const p = "lab.maintenance[0]"
	checkChanges(t, "g0b-t3-no-stop", []change{
		{"manual", func(r *Run) { window(r).Source = "manual" }, p + ".source", "not one of"},
		{"steal time from a pcap", func(r *Run) { window(r).Record = r.Captures[0].PCAP }, p + ".record", "want steal-time"},
		{"clock step from probes", func(r *Run) { window(r).Source, window(r).Record = "clock-step", r.Clocks.Probes[0].File }, "", ""},
		{"clock step from chronyd", func(r *Run) { window(r).Source, window(r).Record = "clock-step", r.Clocks.Chronyd[0].Log }, "", ""},
		{"clock step from steal time", func(r *Run) { window(r).Source = "clock-step" }, p + ".record", "want clock-probes or chronyd-log"},
		{"before the run", func(r *Run) {
			window(r).From, window(r).To = r.Start.Add(-2*time.Second), r.Start.Add(-time.Second)
		}, p, "outside the run"},
		{"ends at the start", func(r *Run) { window(r).From, window(r).To = r.Start.Add(-time.Second), r.Start }, "", ""},
		{"after the run", func(r *Run) { window(r).From, window(r).To = r.End.Add(time.Second), r.End.Add(2*time.Second) }, p, "outside the run"},
		{"backwards", func(r *Run) { window(r).To = window(r).From.Add(-1) }, p + ".to", "before from"},
		{"no detail", func(r *Run) { window(r).Detail = "" }, p + ".detail", "required"},
		{"id twice", func(r *Run) { r.Lab.Maintenance = append(r.Lab.Maintenance, *window(r)) }, "lab.maintenance[1].id", "twice"},
	})
}

func TestStealThreshold(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"0", func(r *Run) { r.Lab.StealThreshold = 0 }, "lab.stealThreshold", "more than 0 to 1"},
		{"1.5", func(r *Run) { r.Lab.StealThreshold = 1.5 }, "lab.stealThreshold", "more than 0 to 1"},
		{"no lab host", func(r *Run) { r.Lab.StealTime = r.Lab.StealTime[1:] }, "lab.stealTime", "want lab-host and the five lab VMs"},
		{"file kind", func(r *Run) { r.Lab.StealTime[0].File = r.Captures[0].PCAP }, "lab.stealTime[0].file", "want steal-time"},
	})
	checkChanges(t, "g0b-not-started", []change{
		{"none before the monitors", func(r *Run) { r.Lab.StealTime = nil }, "", ""},
	})
}

func TestReverted(t *testing.T) {
	smoke := func(r *Run) {
		r.CaseID, r.Variant, r.Purpose, r.OracleSHA256, r.Outcome, r.Judgments = "M01", "", "smoke", "", nil, nil
		r.Smoke = []SmokeCheck{{Name: "run", OK: true}}
	}
	revert := func(r *Run) {
		r.Files = append(r.Files, File{ID: "reverted", Kind: "lab-record", Path: "lab/reverted.json", SHA256: SHA256(strings.Repeat("7", 64)), Bytes: 1})
		r.Lab.Reverted = &Reverted{VM: "worker-a", At: r.Start.Add(time.Second), Record: "reverted"}
	}
	without := func(r *Run, vms ...Name) {
		r.Lab.StealTime = slices.DeleteFunc(r.Lab.StealTime, func(s StealTime) bool { return slices.Contains(vms, s.Host) })
	}
	const all = "want lab-host and the five lab VMs"
	checkChanges(t, "g0b-baseline", []change{
		{"without its samples", func(r *Run) { smoke(r); revert(r); without(r, "worker-a") }, "", ""},
		{"with its samples", func(r *Run) { smoke(r); revert(r) }, "", ""},
		{"no revert", func(r *Run) { smoke(r); without(r, "worker-a") }, "lab.stealTime", all},
		{"without another VM's samples", func(r *Run) { smoke(r); revert(r); without(r, "worker-b") }, "lab.stealTime", all},
		{"without both workers' samples", func(r *Run) { smoke(r); revert(r); without(r, "worker-a", "worker-b") }, "lab.stealTime", all},
		{"the lab host", func(r *Run) { smoke(r); revert(r); r.Lab.Reverted.VM = "lab-host" }, "lab.reverted.vm", "want one of"},
		{"before the run", func(r *Run) { smoke(r); revert(r); r.Lab.Reverted.At = r.Start.Add(-1) }, "lab.reverted.at", "outside the run"},
		{"after the run", func(r *Run) { smoke(r); revert(r); r.Lab.Reverted.At = r.End.Add(1) }, "lab.reverted.at", "outside the run"},
		{"record kind", func(r *Run) { smoke(r); revert(r); r.Lab.Reverted.Record = r.Captures[0].PCAP }, "lab.reverted.record", "want lab-record"},
		{"a baseline run", revert, "lab.reverted", "only for a smoke run"},
	})
}

func TestMonitors(t *testing.T) {
	mon := func(r *Run, i int) *Monitor { return &r.Lab.Monitors[i] }
	checkChanges(t, "g0b-baseline", []change{
		{"no kernel-clock-message", func(r *Run) { r.Lab.Monitors = r.Lab.Monitors[:3] }, "lab.monitors", "lacks kernel-clock-message"},
		{"no provider-notice", func(r *Run) {}, "", ""},
		{"source twice", func(r *Run) { r.Lab.Monitors = append(r.Lab.Monitors, *mon(r, 0)) }, "lab.monitors[4].source", "twice"},
		{"stopped before the end", func(r *Run) { mon(r, 0).To = r.End.Add(-1) }, "lab.monitors[0].to", "before the end"},
		{"lost before the end", func(r *Run) { mon(r, 0).To, mon(r, 0).EndReason = r.End.Add(-time.Minute), "lost"; r.Judgments = nil }, "", ""},
		{"never ready", func(r *Run) { mon(r, 0).ReadyAt = nil }, "lab.monitors[0].readyAt", "failed-to-start"},
		{"failed to start", func(r *Run) {
			mon(r, 0).ReadyAt, mon(r, 0).LastSampleAt, mon(r, 0).EndReason = nil, nil, "failed-to-start"
			r.Judgments = nil
		}, "", ""},
		{"journal source without journal", func(r *Run) { mon(r, 1).Journals = nil }, "lab.monitors[1].journals", "required for clock-step"},
		{"journal on steal time", func(r *Run) { mon(r, 2).Journals = mon(r, 1).Journals }, "lab.monitors[2].journals", "only for"},
		{"journal without boot ID", func(r *Run) { mon(r, 1).Journals[2].BootID = "" }, "lab.monitors[1].journals[2].bootID", "required"},
		{"journal of a machine twice", func(r *Run) { mon(r, 1).Journals[2].Host = "cp" }, "lab.monitors[1].journals[2].host", "twice"},
		{"file kind", func(r *Run) { mon(r, 0).File = r.Captures[0].PCAP }, "lab.monitors[0].file", "want maintenance-monitor"},
	})
	checkChanges(t, "g0b-not-started", []change{
		{"no monitors", func(r *Run) {}, "", ""},
	})
}

func TestMeasure(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"missing", func(r *Run) { r.Lab.Measure = nil }, "lab.measure", "required"},
		{"not the probes", func(r *Run) { r.Lab.Measure.From = r.Lab.Measure.From.Add(time.Second) }, "lab.measure", "want the probes"},
	})
	checkChanges(t, "g0b-not-started", []change{
		{"without probes", func(r *Run) { r.Lab.Measure = &Interval{r.Start, r.End} }, "lab.measure", "no probes"},
	})
}

func TestKernelState(t *testing.T) {
	k := func(r *Run) *KernelState { return &r.Lab.KernelState }
	rebooted := func(r *Run) { k(r).After[4].BootID = "0b1d" } // ua-1
	cleared := func(r *Run) {
		k(r).Declared.Tainted = 512
		for i := range k(r).Before {
			k(r).Before[i].Tainted = 512
		}
	}
	checkChanges(t, "g0b-baseline", []change{
		{"rebooted without a window", rebooted, "lab.maintenance", "boot-id-change"},
		{"rebooted with a window", func(r *Run) {
			rebooted(r)
			r.Lab.Maintenance = []Maintenance{{ID: "boot-ua-1", From: r.Start, To: r.End, Source: "boot-id-change",
				Record: "kernel-after", Detail: "boot ID of ua-1 changed"}}
			for i := range r.Judgments {
				r.Judgments[i].MaintenanceWindows = []ID{"boot-ua-1"}
			}
		}, "", ""},
		{"rebooted with a short window", func(r *Run) {
			rebooted(r)
			r.Lab.Maintenance = []Maintenance{{ID: "boot-ua-1", From: r.Start.Add(time.Second), To: r.End, Source: "boot-id-change",
				Record: "kernel-after", Detail: "boot ID of ua-1 changed"}}
		}, "lab.maintenance", "boot-id-change"},
		{"other release before", func(r *Run) { k(r).Before[0].Release = "6.12.118+deb13-amd64" }, "notStarted", "precondition/kernel-release"},
		{"release after differs from build.kernels", func(r *Run) { k(r).After[0].Release = "6.12.118+deb13-amd64" }, "lab.kernelState.after[0].release", "but build.kernels has 6.12.88+deb13-amd64"},
		{"tainted before", func(r *Run) { k(r).Before[0].Tainted = 512 }, "notStarted", "precondition/kernel-taint"},
		{"taint added", func(r *Run) { k(r).After[2].Tainted = 512 }, "lab.kernelState.taintAdded", "recomputed true"},
		{"taint added, recorded", func(r *Run) {
			k(r).After[2].Tainted, k(r).TaintAdded = 512, true
			n := []Reason{"execution/kernel-taint-added: 512 on worker-a"}
			r.Outcome.Holds, r.Outcome.NotCounted, r.Outcome.Reasons = false, n, n
		}, "", ""},
		// A taint bit that goes away during the run is not added.
		{"taint cleared", cleared, "", ""},
		{"taint cleared, recorded added", func(r *Run) { cleared(r); k(r).TaintAdded = true }, "lab.kernelState.taintAdded", "recomputed false"},
		{"rebooted with a window ending early", func(r *Run) {
			rebooted(r)
			r.Lab.Maintenance = []Maintenance{{ID: "boot-ua-1", From: r.Start, To: r.End.Add(-time.Second), Source: "boot-id-change",
				Record: "kernel-after", Detail: "boot ID of ua-1 changed"}}
		}, "lab.maintenance", "boot-id-change"},
		{"taint kept", func(r *Run) {
			k(r).Declared.Tainted, k(r).Before[2].Tainted, k(r).After[2].Tainted = 512, 512, 512
			for i := range k(r).Before {
				k(r).Before[i].Tainted, k(r).After[i].Tainted = 512, 512
			}
		}, "", ""},
		{"no after", func(r *Run) { k(r).After = nil }, "lab.kernelState.after", "want lab-host and the five lab VMs"},
		{"no lab host before", func(r *Run) { k(r).Before = k(r).Before[1:] }, "lab.kernelState.before", "want lab-host and the five lab VMs"},
		{"record kind", func(r *Run) { k(r).Before[0].Record = r.Captures[0].PCAP }, "lab.kernelState.before[0].record", "want kernel-state"},
	})
	checkChanges(t, "g0b-not-started", []change{
		{"taint added without readings after", func(r *Run) { k(r).TaintAdded = true }, "lab.kernelState.taintAdded", "no readings after"},
		{"tainted, not started", func(r *Run) {
			k(r).Before[0].Tainted = 512
			r.NotStarted = append(r.NotStarted, "precondition/kernel-taint: 512 on the lab host")
			r.Outcome.NotCounted, r.Outcome.Reasons = r.NotStarted, r.NotStarted
		}, "", ""},
	})
}

func TestMaintenanceWindows(t *testing.T) {
	// The window of g0b-t3-no-stop is a second from 42 s into the run.
	spanAt := func(from, to time.Duration) func(r *Run) {
		return func(r *Run) {
			j := &r.Judgments[0]
			j.EvidenceFrom, j.EvidenceTo = new(r.Start.Add(from)), new(r.Start.Add(to))
		}
	}
	const p = "judgments[0].maintenanceWindows"
	listed := func(r *Run) { r.Judgments[0].MaintenanceWindows = []ID{"steal-1"} }
	checkChanges(t, "g0b-t3-no-stop", []change{
		{"overlaps, not listed", spanAt(40*time.Second, 50*time.Second), p, "recomputed [steal-1]"},
		{"overlaps, listed", func(r *Run) { spanAt(40*time.Second, 50*time.Second)(r); listed(r) }, "", ""},
		{"ends as the window starts", func(r *Run) { spanAt(30*time.Second, 42*time.Second)(r); listed(r) }, "", ""},
		{"ends before the window", func(r *Run) { spanAt(30*time.Second, 41*time.Second)(r); listed(r) }, p, "recomputed []"},
		{"starts as the window ends", func(r *Run) { spanAt(43*time.Second, 50*time.Second)(r); listed(r) }, "", ""},
		{"no span, listed", listed, p, "recomputed []"},
	})
}

func TestMonitorCoverage(t *testing.T) {
	const key = "observation-requirement/monitor-coverage"
	// Both judgments of lab-formal are pass, which maintenance could cause.
	voided := func(r *Run) {
		for i := range r.Judgments {
			r.Judgments[i].Result, r.Judgments[i].Reasons = "void", []Reason{key + ": steal-time lost at 08:01:10"}
		}
		*r.Verdict = Verdict{Value: "INVALID", Cause: "environment", Reasons: []Reason{key + ": steal-time lost at 08:01:10"}}
	}
	lost := func(r *Run) { r.Lab.Monitors[2].EndReason, r.Lab.Monitors[2].To = "lost", r.Start.Add(time.Minute) }
	checkChanges(t, "lab-formal", []change{
		{"lost, pass holds", lost, "judgments[0].result", key},
		{"lost, void", func(r *Run) { lost(r); voided(r) }, "", ""},
		{"ready late", func(r *Run) { r.Lab.Monitors[0].ReadyAt = new(r.Lab.Measure.From.Add(time.Second)) }, "judgments[0].result", key},
		{"a VM's journal read late", func(r *Run) { r.Lab.Monitors[1].Journals[5].CursorFromAt = r.Lab.Measure.From.Add(time.Second) }, "judgments[0].result", key},
		{"stopped late but covering", func(r *Run) { r.Lab.Monitors[0].To = r.Lab.Monitors[0].To.Add(time.Minute) }, "", ""},
		{"a VM's journal read before the end", func(r *Run) { r.Lab.Monitors[1].Journals[5].CursorToAt = r.Lab.Measure.To.Add(-time.Second) }, "judgments[0].result", key},
		{"a VM's journal missing", func(r *Run) { r.Lab.Monitors[1].Journals = r.Lab.Monitors[1].Journals[:5] }, "judgments[0].result", key},
		{"exited early after the end", func(r *Run) { r.Lab.Monitors[0].EndReason = "exited-early" }, "judgments[0].result", key},
		{"lost, packets fail", func(r *Run) {
			lost(r)
			voided(r)
			j := &r.Judgments[0]
			j.Kind, j.Result, j.Reasons, j.MaintenanceSensitive = "packets", "fail", []Reason{"content/foreign-source: x"}, false
			*r.Verdict = Verdict{Value: "FAIL", Cause: "unknown", Reasons: []Reason{"content/foreign-source: x"}}
		}, "", ""},
	})
}
