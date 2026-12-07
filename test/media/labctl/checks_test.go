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
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

const (
	clocksourcePath = "/sys/devices/system/clocksource/clocksource0/current_clocksource"
	timesyncdCmd    = "dpkg-query -W -f=${db:Status-Abbrev} systemd-timesyncd"
	installDone     = "DRAVOIP_K8S_KEY_FINGERPRINT=DE15B14486CD377B9E876E1A234654DA9A296436\nk8s_key_sha256=" + keySum + " k8s_key_expires=1798507224\n"
)

var checksNow = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// builtLab makes h a lab that passes every build check, and returns the
// record up has filled in by then.
func (h *vmHost) builtLab() *lab.BuildRecord {
	h.labVMs()
	setHostRoot(h.t, "kvm-clock\n")
	for _, v := range lab.G0b().VMs {
		h.vmFail[v.Name+" "+timesyncdCmd] = &lab.ExitError{Code: 1}
		h.vmFail[v.Name+" systemctl is-active systemd-timesyncd"] = &lab.ExitError{Code: 4}
		h.run[v.Name+" systemctl is-active chrony"] = "active\n"
		if v.Role != lab.RoleUA {
			h.labPackages(v.Name)
			h.labNodeImages(v.Name)
			h.run[v.Name+" cat /var/lib/dravoip/install-done"] = installDone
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
	if rec.KeyExpiry.Unix() != 1798507224 || rec.KeySHA256 != keySum {
		t.Errorf("key %s expires %v", rec.KeySHA256, rec.KeyExpiry)
	}
	for _, c := range rec.Checks {
		if strings.HasPrefix(c.Detail, "warning") {
			t.Errorf("warning %+v", c)
		}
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
		{"timesyncd installed", "timesync/ua-2", func(h *vmHost) {
			delete(h.vmFail, "ua-2 "+timesyncdCmd)
			h.run["ua-2 "+timesyncdCmd] = "ii "
		}},
		{"timesyncd unknown", "timesync/ua-2", func(h *vmHost) { h.vmFail["ua-2 "+timesyncdCmd] = &lab.ExitError{Code: 2} }},
		{"timesyncd exit 1 with output", "timesync/ua-2", func(h *vmHost) { h.run["ua-2 "+timesyncdCmd] = "un " }},
		{"timesyncd active", "timesync/cp", func(h *vmHost) {
			delete(h.vmFail, "cp systemctl is-active systemd-timesyncd")
			h.run["cp systemctl is-active systemd-timesyncd"] = "active\n"
		}},
		{"chrony inactive", "timesync/worker-b", func(h *vmHost) {
			h.vmFail["worker-b systemctl is-active chrony"] = &lab.ExitError{Code: 3}
		}},
		{"key", "key/worker-b", func(h *vmHost) {
			h.run["worker-b cat /var/lib/dravoip/install-done"] = strings.Replace(installDone, "=DE15", "=0E15", 1)
		}},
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

func TestChecksKeyExpiryWarns(t *testing.T) {
	h := newVMHost(t)
	rec := h.builtLab()
	soon := checksNow.Add(13 * 24 * time.Hour).Unix()
	for _, vm := range []string{"cp", "worker-a", "worker-b"} {
		h.run[vm+" cat /var/lib/dravoip/install-done"] = strings.Replace(installDone, "1798507224", strconv.FormatInt(soon, 10), 1)
	}
	if err := Checks(t.Context(), h.checksEnv(), rec); err != nil {
		t.Fatalf("Checks: %v", err)
	}
	if !slices.ContainsFunc(rec.Checks, func(c lab.Check) bool {
		return c.Name == "key/expiry" && c.OK && strings.HasPrefix(c.Detail, "warning: ")
	}) {
		t.Errorf("no warning in %+v", rec.Checks)
	}
	if rec.KeyExpiry.Unix() != soon {
		t.Errorf("key expiry %v", rec.KeyExpiry)
	}
}
