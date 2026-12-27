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
	"math"
	"path"
	"regexp"
	"slices"
	"time"
)

// bootBaseline checks the boot baseline of the lab VMs and that a VM that
// booted otherwise kept the run from starting.
// That holds in a trusted lab only: it does not catch a file swapped after
// the check and before QEMU reads it, nor another build with the same
// release and command line.
func (c *checker) bootBaseline(r *Run) {
	l := r.Lab
	if l == nil {
		return
	}
	var vms []Name
	base := map[Name]BootBaseline{}
	for i, b := range l.Boot {
		p := index("lab.boot", i)
		vms = append(vms, b.VM)
		base[b.VM] = b
		for _, f := range []struct{ name, v string }{
			{"cmdline", b.Cmdline}, {"release", b.Release}, {"procCmdline", b.ProcCmdline},
		} {
			if f.v == "" {
				c.add(join(p, f.name), "is required")
			}
		}
		for _, f := range []struct{ name, v string }{{"kernelPath", b.KernelPath}, {"initrdPath", b.InitrdPath}} {
			if !path.IsAbs(f.v) {
				c.add(join(p, f.name), "%q is not absolute", f.v)
			}
		}
	}
	if want := slices.Sorted(slices.Values(r.vms())); !slices.Equal(slices.Sorted(slices.Values(vms)), want) {
		c.add("lab.boot", "are for %v, want the five lab VMs, %v", vms, want)
	}
	differs := false
	for i, k := range r.Build.Kernels {
		b, ok := base[k.Host]
		switch {
		case k.Boot == nil: // not a VM; platform requires boot of each VM
			continue
		case !ok:
			c.add(join(index("build.kernels", i), "host"), "%s has no boot baseline in lab.boot", k.Host)
			continue
		}
		for _, f := range []struct{ got, want string }{
			{k.Boot.KernelPath, b.KernelPath}, {k.Boot.InitrdPath, b.InitrdPath}, {k.Boot.Cmdline, b.Cmdline},
			{string(k.Boot.KernelSHA256), string(b.KernelSHA256)}, {string(k.Boot.InitrdSHA256), string(b.InitrdSHA256)},
			{k.Release, b.Release}, {k.Boot.ProcCmdline, b.ProcCmdline},
		} {
			differs = differs || f.got != f.want
		}
	}
	switch reason := setOf(r.NotStarted, reasonKey)["precondition/boot-files"]; {
	case differs && !reason:
		c.add("notStarted", "lacks precondition/boot-files, but a VM booted otherwise than its baseline")
	case !differs && reason:
		c.add("notStarted", "has precondition/boot-files, but the boot files equal the baseline")
	}
}

// refID is a chrony reference ID as chronyc -c prints it.
var refID = regexp.MustCompile(`^[0-9A-F]{8}$`)

// convergence checks the wait for chrony on each VM of the clock set and
// recomputes whether it converged. A VM that did not
// converge waited to the limit and kept the run from starting; the probes
// start only after the wait.
func (c *checker) convergence(r *Run) {
	k := r.Clocks
	if k == nil {
		return
	}
	cv := k.Convergence
	if cv == nil {
		if len(r.NotStarted) == 0 {
			c.add("clocks.convergence", "is required for a run that started")
		}
		return
	}
	pr := cv.Params
	if !refID.MatchString(pr.RefID) {
		c.add("clocks.convergence.params.refID", "%q is not eight upper-case hex digits", pr.RefID)
	}
	if pr.Leap == "" {
		c.add("clocks.convergence.params.leap", "is required")
	}
	for _, f := range []struct {
		name string
		v    float64
	}{{"maxSkewPpm", pr.MaxSkewPpm}, {"maxSystemTimeS", pr.MaxSystemTimeS}, {"intervalS", pr.IntervalS}, {"maxWaitS", pr.MaxWaitS}} {
		if !(f.v > 0) {
			c.add(join("clocks.convergence.params", f.name), "is %v, want a positive value", f.v)
		}
	}
	maxWait := time.Duration(pr.MaxWaitS * float64(time.Second))
	minWait := maxWait - time.Duration(pr.IntervalS*float64(time.Second))
	waitTo := map[Name]time.Time{}
	var vms []Name
	for i, v := range cv.VMs {
		p := index("clocks.convergence.vms", i)
		vms = append(vms, v.VM)
		waitTo[v.VM] = v.WaitTo
		c.fileRef(r, join(p, "samples"), v.Samples, "chrony-tracking")
		l := v.Last
		// As in clock.Converged, NaN does not converge.
		ok := l.RefID == pr.RefID && l.Leap == pr.Leap && l.SkewPpm <= pr.MaxSkewPpm && math.Abs(l.SystemTimeS) <= pr.MaxSystemTimeS
		if v.Converged != ok {
			c.add(join(p, "converged"), "is %v, recomputed %v", v.Converged, ok)
		}
		switch wait := v.WaitTo.Sub(v.WaitFrom); {
		case wait < 0:
			c.add(join(p, "waitTo"), "is before waitFrom")
		case v.Converged && wait > maxWait:
			c.add(join(p, "waitTo"), "is %v after waitFrom, over maxWaitS", wait)
		case !v.Converged && wait < minWait:
			c.add(join(p, "waitTo"), "gave up after %v, before %v", wait, minWait)
		}
		if !v.Converged && !setOf(r.NotStarted, reasonKey)["declared-limit/chrony-convergence"] {
			c.add("notStarted", "lacks declared-limit/chrony-convergence, but %s did not converge", v.VM)
		}
	}
	if len(cv.VMs) > 0 || len(r.NotStarted) == 0 {
		if want := slices.Sorted(slices.Values(k.Set)); !slices.Equal(slices.Sorted(slices.Values(vms)), want) {
			c.add("clocks.convergence.vms", "are for %v, want the set, %v", vms, want)
		}
	}
	for i, p := range k.Probes {
		if to, ok := waitTo[p.VM]; ok && p.FirstAt.Before(to) {
			c.add(join(index("clocks.probes", i), "firstAt"), "is before chrony converged on %s", p.VM)
		}
	}
}
