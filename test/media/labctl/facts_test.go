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
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

const (
	testCmdline = "root=PARTUUID=1593293c-a732-44cd-acdb-651f97532215 ro console=tty0 console=ttyS0,115200"
	kernelSum   = "1111111111111111111111111111111111111111111111111111111111111111"
	initrdSum   = "2222222222222222222222222222222222222222222222222222222222222222"
	doneSum     = "3333333333333333333333333333333333333333333333333333333333333333"
)

var testBoot = lab.Boot{
	Kernel:  lab.ImageDir + "/boot/vmlinuz-" + bootVersion,
	Initrd:  lab.ImageDir + "/boot/initrd.img-" + bootVersion,
	Cmdline: testCmdline,
}

// labVMs makes h a built lab: the five domains boot testBoot and every VM
// answers the fact reads.
func (h *vmHost) labVMs() {
	for _, v := range lab.G0b().VMs {
		u, _ := lab.VMUUID(v.Name)
		x, err := lab.DomainXML(lab.DomainInput{VM: v, Boot: testBoot, Disk: lab.DiskPath(v.Name), Seed: lab.SeedPath(v.Name),
			SerialLog: lab.SerialPath(v.Name), BuildID: "b1", Commit: testCommit})
		if err != nil {
			h.t.Fatal(err)
		}
		h.domains[lab.DomainName(v.Name)] = &fakeDomain{uuid: u, state: "running", persistent: true, xml: string(x)}
		h.run[v.Name+" uname -r"] = bootVersion + "\n"
		h.run[v.Name+" cat /proc/cmdline"] = testCmdline + "\n"
		h.run[v.Name+" sha256sum /var/lib/dravoip/install-done"] = doneSum + "  /var/lib/dravoip/install-done\n"
		h.run[v.Name+" lsmod"] = "Module                  Size  Used by\nvxlan                 155648  0\noverlay               200704  0\n"
		h.vmFiles[v.Name+" /sys/devices/system/clocksource/clocksource0/current_clocksource"] = "kvm-clock\n"
	}
	h.out[sudoKey("sha256sum", "--", testBoot.Kernel)] = kernelSum + "  " + testBoot.Kernel + "\n"
	h.out[sudoKey("sha256sum", "--", testBoot.Initrd)] = initrdSum + "  " + testBoot.Initrd + "\n"
}

func TestVMFacts(t *testing.T) {
	h := newVMHost(t)
	h.labVMs()
	v, _ := h.env().Lab.VM("ua-2")
	got, err := VMFacts(t.Context(), h.env(), v)
	if err != nil {
		t.Fatal(err)
	}
	want := lab.VMRecord{
		Name: "ua-2", Domain: "dravoip-lab-ua-2", UUID: "6e4b6a9b-0d6f-54e7-a025-1d5992e153b4",
		MgmtMAC: "52:54:00:4e:00:16", MediaMAC: "52:54:00:4d:00:16", MgmtTap: "lg-ua-2", MediaTap: "lm-ua-2",
		Boot: lab.BootRecord{VM: "ua-2", Boot: testBoot, KernelSHA256: kernelSum, InitrdSHA256: initrdSum,
			Release: bootVersion, ProcCmdline: testCmdline},
		Clocksource: "kvm-clock", DpkgSHA256: doneSum, Modules: []string{"vxlan", "overlay"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("VMFacts\n%+v\nwant\n%+v", got, want)
	}
}

func TestVMFactsFails(t *testing.T) {
	for _, key := range []string{"uname -r", "cat /proc/cmdline", "sha256sum /var/lib/dravoip/install-done", "lsmod"} {
		h := newVMHost(t)
		h.labVMs()
		h.vmFail["cp "+key] = &lab.ExitError{Code: 255}
		v, _ := h.env().Lab.VM("cp")
		if _, err := VMFacts(t.Context(), h.env(), v); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s fails: err = %v", key, err)
		}
	}
	h := newVMHost(t)
	h.labVMs()
	delete(h.vmFiles, "cp /sys/devices/system/clocksource/clocksource0/current_clocksource")
	h.fail[sudoKey("sha256sum", "--", testBoot.Initrd)] = errors.New("denied")
	v, _ := h.env().Lab.VM("cp")
	if _, err := VMFacts(t.Context(), h.env(), v); err == nil || !strings.Contains(err.Error(), "clocksource") || !strings.Contains(err.Error(), "initrd") {
		t.Errorf("err = %v, want both failures", err)
	}
}
