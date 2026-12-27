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

package clock

import (
	"errors"
	"io/fs"
	"slices"
	"strings"
)

// Clocksource returns the clocksource the kernel uses, read from the sysfs
// under fsys, which is rooted at /. The name does not show that its time
// stayed continuous.
func Clocksource(fsys fs.FS) (string, error) {
	b, err := fs.ReadFile(fsys, "sys/devices/system/clocksource/clocksource0/current_clocksource")
	if err != nil {
		return "", err
	}
	name := strings.TrimSuffix(string(b), "\n")
	if name == "" {
		return "", errors.New("current_clocksource is empty")
	}
	return name, nil
}

// BareMetal reports whether the machine whose / is fsys is no VM: its CPU
// flags lack hypervisor.
func BareMetal(fsys fs.FS) (bool, error) {
	b, err := fs.ReadFile(fsys, "proc/cpuinfo")
	if err != nil {
		return false, err
	}
	for l := range strings.Lines(string(b)) {
		k, v, _ := strings.Cut(l, ":")
		if strings.TrimSpace(k) == "flags" {
			return !slices.Contains(strings.Fields(v), "hypervisor"), nil
		}
	}
	return false, errors.New("/proc/cpuinfo has no flags")
}
