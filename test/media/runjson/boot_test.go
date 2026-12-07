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

import "testing"

func TestBootBaseline(t *testing.T) {
	const reason = "precondition/boot-files: ua-1 differs from the baseline"
	boot := func(r *Run) *VMBoot { return r.Build.Kernels[1].Boot }
	cases := []struct {
		name string
		mod  func(r *Run)
	}{
		{"kernel hash", func(r *Run) { boot(r).KernelSHA256 = "f" + boot(r).KernelSHA256[1:] }},
		{"initrd hash", func(r *Run) { boot(r).InitrdSHA256 = "f" + boot(r).InitrdSHA256[1:] }},
		{"kernel path", func(r *Run) { boot(r).KernelPath += ".old" }},
		{"cmdline with a space", func(r *Run) { boot(r).Cmdline += " " }},
		{"/proc/cmdline", func(r *Run) { boot(r).ProcCmdline += " quiet" }},
		{"release", func(r *Run) { r.Build.Kernels[1].Release = "6.12.58+deb13-cloud-amd64" }},
		{"initrd path", func(r *Run) { boot(r).InitrdPath += ".old" }},
	}
	var changes []change
	for _, tc := range cases {
		changes = append(changes,
			change{tc.name, tc.mod, "notStarted", "precondition/boot-files"},
			change{tc.name + ", not started", func(r *Run) { tc.mod(r); notStartedG0b(r, reason) }, "", ""})
	}
	changes = append(changes,
		change{"no baseline for a VM", func(r *Run) { r.Lab.Boot = r.Lab.Boot[1:] }, "lab.boot", "want the five lab VMs"},
		change{"no baseline", func(r *Run) { r.Lab.Boot = nil }, "lab.boot", "want the five lab VMs"},
		change{"VM without baseline", func(r *Run) {
			k := r.Build.Kernels[1]
			k.Host, k.Boot = "ua-3", new(*k.Boot)
			k.Boot.KernelSHA256 = "f" + k.Boot.KernelSHA256[1:]
			r.Build.Kernels = append(r.Build.Kernels, k)
		}, "build.kernels[4].host", "ua-3 has no boot baseline"},
		change{"reason while equal", func(r *Run) { notStartedG0b(r, reason) }, "notStarted", "boot files equal the baseline"},
		change{"relative path", func(r *Run) { r.Lab.Boot[0].KernelPath = "vmlinuz" }, "lab.boot[0].kernelPath", "absolute"},
		change{"no cmdline", func(r *Run) { r.Lab.Boot[0].Cmdline = "" }, "lab.boot[0].cmdline", "required"},
	)
	checkChanges(t, "g0b-baseline", changes)
}
