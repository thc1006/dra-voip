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
	"path"
	"slices"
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
	if want := slices.Sorted(slices.Values(labVMs)); !slices.Equal(slices.Sorted(slices.Values(vms)), want) {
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
