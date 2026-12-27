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
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// rename gives VM from the name to all over r.
func rename(t *testing.T, r *Run, from, to string) {
	b, err := json.Marshal(r)
	if err == nil {
		*r = Run{}
		err = json.Unmarshal([]byte(strings.ReplaceAll(string(b), from, to)), r)
	}
	if err != nil {
		t.Fatal(err)
	}
}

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
		{"release", func(r *Run) {
			// ua-1 runs another release, as its kernel state and the batch say.
			const rel = "6.12.58+deb13-cloud-amd64"
			r.Build.Kernels[1].Release = rel
			ks := &r.Lab.KernelState
			for _, list := range [][]KernelReading{ks.Before, ks.After} {
				for i := range list {
					if list[i].Host == "ua-1" {
						list[i].Release = rel
					}
				}
			}
			for i := range ks.Declared.Releases {
				if ks.Declared.Releases[i].Host == "ua-1" {
					ks.Declared.Releases[i].Release = rel
				}
			}
		}},
		{"initrd path", func(r *Run) { boot(r).InitrdPath += ".old" }},
	}
	var changes []change
	for _, tc := range cases {
		changes = append(changes,
			change{tc.name, tc.mod, "notStarted", "precondition/boot-files"},
			change{tc.name + ", not started", func(r *Run) { tc.mod(r); notStartedG0b(r, reason) }, "", ""})
	}
	changes = append(changes,
		change{"worker-c for worker-a", func(r *Run) { rename(t, r, "worker-a", "worker-c") }, "", ""},
		change{"worker-c for worker-b", func(r *Run) { rename(t, r, "worker-b", "worker-c") }, "lab.boot", "want the five lab VMs"},
		change{"worker-c in lab.boot alone", func(r *Run) {
			r.Lab.Boot[slices.IndexFunc(r.Lab.Boot, func(b BootBaseline) bool { return b.VM == "worker-a" })].VM = "worker-c"
		}, "lab.stealTime", "want lab-host and the five lab VMs"},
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

func vmConv(r *Run) *VMConvergence { return &r.Clocks.Convergence.VMs[0] }

func TestConvergedRecomputed(t *testing.T) {
	const path = "clocks.convergence.vms[0].converged"
	checkChanges(t, "g0b-baseline", []change{
		{"skew 2.0", func(r *Run) { vmConv(r).Last.SkewPpm = 2.0 }, "", ""},
		{"skew 2.01", func(r *Run) { vmConv(r).Last.SkewPpm = 2.01 }, path, "recomputed false"},
		{"system time -0.0011", func(r *Run) { vmConv(r).Last.SystemTimeS = -0.0011 }, path, "recomputed false"},
		{"system time -0.001", func(r *Run) { vmConv(r).Last.SystemTimeS = -0.001 }, "", ""},
		{"loopback reference", func(r *Run) { vmConv(r).Last.RefID = "7F7F0101" }, path, "recomputed false"},
		{"leap second pending", func(r *Run) { vmConv(r).Last.Leap = "Insert second" }, path, "recomputed false"},
		{"converged recorded false", func(r *Run) { vmConv(r).Converged = false }, path, "recomputed true"},
	})
}

func TestConvergenceGate(t *testing.T) {
	const reason = "declared-limit/chrony-convergence: ua-1 did not converge in 900 s"
	gaveUp := func(r *Run, wait time.Duration) {
		v := vmConv(r)
		v.Last.SkewPpm, v.Converged = 3, false
		v.WaitTo = v.WaitFrom.Add(wait)
		r.Clocks.Probes, r.Lab.Measure = nil, nil // they start after the wait
	}
	checkChanges(t, "g0b-baseline", []change{
		{"not converged", func(r *Run) { gaveUp(r, 890*time.Second) }, "notStarted", "declared-limit/chrony-convergence"},
		{"not converged after 300 s", func(r *Run) { gaveUp(r, 300*time.Second); notStartedG0b(r, reason) }, "clocks.convergence.vms[0].waitTo", "gave up after 5m0s"},
		{"not converged after 890 s", func(r *Run) { gaveUp(r, 890*time.Second); notStartedG0b(r, reason) }, "", ""},
		{"converged after 960 s", func(r *Run) { vmConv(r).WaitTo = vmConv(r).WaitFrom.Add(960 * time.Second) }, "clocks.convergence.vms[0].waitTo", "over maxWaitS"},
		{"waited backwards", func(r *Run) { vmConv(r).WaitTo = vmConv(r).WaitFrom.Add(-time.Second) }, "clocks.convergence.vms[0].waitTo", "before waitFrom"},
		{"another VM", func(r *Run) { vmConv(r).VM = "cp" }, "clocks.convergence.vms", "want the set"},
		{"samples kind", func(r *Run) { vmConv(r).Samples = r.Captures[0].PCAP }, "clocks.convergence.vms[0].samples", "want chrony-tracking"},
		{"missing", func(r *Run) { r.Clocks.Convergence = nil }, "clocks.convergence", "required"},
		{"interval 0", func(r *Run) { r.Clocks.Convergence.Params.IntervalS = 0 }, "clocks.convergence.params.intervalS", "positive"},
		{"no leap", func(r *Run) { r.Clocks.Convergence.Params.Leap = "" }, "clocks.convergence.params.leap", "required"},
		{"lower-case refID", func(r *Run) { r.Clocks.Convergence.Params.RefID = "0a4e0001" }, "clocks.convergence.params.refID", "eight"},
	})
}

func TestProbesAfterConvergence(t *testing.T) {
	checkChanges(t, "g0b-baseline", []change{
		{"wait ended after the first probe", func(r *Run) { vmConv(r).WaitTo = probes(r).FirstAt.Add(1) }, "clocks.probes[0].firstAt", "before chrony converged"},
		{"wait ended at the first probe", func(r *Run) { vmConv(r).WaitTo = probes(r).FirstAt }, "", ""},
	})
}
