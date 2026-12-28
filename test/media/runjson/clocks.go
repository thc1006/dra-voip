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
	"maps"
	"slices"
	"strings"
	"time"
)

// labVMs are the five lab VMs.
var labVMs = []Name{"cp", "worker-a", "worker-b", "ua-1", "ua-2"}

// vms are r's lab VMs: labVMs, with worker-c in place of worker-a when
// lab.boot names worker-c, D13's new machine.
func (r *Run) vms() []Name {
	vms := slices.Clone(labVMs)
	if r.Lab != nil && slices.ContainsFunc(r.Lab.Boot, func(b BootBaseline) bool { return b.VM == "worker-c" }) {
		vms[slices.Index(vms, "worker-a")] = "worker-c"
	}
	return vms
}

// clocks checks the clock evidence of a G0b or lab run
// and that each pre-run gate that failed kept the run from starting.
func (c *checker) clocks(r *Run) {
	k := r.Clocks
	switch {
	case k == nil && r.Libvirt():
		c.add("clocks", "is required in %s", r.Environment)
	case k != nil && !r.Libvirt():
		c.add("clocks", "is only for g0b and lab runs")
	}
	if k == nil {
		return
	}
	if !(k.R > 0 && k.R <= 1) {
		c.add("clocks.r", "is %v, want more than 0 to 1", k.R)
	}
	if !(k.LimitMs > 0) {
		c.add("clocks.limitMs", "is %v, want a positive limit", k.LimitMs)
	}
	if len(k.Set) == 0 {
		c.add("clocks.set", "needs at least one VM")
	}
	unique(c, "clocks.set", k.Set)
	for i, vm := range k.Set {
		if !slices.Contains(r.vms(), vm) {
			c.add(index("clocks.set", i), "%s is not a lab VM", vm)
		}
	}
	set := slices.Sorted(slices.Values(k.Set))
	// The design fixes the clock set of G0b, which has no run plan: the VMs of
	// the UAs, and for each relay a run stops, its worker and the VM whose
	// clock times the stop. A run that did not start has neither.
	if r.Environment == "g0b" && len(r.NotStarted) == 0 {
		want := map[Name]bool{}
		for _, ua := range r.UAs {
			want[ua.Host] = true
		}
		for _, in := range r.Injections {
			if in.Kind != "stop-relay" {
				continue
			}
			_, vm, _ := strings.Cut(in.Clock, "@")
			for _, n := range []Name{in.Host, Name(vm)} {
				if slices.Contains(r.vms(), n) {
					want[n] = true
				}
			}
		}
		if w := slices.Sorted(maps.Keys(want)); !slices.Equal(set, w) {
			c.add("clocks.set", "is %v, want %v, the hosts of the UAs and of each stopped relay", set, w)
		}
	}
	hosts := func(path string, got []Name, want []Name, what string) {
		if !slices.Equal(slices.Sorted(slices.Values(got)), want) {
			c.add(path, "are for %v, want %s, %v", got, what, want)
		}
	}
	var names []Name
	reasons := setOf(r.NotStarted, reasonKey)
	need := func(key, why string) {
		if !reasons[key] {
			c.add("notStarted", "lacks %s, but %s", key, why)
		}
	}
	for i, s := range k.Clocksource {
		names = append(names, s.Host)
		role, source := KernelRole("vm"), "kvm-clock"
		if s.Host == "lab-host" {
			role = "lab-host"
			if p := r.Build.Platform; p != nil && p.BareMetal {
				source = "tsc"
			}
		}
		if s.Role != role {
			c.add(join(index("clocks.clocksource", i), "role"), "is %s, want %s", s.Role, role)
		}
		if s.Value != source {
			need("precondition/clocksource", string(s.Host)+" uses "+s.Value)
		}
	}
	hosts("clocks.clocksource", names, slices.Sorted(slices.Values(append([]Name{"lab-host"}, set...))), "lab-host and the set")
	names = nil
	for i, p := range k.Probes {
		names = append(names, p.VM)
		c.probes(r, index("clocks.probes", i), p, need)
	}
	if len(k.Probes) > 0 || len(r.NotStarted) == 0 {
		hosts("clocks.probes", names, set, "the set")
	}
	c.coverage(r, slices.Sorted(slices.Values(append([]Name{"lab-host"}, set...))))
}

// coverage checks the chronyd journals and the domain events. A journal
// or the events that do not cover the probes, or a machine that rebooted,
// void the judgments that compare its clock; they leave the file valid, so
// that the evidence of such a run is written.
func (c *checker) coverage(r *Run, machines []Name) {
	k := r.Clocks
	var names []Name
	for i, ch := range k.Chronyd {
		p := index("clocks.chronyd", i)
		names = append(names, ch.Host)
		c.fileRef(r, join(p, "log"), ch.Log, "chronyd-log")
		for _, f := range []struct{ name, v string }{
			{"cursorFrom", ch.CursorFrom}, {"cursorTo", ch.CursorTo}, {"bootIDFrom", ch.BootIDFrom}, {"bootIDTo", ch.BootIDTo},
		} {
			if f.v == "" {
				c.add(join(p, f.name), "is required")
			}
		}
	}
	if len(k.Chronyd) > 0 || len(r.NotStarted) == 0 {
		if !slices.Equal(slices.Sorted(slices.Values(names)), machines) {
			c.add("clocks.chronyd", "are for %v, want lab-host and the set, %v", names, machines)
		}
	}
	if ev := k.DomainEvents; ev == nil {
		if len(r.NotStarted) == 0 {
			c.add("clocks.domainEvents", "is required for a run that started")
		}
	} else {
		c.fileRef(r, "clocks.domainEvents.file", ev.File, "domain-events")
		if ev.Count < 0 {
			c.add("clocks.domainEvents.count", "is negative")
		}
	}
	for i, id := range k.Tracking {
		c.fileRef(r, index("clocks.tracking", i), id, "chrony-tracking")
	}
}

// probes checks the probes of one VM.
func (c *checker) probes(r *Run, path string, p Probes, need func(key, why string)) {
	c.fileRef(r, join(path, "file"), p.File, "clock-probes")
	for _, f := range []struct {
		name string
		n    int
	}{{"count", p.Count}, {"lost", p.Lost}, {"gaps", p.Gaps}, {"emptyIntersections", p.EmptyIntersections}, {"uncoveredReadings", p.UncoveredReadings}} {
		if f.n < 0 {
			c.add(join(path, f.name), "is negative")
		}
	}
	if p.Lost > p.Count {
		c.add(join(path, "lost"), "is %d, over count %d", p.Lost, p.Count)
	}
	pre := p.PreRun
	if pre.To.Sub(pre.From) < 10*time.Second {
		c.add(join(path, "preRun.to"), "is %v after preRun.from, under 10 s", pre.To.Sub(pre.From))
	}
	// The warmup probes come first.
	if p.FirstAt.After(pre.From) {
		c.add(join(path, "firstAt"), "is after preRun.from")
	}
	if p.LastAt.Before(pre.To) {
		c.add(join(path, "lastAt"), "is before preRun.to")
	}
	if pre.WarmupT1 != nil && !pre.WarmupT1.Before(pre.From) {
		c.add(join(path, "preRun.warmupT1"), "is not before preRun.from")
	}
	if pre.WarmupT1 == nil || pre.WarmupT1.Before(pre.From.Add(-50*time.Millisecond)) {
		need("observation-requirement/probe-coverage", string(p.VM)+" has no answered probe within 50 ms before the pre-run window")
	}
	if pre.EpsilonMs > r.Clocks.LimitMs {
		need("declared-limit/epsilon-rel", string(p.VM)+" is over the limit before the run")
	}
	switch started := len(r.NotStarted) == 0; {
	case !started && (p.LastReadingAt != nil || p.MaxEpsilonMs != nil):
		c.add(join(path, "lastReadingAt"), "and maxEpsilonMs must be null for a run that did not start (notStarted)")
	case started && !r.failed("run") && (p.LastReadingAt == nil || p.MaxEpsilonMs == nil):
		c.add(join(path, "lastReadingAt"), "and maxEpsilonMs are required for a run that started")
	}
	// A missing final count, a changed identity or a gap counts as a
	// step. The host's count starts at 0, since the probe arms its timer
	// before the first probe.
	s := p.Steps
	step := s.HostFirst != 0 || s.HostFirst != s.HostLast || s.VMFirst != s.VMLast ||
		!p.FinalReported || p.IdentityChanged || p.Gaps > 0
	if p.StepHappened != step {
		c.add(join(path, "stepHappened"), "is %v, recomputed %v", p.StepHappened, step)
	}
}
