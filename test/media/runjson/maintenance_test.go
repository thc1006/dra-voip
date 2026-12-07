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
