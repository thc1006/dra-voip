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
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPhysicalCores(t *testing.T) {
	cpuSysfs = t.TempDir()
	t.Cleanup(func() { cpuSysfs = "/sys/devices/system/cpu" })
	for cpu, list := range map[int]string{0: "0,16", 1: "1-2", 2: "1-2", 16: "0,16"} {
		dir := filepath.Join(cpuSysfs, "cpu"+strconv.Itoa(cpu), "topology")
		name := "core_cpus_list"
		if cpu == 2 {
			name = "thread_siblings_list" // before Linux 5.7
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(list+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		allowed []int
		want    [][]int
	}{
		{[]int{0, 16}, [][]int{{0, 16}}},
		{[]int{0, 1, 2, 16}, [][]int{{0, 16}, {1, 2}}},
		{[]int{2, 16}, [][]int{{2}, {16}}},
	} {
		var allowed unix.CPUSet
		var want []unix.CPUSet
		for _, c := range tc.allowed {
			allowed.Set(c)
		}
		for _, core := range tc.want {
			var s unix.CPUSet
			for _, c := range core {
				s.Set(c)
			}
			want = append(want, s)
		}
		if got, err := physicalCores(allowed); err != nil || !slices.Equal(got, want) {
			t.Errorf("%v: %v, %v; want %v", tc.allowed, got, err, want)
		}
	}
}

// A thread pinned to one physical core sums again on another.
func TestOnOtherCore(t *testing.T) {
	var allowed unix.CPUSet
	if err := unix.SchedGetaffinity(0, &allowed); err != nil {
		t.Fatal(err)
	}
	cores, err := physicalCores(allowed)
	if err != nil || len(cores) < 2 {
		t.Skipf("%d physical cores: %v", len(cores), err)
	}
	done, finished := make(chan unix.CPUSet), make(chan struct{})
	defer close(finished)
	pinned := func() {
		var ran unix.CPUSet
		if err := unix.SchedSetaffinity(0, &cores[0]); err != nil {
			t.Error(err)
		}
		if err := onOtherCore(func() { _ = unix.SchedGetaffinity(0, &ran) }); err != nil {
			t.Error(err)
		}
		done <- ran
	}
	go func() {
		runtime.LockOSThread()
		if unix.Gettid() != os.Getpid() {
			pinned()
			return
		}
		// The main thread's mask is the process's allowed CPUs: keep it
		// and pin another thread.
		go func() {
			runtime.LockOSThread()
			pinned()
		}()
		<-finished
	}()
	if ran := <-done; ran == cores[0] || ran.Count() == 0 {
		t.Errorf("summed again on %v, the core the caller is pinned to", ran)
	}
}

// Verify's child runs on one physical core, every thread of it, which a
// child can only inherit, and learns the CPUs its parent may use.
func TestVerifyChildPinned(t *testing.T) {
	var allowed unix.CPUSet
	if err := unix.SchedGetaffinity(0, &allowed); err != nil {
		t.Fatal(err)
	}
	cores, err := physicalCores(allowed)
	if err != nil || len(cores) < 2 {
		t.Skipf("%d physical cores: %v", len(cores), err)
	}
	// A child that reports its mask and what it was handed.
	selfExe = filepath.Join(t.TempDir(), "child")
	t.Cleanup(func() { selfExe = "/proc/self/exe" })
	script := `#!/bin/sh
printf '{"verdict":0,"evidence":"%s %s"}\n' "$(grep Cpus_allowed_list /proc/self/status | cut -f2)" "$` + cpusEnv + `"
exit 80
`
	if err := os.WriteFile(selfExe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	// Run it a few times: a pin would stay on the main thread, which holds
	// the allowed CPUs, once its goroutine took it.
	for i := range 10 {
		r := Verify(context.Background(), "state.db", testMeta.ProductUUID, 0)
		got := strings.Fields(r.Evidence)
		if r.Verdict != 0 || len(got) != 2 {
			t.Fatalf("child %d: %+v", i, r)
		}
		if mask, err := parseCPUList(got[0]); err != nil || mask != cores[0] {
			t.Errorf("child %d ran on CPUs %s, want the physical core %v", i, got[0], cores[0])
		}
		if list, err := parseCPUList(got[1]); err != nil || list != allowed {
			t.Errorf("child %d was handed CPUs %s, want %v", i, got[1], allowed)
		}
	}
}
