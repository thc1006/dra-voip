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
	"os/exec"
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

// cpusEnv hands a verification child the CPUs its parent may use: the
// child runs pinned to one physical core, so its own mask no longer
// shows them.
const cpusEnv = "DRAVOIP_STATE_CPUS"

// startPinned starts cmd from a thread pinned to the physical core at
// index core, modulo their number, of this process's allowed CPUs. The
// child and every thread it makes inherit that core, and cpusEnv hands
// it the allowed CPUs.
func startPinned(cmd *exec.Cmd, core int) error {
	allowed, err := allowedCPUs()
	if err != nil {
		return err
	}
	cores, err := physicalCores(allowed)
	if err != nil {
		return err
	}
	var cpus []string
	for c := range len(allowed) * 64 {
		if allowed.IsSet(c) {
			cpus = append(cpus, strconv.Itoa(c))
		}
	}
	cmd.Env = append(os.Environ(), cpusEnv+"="+strings.Join(cpus, ","))
	return onPinnedThread(&cores[core%len(cores)], cmd.Start)
}

// allowedCPUs are the CPUs this process may use: those cpusEnv hands a
// verification child, or else the main thread's mask.
func allowedCPUs() (unix.CPUSet, error) {
	if list, ok := os.LookupEnv(cpusEnv); ok {
		return parseCPUList(list)
	}
	var allowed unix.CPUSet
	return allowed, unix.SchedGetaffinity(os.Getpid(), &allowed)
}

// onOtherCore runs f on a thread pinned to a physical core of this
// process's allowed CPUs that the calling thread is not pinned to. When
// there is none, it waits recomputeWait and runs f here.
func onOtherCore(f func()) error {
	var own unix.CPUSet
	if err := unix.SchedGetaffinity(0, &own); err != nil {
		return err
	}
	allowed, err := allowedCPUs()
	if err != nil {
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
	return onPinnedThread(&cores[i], func() error { f(); return nil })
}

// onPinnedThread runs f on a thread pinned to cpus, which ends with f. It
// is never the main thread: the runtime keeps a main thread whose
// goroutine ends locked, with its mask, which is the allowed CPUs.
func onPinnedThread(cpus *unix.CPUSet, f func() error) error {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if unix.Gettid() == os.Getpid() {
			// Holding the main thread, no other goroutine gets it.
			done <- onPinnedThread(cpus, f)
			runtime.UnlockOSThread()
			return
		}
		// Never unlocked: the runtime ends the thread with the goroutine.
		err := unix.SchedSetaffinity(0, cpus)
		if err == nil {
			err = f()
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
		list, err := parseCPUList(string(b))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		var core unix.CPUSet
		for w := range core {
			seen[w] |= list[w]
			core[w] = list[w] & allowed[w]
		}
		cores = append(cores, core)
	}
	return cores, nil
}

// parseCPUList reads a kernel CPU list such as "0-3,8".
func parseCPUList(s string) (unix.CPUSet, error) {
	var set unix.CPUSet
	for _, r := range strings.Split(strings.TrimSpace(s), ",") {
		lo, hi, _ := strings.Cut(r, "-")
		first, err1 := strconv.Atoi(lo)
		last, err2 := strconv.Atoi(cmp.Or(hi, lo))
		if err := errors.Join(err1, err2); err != nil {
			return set, err
		}
		for c := first; c <= last; c++ {
			set.Set(c)
		}
	}
	return set, nil
}
