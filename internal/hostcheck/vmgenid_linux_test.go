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

package hostcheck

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestVMGenIDDetection(t *testing.T) {
	dir := t.TempDir()
	oldInfo, oldDirs := cpuinfoPath, vmgenidDriverDirs
	t.Cleanup(func() { cpuinfoPath, vmgenidDriverDirs = oldInfo, oldDirs })
	cpuinfoPath = filepath.Join(dir, "cpuinfo")
	const flags = "processor\t: 0\nflags\t\t: fpu vme de pse tsc msr"
	for _, tc := range []struct {
		name, cpuinfo string
		links         []string
		bus           int // index in vmgenidDriverDirs
		vm, bound     bool
	}{
		{"metal", flags + " pae\n", nil, 0, false, false},
		{"vm without driver", flags + " hypervisor pae\n", nil, 0, true, false},
		{"vm, driver without device", flags + " hypervisor\n", []string{"module"}, 0, true, false},
		{"vm with device", flags + " hypervisor\n", []string{"module", "QEMUVGID:00"}, 0, true, true},
		{"vm with device on the ACPI bus", flags + " hypervisor\n", []string{"QEMUVGID:00"}, 1, true, true},
		{"word in another line", "model name\t: hypervisor\n" + flags + "\n", nil, 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFile(t, cpuinfoPath, tc.cpuinfo)
			sys := t.TempDir()
			vmgenidDriverDirs = []string{filepath.Join(sys, "platform", "vmgenid"), filepath.Join(sys, "acpi", "vmgenid")}
			if tc.links != nil {
				driver := vmgenidDriverDirs[tc.bus]
				writeFile(t, filepath.Join(driver, "bind"), "")
				writeFile(t, filepath.Join(driver, "uevent"), "")
				for _, l := range tc.links {
					if err := os.Symlink(dir, filepath.Join(driver, l)); err != nil {
						t.Fatal(err)
					}
				}
			}
			vm, bound, err := VMGenID()
			if err != nil || vm != tc.vm || bound != tc.bound {
				t.Errorf("got vm %t bound %t, %v; want %t %t", vm, bound, err, tc.vm, tc.bound)
			}
		})
	}
}

func TestVMGenIDUnread(t *testing.T) {
	oldInfo, oldDirs := cpuinfoPath, vmgenidDriverDirs
	t.Cleanup(func() { cpuinfoPath, vmgenidDriverDirs = oldInfo, oldDirs })
	cpuinfoPath = filepath.Join(t.TempDir(), "cpuinfo")
	if _, _, err := VMGenID(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no cpuinfo: %v", err)
	}
	// The VM is reported even when the driver's devices are unknown.
	writeFile(t, cpuinfoPath, "flags\t\t: hypervisor\n")
	vmgenidDriverDirs = []string{cpuinfoPath}
	if vm, bound, err := VMGenID(); !vm || bound || !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("driver directory unread: vm %t, bound %t, %v; want a VM and ENOTDIR", vm, bound, err)
	}
}
