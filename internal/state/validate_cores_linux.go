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

package state

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// cpuSysfs is where the kernel lists each CPU's physical core.
var cpuSysfs = "/sys/devices/system/cpu"

// recomputeWait comes before a sum again on the same physical core.
var recomputeWait = time.Second

// onOtherCore runs f on a thread pinned to a physical core of this
// process's allowed CPUs that the calling thread is not pinned to. When
// there is none, it waits recomputeWait and runs f here.
func onOtherCore(f func()) error {
	var own, allowed unix.CPUSet
	if err := unix.SchedGetaffinity(0, &own); err != nil {
		return err
	}
	if err := unix.SchedGetaffinity(os.Getpid(), &allowed); err != nil {
		return err
	}
	cores, err := physicalCores(allowed)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(cores, func(c unix.CPUSet) bool {
		for w := range c {
			if c[w]&own[w] != 0 {
				return false
			}
		}
		return true
	})
	if i < 0 {
		time.Sleep(recomputeWait)
		f()
		return nil
	}
	done := make(chan error, 1)
	go func() {
		// Never unlocked: the runtime ends the thread with the goroutine.
		runtime.LockOSThread()
		err := unix.SchedSetaffinity(0, &cores[i])
		if err == nil {
			f()
		}
		done <- err
	}()
	return <-done
}

// physicalCores groups the CPUs of allowed by physical core, as each
// CPU's core_cpus_list (thread_siblings_list before Linux 5.7) lists
// them. core_id is unique only within a package.
func physicalCores(allowed unix.CPUSet) ([]unix.CPUSet, error) {
	var cores []unix.CPUSet
	var seen unix.CPUSet
	for cpu := range len(allowed) * 64 {
		if !allowed.IsSet(cpu) || seen.IsSet(cpu) {
			continue
		}
		dir := filepath.Join(cpuSysfs, "cpu"+strconv.Itoa(cpu), "topology")
		b, err := os.ReadFile(filepath.Join(dir, "core_cpus_list"))
		if errors.Is(err, fs.ErrNotExist) {
			b, err = os.ReadFile(filepath.Join(dir, "thread_siblings_list"))
		}
		if err != nil {
			return nil, err
		}
		var core unix.CPUSet
		for _, r := range strings.Split(strings.TrimSpace(string(b)), ",") {
			lo, hi, _ := strings.Cut(r, "-")
			first, err1 := strconv.Atoi(lo)
			last, err2 := strconv.Atoi(cmp.Or(hi, lo))
			if err := errors.Join(err1, err2); err != nil {
				return nil, fmt.Errorf("%s: %w", dir, err)
			}
			for c := first; c <= last; c++ {
				seen.Set(c)
				if allowed.IsSet(c) {
					core.Set(c)
				}
			}
		}
		cores = append(cores, core)
	}
	return cores, nil
}
