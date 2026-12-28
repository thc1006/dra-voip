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

import "slices"

// kernelState checks the kernels of a lab run against what the batch
// declares. A taint or a release other than declared
// keeps the run from starting; a boot ID that changed makes the whole
// run a maintenance window; taintAdded is recomputed.
func (c *checker) kernelState(r *Run) {
	l := r.Lab
	if l == nil {
		return
	}
	k := l.KernelState
	release := map[Name]string{}
	var hosts []Name
	for _, d := range k.Declared.Releases {
		release[d.Host] = d.Release
		hosts = append(hosts, d.Host)
	}
	c.machines(r, "lab.kernelState.declared.releases", hosts)
	reasons := setOf(r.NotStarted, reasonKey)
	need := func(key, why string) {
		if !reasons[key] {
			c.add("notStarted", "lacks %s, but %s", key, why)
		}
	}
	// build.kernels records the same release; the two must agree.
	built := map[Name]string{}
	for _, kn := range r.Build.Kernels {
		built[kn.Host] = kn.Release
	}
	agrees := func(path string, kr KernelReading) {
		if rel, ok := built[kr.Host]; ok && kr.Release != rel {
			c.add(join(path, "release"), "is %s, but build.kernels has %s", kr.Release, rel)
		}
	}
	before := map[Name]KernelReading{}
	hosts = nil
	for i, b := range k.Before {
		before[b.Host], hosts = b, append(hosts, b.Host)
		c.fileRef(r, join(index("lab.kernelState.before", i), "record"), b.Record, "kernel-state")
		agrees(index("lab.kernelState.before", i), b)
		if b.Tainted != k.Declared.Tainted {
			need("precondition/kernel-taint", string(b.Host)+" is tainted otherwise than declared")
		}
		if b.Release != release[b.Host] {
			need("precondition/kernel-release", string(b.Host)+" runs another release than declared")
		}
	}
	c.machines(r, "lab.kernelState.before", hosts)
	if len(k.After) == 0 && len(r.NotStarted) > 0 {
		if k.TaintAdded {
			c.add("lab.kernelState.taintAdded", "is true, but there are no readings after")
		}
		return
	}
	hosts = nil
	added, rebooted := false, false
	for i, a := range k.After {
		hosts = append(hosts, a.Host)
		c.fileRef(r, join(index("lab.kernelState.after", i), "record"), a.Record, "kernel-state")
		agrees(index("lab.kernelState.after", i), a)
		if b, ok := before[a.Host]; ok {
			added = added || a.Tainted&^b.Tainted != 0
			rebooted = rebooted || a.BootID != b.BootID
		}
	}
	c.machines(r, "lab.kernelState.after", hosts)
	if k.TaintAdded != added {
		c.add("lab.kernelState.taintAdded", "is %v, recomputed %v", k.TaintAdded, added)
	}
	whole := func(m Maintenance) bool {
		return m.Source == "boot-id-change" && m.From.Equal(r.Start) && m.To.Equal(r.End)
	}
	if rebooted && !slices.ContainsFunc(l.Maintenance, whole) {
		c.add("lab.maintenance", "lacks a boot-id-change window over the whole run, but a boot ID changed")
	}
}
