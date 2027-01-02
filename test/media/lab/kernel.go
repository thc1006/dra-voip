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

package lab

import (
	"fmt"
	"io/fs"
	"strconv"
	"strings"
)

// KernelState is what a machine's kernel reports before or after a run.
// A different BootID after a run means the machine restarted during it.
type KernelState struct {
	Tainted uint64 `json:"tainted"`
	Release string `json:"release"`
	BootID  string `json:"bootID"`
}

// CheckTHPDefrag returns an error unless the lab host whose root is fsys sets
// transparent hugepage defrag to defer or never. With any other value a VM's
// page fault can wait for memory compaction.
func CheckTHPDefrag(fsys fs.FS) error {
	b, err := fs.ReadFile(fsys, "sys/kernel/mm/transparent_hugepage/defrag")
	if err != nil {
		return err
	}
	if v := strings.TrimSpace(string(b)); !strings.Contains(v, "[defer]") && !strings.Contains(v, "[never]") {
		return fmt.Errorf("/sys/kernel/mm/transparent_hugepage/defrag is %q, want [defer] or [never]", v)
	}
	return nil
}

// ReadKernelState reads the taint mask, the release (what uname -r prints)
// and the boot ID from fsys, a machine's root.
func ReadKernelState(fsys fs.FS) (KernelState, error) {
	var s KernelState
	read := func(name string) (string, error) {
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return "", err
		}
		v := strings.TrimSuffix(string(b), "\n")
		if v == "" {
			return "", fmt.Errorf("%s is empty", name)
		}
		return v, nil
	}
	taint, err := read("proc/sys/kernel/tainted")
	if err != nil {
		return s, err
	}
	if s.Tainted, err = strconv.ParseUint(taint, 10, 64); err != nil {
		return s, fmt.Errorf("tainted: %w", err)
	}
	if s.Release, err = read("proc/sys/kernel/osrelease"); err != nil {
		return s, err
	}
	s.BootID, err = read("proc/sys/kernel/random/boot_id")
	return s, err
}

// CheckKernel returns why a run must not start: a taint mask or a release
// that is not what the baseline declares. Taint bits stay set until a
// reboot, so a machine with a bit that the baseline lacks stays out until
// then.
func CheckKernel(before KernelState, declaredTaint uint64, declaredRelease string) []string {
	var why []string
	if before.Tainted != declaredTaint {
		why = append(why, fmt.Sprintf("precondition/kernel-taint: tainted is %d, declared %d", before.Tainted, declaredTaint))
	}
	if before.Release != declaredRelease {
		why = append(why, fmt.Sprintf("precondition/kernel-release: release is %s, declared %s", before.Release, declaredRelease))
	}
	return why
}

// TaintAdded returns the taint bits set after a run that were not set
// before it.
func TaintAdded(before, after KernelState) uint64 {
	return after.Tainted &^ before.Tainted
}
