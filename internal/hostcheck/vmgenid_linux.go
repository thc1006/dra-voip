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
	"slices"
	"strings"
)

var (
	cpuinfoPath = "/proc/cpuinfo"
	// The driver is on the platform bus from Linux 6.10, on the ACPI bus before.
	vmgenidDriverDirs = []string{"/sys/bus/platform/drivers/vmgenid", "/sys/bus/acpi/drivers/vmgenid"}
)

// VMGenID reports whether the host is a VM, by the hypervisor CPU flag, and
// whether a device is bound to the vmgenid driver. A VM without one gets a
// warning, not a refusal. Only x86 has the flag, so a VM on another
// architecture is not seen as one.
func VMGenID() (vm, bound bool, err error) {
	b, err := os.ReadFile(cpuinfoPath)
	if err != nil {
		return false, false, err
	}
	for line := range strings.Lines(string(b)) {
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.TrimSpace(k) == "flags" && slices.Contains(strings.Fields(v), "hypervisor") {
			vm = true
			break
		}
	}
	for _, dir := range vmgenidDriverDirs {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return vm, false, err
		}
		// Bound devices are links; so is module when the driver is a module.
		if slices.ContainsFunc(entries, func(e fs.DirEntry) bool {
			return e.Type()&fs.ModeSymlink != 0 && e.Name() != "module"
		}) {
			return vm, true, nil
		}
	}
	return vm, false, nil
}
