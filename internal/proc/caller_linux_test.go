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

package proc

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSavedProcess(t *testing.T) {
	cmd := exec.Command("sleep", "20")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	p, err := identify(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	var ns unix.Stat_t
	if err := unix.Stat("/proc/self/ns/pid", &ns); err != nil || p.PIDNamespace != ns.Ino {
		t.Fatalf("PID namespace %d, want %d of the test's own: %v", p.PIDNamespace, ns.Ino, err)
	}
	if ok, err := p.Alive(); err != nil || !ok {
		t.Fatalf("live %v %v", ok, err)
	}
	q := p
	q.StartTicks++
	if ok, err := q.Alive(); err != nil || ok {
		t.Fatalf("reused pid %v %v", ok, err)
	}
	q = p
	q.PIDNamespace++
	if ok, err := q.Alive(); err != nil || ok {
		t.Fatalf("other PID namespace %v %v", ok, err)
	}
	q = p
	q.BootID = "prior-boot"
	if ok, err := q.Alive(); err != nil || ok {
		t.Fatalf("previous boot %v %v", ok, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if ok, err := p.Alive(); err != nil || ok {
		t.Fatalf("exited %v %v", ok, err)
	}
}

// TestAliveOnThreadPID covers a PID reused by a thread that does not lead
// its thread group: pidfd_open refuses it, with EINVAL before Linux 6.16
// and ENOENT after.
func TestAliveOnThreadPID(t *testing.T) {
	// Each goroutine holds its own thread, so at most one is the leader.
	tids := make(chan int)
	release := make(chan struct{})
	defer close(release)
	for range 2 {
		go func() {
			runtime.LockOSThread()
			tids <- unix.Gettid()
			<-release
		}()
	}
	tid := <-tids
	if tid == os.Getpid() {
		tid = <-tids
	} else {
		go func() { <-tids }()
	}
	self, err := identify(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	self.PID = tid
	if ok, err := self.Alive(); err != nil || ok {
		t.Fatalf("thread %d: live %v, %v", tid, ok, err)
	}
}

// TestAliveWhenPidfdOpenFails covers the errors pidfd_open gives for a PID
// that names no process now: ESRCH, and for a thread that does not lead its
// group EINVAL up to Linux 6.15 and ENOENT from 6.16.
func TestAliveWhenPidfdOpenFails(t *testing.T) {
	self, err := identify(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	old := openPidfd
	t.Cleanup(func() { openPidfd = old })
	for _, errno := range []error{unix.ESRCH, unix.EINVAL, unix.ENOENT} {
		openPidfd = func(int) (int, error) { return -1, errno }
		if ok, err := self.Alive(); err != nil || ok {
			t.Errorf("pidfd_open %v: live %v, %v", errno, ok, err)
		}
	}
	openPidfd = func(int) (int, error) { return -1, unix.EMFILE }
	if _, err := self.Alive(); !errors.Is(err, unix.EMFILE) {
		t.Errorf("pidfd_open EMFILE: %v", err)
	}
}
