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
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/clock"
)

const base = int64(1_796_000_000_000_000_000)

// steadyRecord is 60 probes 10 ms apart from base. The VM's clock is 0.5 ms
// ahead, the probe takes 0.5 ms each way and the VM answers in 0.1 ms, so
// every probe bounds theta to [-0.1, 1.0] ms. The VM has stepped 3 times.
func steadyRecord() clock.Record {
	vm := clock.Identity{BootID: "b", PID: 97, Start: 1530}
	rec := clock.Record{Host: clock.Identity{BootID: "h", PID: 812, Start: 4410},
		Final: &clock.Final{StepsHost: 1, StepsVM: 3, VM: vm}}
	for k := range int64(60) {
		t1 := base + k*10e6
		rec.Probes = append(rec.Probes, clock.Probe{Seq: k, T1: t1, T2: t1 + 1e6, T3: t1 + 1.1e6, T4: t1 + 1.2e6,
			StepsHost: 1, StepsVM: 3, VM: vm})
	}
	return rec
}

// steadyInput probes probes 5 to 15 before the run and maps a reading 5 ms
// after the T2 of each of probes 30 to 32 and one at probe 33's T2.
func steadyInput() clock.SummaryInput {
	var readings []int64
	for k := range int64(3) {
		readings = append(readings, base+(30+k)*10e6+6e6)
	}
	readings = append(readings, base+331e6)
	return clock.SummaryInput{PreRunFrom: base + 50e6, PreRunTo: base + 150e6, Readings: readings,
		R: 0.25, LimitMs: 20, Clocksource: "kvm-clock"}
}

// TestSummaryClean works the numbers by hand. At a probe's own T2, the
// bounds are [-0.125, 1.0] ms. At a reading 5 ms after one probe's T2 and
// before the next's, both probes give an upper bound of 1.0 + 0.25*5 ms and
// the earlier a lower bound of -0.1 - 0.25*4.9 ms.
func TestSummaryClean(t *testing.T) {
	got := clock.Summarize(steadyRecord(), steadyInput())
	want := clock.Summary{Count: 60, FirstAt: base, LastAt: base + 590e6, WarmupT1: new(base + 40e6),
		PreRunEpsilonMs: 1.0, LastT2: base + 591e6, LastReadingAt: new(base + 331e6), MaxEpsilonMs: 2.25,
		Feasible: true, Steps: clock.Steps{HostFirst: 1, HostLast: 1, VMFirst: 3, VMLast: 3},
		FinalReported: true, LimitMs: 20}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

var reasonRE = regexp.MustCompile(`^(derivation|environment-assumption|sample-tolerance|acceptance-limit|observation-requirement|declared-limit|precondition|execution|maintenance|content)/[a-z0-9][a-z0-9-]*: .+`)

// find returns the reasons that start with prefix and checks every reason's
// form, category/item: description.
func find(t *testing.T, reasons []string, prefix string) []string {
	t.Helper()
	var got []string
	for _, r := range reasons {
		if !reasonRE.MatchString(r) {
			t.Errorf("reason %q is not category/item: description", r)
		}
		if strings.HasPrefix(r, prefix) {
			got = append(got, r)
		}
	}
	return got
}

// TestSummaryGates breaks one gate at a time. A run that does not start maps
// no readings.
func TestSummaryGates(t *testing.T) {
	seen := map[string]string{}
	for _, tc := range []struct {
		name   string
		change func(*clock.Record, *clock.SummaryInput)
		reason string
	}{
		{"tsc", func(_ *clock.Record, in *clock.SummaryInput) { in.Clocksource = "tsc" }, "precondition/clocksource"},
		{"pre-run epsilon 21 ms", func(r *clock.Record, _ *clock.SummaryInput) {
			for i := range r.Probes {
				r.Probes[i].T2 += 20e6
				r.Probes[i].T3 += 20e6
			}
		}, "declared-limit/epsilon-rel"},
		{"no warm-up within 50 ms", func(r *clock.Record, _ *clock.SummaryInput) {
			p := &r.Probes[0]
			p.T1, p.T2, p.T3, p.T4 = p.T1-1e6, p.T2-1e6, p.T3-1e6, p.T4-1e6
			for k := 1; k < 5; k++ {
				r.Probes[k] = clock.Probe{Seq: int64(k), T1: r.Probes[k].T1, StepsHost: 1, Lost: true}
			}
		}, "observation-requirement/probe-coverage"},
	} {
		rec, in := steadyRecord(), steadyInput()
		in.Readings = nil
		tc.change(&rec, &in)
		s := clock.Summarize(rec, in)
		got := find(t, s.NotStart, tc.reason)
		if len(got) != 1 || len(s.NotStart) != 1 {
			t.Errorf("%s: not starting for %q, want one %s", tc.name, s.NotStart, tc.reason)
			continue
		}
		if other, ok := seen[got[0]]; ok {
			t.Errorf("%s and %s both give %q", tc.name, other, got[0])
		}
		seen[got[0]] = tc.name
	}
}

// TestSummaryVoid breaks one assumption at a time during the run.
func TestSummaryVoid(t *testing.T) {
	early := func(k int) func(*clock.Record, *clock.SummaryInput) {
		return func(r *clock.Record, _ *clock.SummaryInput) { r.Probes[k].T4 = r.Probes[k].T3 - 5e6 }
	}
	seen := map[string]string{}
	for _, tc := range []struct {
		name   string
		change func(*clock.Record, *clock.SummaryInput)
		reason string
	}{
		{"vm steps 3 to 4", func(r *clock.Record, _ *clock.SummaryInput) {
			for k := 40; k < len(r.Probes); k++ {
				r.Probes[k].StepsVM = 4
			}
			r.Final.StepsVM = 4
		}, "environment-assumption/clock-step"},
		{"a reply before it was sent, away from the readings", early(50), "environment-assumption/clock-infeasible"},
		{"a reply before it was sent, at a reading", early(31), "environment-assumption/clock-empty"},
		{"epsilon 25 ms", func(r *clock.Record, _ *clock.SummaryInput) {
			for k := 22; k <= 40; k++ {
				r.Probes[k] = clock.Probe{Seq: int64(k), T1: r.Probes[k].T1, StepsHost: 1, Lost: true}
			}
		}, "declared-limit/epsilon-rel"},
		{"chronyd stepped", func(_ *clock.Record, in *clock.SummaryInput) { in.ChronydStepped = true }, "environment-assumption/clock-step"},
		{"a domain event", func(_ *clock.Record, in *clock.SummaryInput) { in.DomainEvents = 1 }, "environment-assumption/domain-event"},
		{"probes end 50 ms after the last reading", func(_ *clock.Record, in *clock.SummaryInput) {
			in.Readings = append(in.Readings, base+541e6)
		}, "observation-requirement/probe-coverage"},
		{"a reading before the first probe", func(_ *clock.Record, in *clock.SummaryInput) {
			in.Readings = append(in.Readings, base-10e6)
		}, "observation-requirement/probe-coverage"},
		{"vm program restarted", func(r *clock.Record, _ *clock.SummaryInput) {
			for k := 40; k < len(r.Probes); k++ {
				r.Probes[k].VM.PID = 98
			}
			r.Final.VM.PID = 98
		}, "environment-assumption/clock-step"},
	} {
		rec, in := steadyRecord(), steadyInput()
		tc.change(&rec, &in)
		s := clock.Summarize(rec, in)
		t.Logf("%s: %q", tc.name, s.Void)
		got := find(t, s.Void, tc.reason)
		if len(got) != 1 || len(s.NotStart) != 0 || !reflect.DeepEqual(s.Void, s.VoidReasons()) {
			t.Errorf("%s: void %q, not starting %q; want one %s", tc.name, s.Void, s.NotStart, tc.reason)
			continue
		}
		if other, ok := seen[got[0]]; ok {
			t.Errorf("%s and %s both give %q", tc.name, other, got[0])
		}
		seen[got[0]] = tc.name
	}

	rec := steadyRecord()
	rec.Final.VM.PID = 98
	if s := clock.Summarize(rec, steadyInput()); !s.IdentityChanged || !s.StepHappened {
		t.Errorf("a new vm program in the final line: identity changed %v, step %v", s.IdentityChanged, s.StepHappened)
	}
}
