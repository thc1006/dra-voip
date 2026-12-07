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

package clock_test

import (
	"errors"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/thc1006/dra-voip/test/media/clock"
)

// steady is a record in which nothing changes: probes 0 to 3 with 2 lost,
// 3 VM steps throughout and a final line that agrees.
func steady() clock.Record {
	a := clock.Identity{BootID: "a", PID: 97, Start: 1530}
	return clock.Record{
		Host: clock.Identity{BootID: "h", PID: 812, Start: 4410},
		Probes: []clock.Probe{
			{Seq: 0, T1: 1, T2: 2, T3: 3, T4: 4, StepsVM: 3, VM: a},
			{Seq: 1, T1: 5, T2: 6, T3: 7, T4: 8, StepsVM: 3, VM: a},
			{Seq: 2, T1: 9, Lost: true},
			{Seq: 3, T1: 13, T2: 14, T3: 15, T4: 16, StepsVM: 3, VM: a},
		},
		Final: &clock.Final{StepsVM: 3, VM: a},
	}
}

// TestStepHappened changes one thing at a time; each change must count as a
// step, with a reason of its own.
func TestStepHappened(t *testing.T) {
	seen := map[string]string{}
	for _, tc := range []struct {
		name   string
		change func(*clock.Record)
	}{
		{"unchanged", func(*clock.Record) {}},
		{"vm steps 3 to 4", func(r *clock.Record) { r.Probes[3].StepsVM = 4; r.Final.StepsVM = 4 }},
		{"host steps on a lost line", func(r *clock.Record) { r.Probes[2].StepsHost = 1 }},
		{"final-missing", func(r *clock.Record) { r.Final = &clock.Final{Missing: true} }},
		{"no final line", func(r *clock.Record) { r.Final = nil }},
		{"final pid", func(r *clock.Record) { r.Final.VM.PID = 98 }},
		{"boot ID between probes", func(r *clock.Record) {
			r.Probes[3].VM.BootID = "b"
			r.Final.VM.BootID = "b"
		}},
		{"gap", func(r *clock.Record) { r.Gaps = 1 }},
	} {
		rec := steady()
		tc.change(&rec)
		got, why := clock.StepHappened(rec)
		if want := tc.name != "unchanged"; got != want || (why != "") != want {
			t.Errorf("%s: got %v %q, want %v", tc.name, got, why, want)
		}
		if other, ok := seen[why]; ok {
			t.Errorf("%s and %s both give %q", tc.name, other, why)
		}
		seen[why] = tc.name
	}
}

func TestStepHappenedHostFromZero(t *testing.T) {
	// probe arms its timer at the start, so a host count of 1 from the
	// first probe on is a set before that probe.
	rec := steady()
	for i := range rec.Probes {
		rec.Probes[i].StepsHost = 1
	}
	rec.Final.StepsHost = 1
	if got, why := clock.StepHappened(rec); !got || why != "host steps 0 to 1" {
		t.Errorf("got %v %q, want true and host steps 0 to 1", got, why)
	}
	// The VM's count may start above 0: chronyd can step its clock at boot.
	if got, why := clock.StepHappened(steady()); got {
		t.Errorf("got %v %q for VM steps 3 throughout", got, why)
	}
}

func TestStepped(t *testing.T) {
	const quiet = "2026-12-05T10:00:00.000000+00:00 lab chronyd[611]: Selected source 10.78.0.1\n"
	const step = "2026-12-05T10:00:03.000000+00:00 lab chronyd[611]: System clock was stepped by -0.512000 seconds\n"
	const at = "2026-12-05T10:00:03.000000+00:00 lab chronyd[611]: "
	for _, tc := range []struct {
		log  string
		want bool
	}{
		{quiet, false},
		{quiet + step + quiet, true},
		{at + "System clock was stepped for leap second\n", true},
		{at + "System's initial offset : 2.000000 seconds slow of true (step)\n", true},
		{at + "System clock wrong by 2.000000 seconds (step)\n", true},
		{at + "System time set from RTC\n", true},
		{at + "Forward time jump detected!\n", true},
		{at + "Backward time jump detected!\n", true},
		{`{"MESSAGE":"System clock wrong by -2.000000 seconds (step)"}` + "\n", true},
		// Slews, a large offset only logged, and a step of the RTC.
		{at + "System's initial offset : 0.010000 seconds fast of true (slew)\n", false},
		{at + "System clock wrong by 0.200000 seconds (ignored)\n", false},
		{at + "System clock wrong by 2.000000 seconds\n", false},
		{at + "RTC wrong by 2.000 seconds (step)\n", false},
	} {
		got, err := clock.Stepped(strings.NewReader(tc.log))
		if err != nil || got != tc.want {
			t.Errorf("Stepped(%q) = %v, %v, want %v", tc.log, got, err, tc.want)
		}
	}
	errRead := errors.New("read failed")
	if _, err := clock.Stepped(iotest.ErrReader(errRead)); !errors.Is(err, errRead) {
		t.Errorf("got %v for a failed read", err)
	}
}
