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

package labctl

import (
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

const (
	clocksourcePath = "/sys/devices/system/clocksource/clocksource0/current_clocksource"
)

var checksNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// builtLab makes h a lab that passes every build check, and returns the
// record up has filled in by then.
func (h *vmHost) builtLab() *lab.BuildRecord {
	h.labVMs()
	setHostRoot(h.t, "kvm-clock\n")
	for _, v := range lab.G0b().VMs {
		if v.Role != lab.RoleUA {
			h.labPackages(v.Name)
			h.labNodeImages(v.Name)
		}
	}
	rec := &lab.BuildRecord{Versions: lab.DefaultVersions(), Boot: testBoot, KernelSHA256: kernelSum, InitrdSHA256: initrdSum,
		Grub: lab.GrubEntry{Kernel: "/boot/vmlinuz-" + bootVersion, Initrd: "/boot/initrd.img-" + bootVersion, Cmdline: testCmdline + " "}}
	return rec
}

func setHostRoot(t *testing.T, clocksource string) {
	old := hostRoot
	hostRoot = fstest.MapFS{clocksourcePath[1:]: {Data: []byte(clocksource)}}
	t.Cleanup(func() { hostRoot = old })
}

func (h *vmHost) checksEnv() Env {
	e := h.env()
	e.Now = func() time.Time { return checksNow }
	return e
}

func TestChecksPass(t *testing.T) {
	h := newVMHost(t)
	rec := h.builtLab()
	if err := Checks(t.Context(), h.checksEnv(), rec); err != nil {
		t.Fatalf("Checks: %v; failed %q", err, failed(rec.Checks))
	}
	if len(rec.VMs) != 5 || len(rec.VMs[0].Packages.Debs) != 5 || len(rec.VMs[4].Packages.Debs) != 0 {
		t.Errorf("VMs %+v", rec.VMs)
	}
}

func TestChecksFail(t *testing.T) {
	for _, c := range []struct {
		name, check string
		mod         func(h *vmHost)
	}{
		{"host clocksource", "clocksource/lab-host", func(h *vmHost) { setHostRoot(h.t, "tsc\n") }},
		{"VM clocksource", "clocksource/worker-a", func(h *vmHost) { h.vmFiles["worker-a "+clocksourcePath] = "hpet\n" }},
		{"VM facts", "facts/ua-1", func(h *vmHost) { h.vmFail["ua-1 lsmod"] = &lab.ExitError{Code: 255} }},
		{"release", "boot/ua-1", func(h *vmHost) { h.run["ua-1 uname -r"] = "6.12.119+deb13-cloud-amd64\n" }},
		{"cmdline", "boot/cp", func(h *vmHost) { h.run["cp cat /proc/cmdline"] = testCmdline + " quiet\n" }},
		{"deb layer", "packages/deb/worker-a", func(h *vmHost) { h.vmFail["worker-a apt-cache show kubectl=1.37.3-1.1"] = &lab.ExitError{Code: 100} }},
	} {
		h := newVMHost(t)
		rec := h.builtLab()
		c.mod(h)
		err := Checks(t.Context(), h.checksEnv(), rec)
		if f := failed(rec.Checks); err == nil || len(f) != 1 || !strings.HasPrefix(f[0], c.check+": ") {
			t.Errorf("%s: err %v, failed %q; want only %s", c.name, err, f, c.check)
		}
	}
}
