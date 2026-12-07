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
)

// labVMs are the five lab VMs.
var labVMs = []Name{"cp", "worker-a", "worker-b", "ua-1", "ua-2"}

// clocks checks the clock evidence of a G0b or lab run
// and that each pre-run gate that failed kept the run from starting.
func (c *checker) clocks(r *Run) {
	k := r.Clocks
	switch {
	case k == nil && r.libvirt():
		c.add("clocks", "is required in %s", r.Environment)
	case k != nil && !r.libvirt():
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
		if !slices.Contains(labVMs, vm) {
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
				if slices.Contains(labVMs, n) {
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
		want := KernelRole("vm")
		if s.Host == "lab-host" {
			want = "lab-host"
		}
		if s.Role != want {
			c.add(join(index("clocks.clocksource", i), "role"), "is %s, want %s", s.Role, want)
		}
		if s.Value != "kvm-clock" {
			need("precondition/clocksource", string(s.Host)+" uses "+s.Value)
		}
	}
	hosts("clocks.clocksource", names, slices.Sorted(slices.Values(append([]Name{"lab-host"}, set...))), "lab-host and the set")
	names = nil
	for i, p := range k.Probes {
		names = append(names, p.VM)
		c.fileRef(r, join(index("clocks.probes", i), "file"), p.File, "clock-probes")
	}
	if len(k.Probes) > 0 || len(r.NotStarted) == 0 {
		hosts("clocks.probes", names, set, "the set")
	}
}
