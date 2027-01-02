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
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func fixedCgroup(line string) CgroupReader {
	return func(int) (string, error) { return line, nil }
}

func wantFailure(t *testing.T, err error, want CheckFailure) {
	t.Helper()
	var ce *CallerError
	if !errors.As(err, &ce) || ce.Check != want {
		t.Errorf("got %v, want check %s", err, want)
	}
}

func TestCheckCallerRejects(t *testing.T) {
	self, err := SelfNetNS()
	if err != nil {
		t.Fatal(err)
	}
	pidfd, pid, m := selfPidfd(t), os.Getpid(), ProbeNetNSMode()
	other := NetNSRef{Dev: self.Dev, Ino: self.Ino + 1}
	_, err = CheckCaller(pidfd, pid, uidKind, m, other, fixedCgroup(kindCgroup(uidKind)))
	wantFailure(t, err, FailNetNS)
	_, err = CheckCaller(pidfd, pid, uidKind, m, self, ReadCgroup)
	wantFailure(t, err, FailCgroup)
	nested := "0::/kubepods/pod" + uidOther + "/pod" + uidKind + "/" + cidOther + "\n"
	for _, uid := range []string{uidKind, uidOther} {
		_, err = CheckCaller(pidfd, pid, uid, m, self, fixedCgroup(nested))
		wantFailure(t, err, FailCgroup)
	}
	_, err = CheckCaller(pidfd, pid, uidKind, m, self, fixedCgroup(kindCgroup(uidKind)))
	wantFailure(t, err, FailNSpid)
}

func TestCheckCallerUnreadable(t *testing.T) {
	self, err := SelfNetNS()
	if err != nil {
		t.Fatal(err)
	}
	for readErr, want := range map[error]CheckFailure{
		unix.EACCES:    FailCgroup,
		unix.ESRCH:     FailGone,
		fs.ErrNotExist: FailGone,
	} {
		_, err := CheckCaller(selfPidfd(t), os.Getpid(), uidKind, NetNSProc, self, func(int) (string, error) { return "", readErr })
		wantFailure(t, err, want)
		if !errors.Is(err, readErr) {
			t.Errorf("cgroup read failing with %v: %v", readErr, err)
		}
	}

	// The process exits after its cgroup was read.
	cmd := exec.Command("sleep", "20")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pidfd, err := PidfdOpen(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(pidfd) }()
	_, err = CheckCaller(pidfd, cmd.Process.Pid, uidKind, NetNSProc, self, func(int) (string, error) {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return kindCgroup(uidKind), nil
	})
	wantFailure(t, err, FailGone)
	// Its PID may name another process by then.
	_, err = CheckCaller(pidfd, os.Getpid(), uidKind, NetNSProc, self, fixedCgroup(kindCgroup(uidKind)))
	wantFailure(t, err, FailGone)
}

// newPIDNS starts sleep as PID 1 of a new PID namespace in a new user
// namespace and returns its PID as the host sees it, and its parent.
func newPIDNS(t *testing.T, extra ...string) (int, *os.Process) {
	t.Helper()
	path, err := exec.LookPath("unshare")
	if err != nil {
		skipUnlessCI(t, "no unshare: %v", err)
	}
	args := append([]string{"--user", "--pid", "--mount-proc", "--kill-child"}, extra...)
	cmd := exec.Command(path, append(args, "sleep", "60")...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	wait := sync.OnceValue(cmd.Wait)
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = wait() })
	children := "/proc/" + strconv.Itoa(cmd.Process.Pid) + "/task/" + strconv.Itoa(cmd.Process.Pid) + "/children"
	for range 100 {
		b, _ := os.ReadFile(children)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			comm, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
			if string(comm) == "sleep\n" {
				return pid, cmd.Process
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	// stderr is complete only after Wait.
	_ = cmd.Process.Kill()
	_ = wait()
	skipUnlessCI(t, "unshare %q did not start sleep: %s", args, stderr.Bytes())
	return 0, nil
}

func skipUnlessCI(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv("CI") == "true" {
		t.Fatalf(format, args...)
	}
	t.Skipf(format, args...)
}

func TestCheckCallerAllowsPrivatePIDNamespace(t *testing.T) {
	self, err := SelfNetNS()
	if err != nil {
		t.Fatal(err)
	}
	pid, parent := newPIDNS(t)
	pidfd, err := PidfdOpen(pid)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(pidfd) }()
	for _, m := range []NetNSMode{ProbeNetNSMode(), NetNSProc} {
		id, err := CheckCaller(pidfd, pid, uidKind, m, self, fixedCgroup(kindCgroup(uidKind)))
		if err != nil || id.PID != pid || id.StartTicks == 0 || id.PIDNamespace == 0 {
			t.Errorf("%v: %+v, %v", m, id, err)
		}
		_, err = CheckCaller(pidfd, pid, uidOther, m, self, fixedCgroup(kindCgroup(uidKind)))
		wantFailure(t, err, FailCgroup)
	}

	netPID, _ := newPIDNS(t, "--net")
	netPidfd, err := PidfdOpen(netPID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(netPidfd) }()
	_, err = CheckCaller(netPidfd, netPID, uidKind, ProbeNetNSMode(), self, fixedCgroup(kindCgroup(uidKind)))
	wantFailure(t, err, FailNetNS)

	// The caller dies during the checks. With unshare stopped, its zombie
	// keeps /proc readable, so only the last pidfd check sees it.
	if err := parent.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	dying := func(int) (string, error) {
		if err := SendKill(pidfd); err != nil {
			return "", err
		}
		for live := true; live; time.Sleep(10 * time.Millisecond) {
			live, _ = pidfdLive(pidfd)
		}
		return kindCgroup(uidKind), nil
	}
	_, err = CheckCaller(pidfd, pid, uidKind, ProbeNetNSMode(), self, dying)
	wantFailure(t, err, FailGone)
	if err := parent.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	for _, err := os.Stat(procPath(pid, "stat")); err == nil; _, err = os.Stat(procPath(pid, "stat")) {
		time.Sleep(10 * time.Millisecond)
	}
	_, err = CheckCaller(pidfd, pid, uidKind, NetNSProc, self, fixedCgroup(kindCgroup(uidKind)))
	wantFailure(t, err, FailGone)
}

// A child starts no earlier than the test, and an exited one has no
// start time.
func TestReadStartTicks(t *testing.T) {
	self, err := ReadStartTicks(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "20")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	child, err := ReadStartTicks(cmd.Process.Pid)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if err != nil || child < self {
		t.Errorf("child started at %d, %v; want no earlier than the test's %d", child, err, self)
	}
	if got, err := ReadStartTicks(cmd.Process.Pid); err == nil {
		t.Errorf("exited child: got %d, want an error", got)
	}
}

func TestHoldsSocket(t *testing.T) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		t.Fatal(err)
	}
	if own, err := HoldsSocket(os.Getpid(), st.Ino); !own || err != nil {
		t.Errorf("open socket: %v, %v", own, err)
	}
	_ = unix.Close(fd)
	if own, err := HoldsSocket(os.Getpid(), st.Ino); own || err != nil {
		t.Errorf("closed socket: %v, %v", own, err)
	}
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := HoldsSocket(cmd.Process.Pid, st.Ino); err == nil {
		t.Error("exited process: no error")
	}
}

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
	// As stored after a restart, without the PID namespace.
	stored := p
	stored.PIDNamespace = 0
	if ok, err := stored.Alive(); err != nil || !ok {
		t.Fatalf("live, without its PID namespace %v %v", ok, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if ok, err := p.Alive(); err != nil || ok {
		t.Fatalf("exited %v %v", ok, err)
	}
	if ok, err := stored.Alive(); err != nil || ok {
		t.Fatalf("exited, without its PID namespace %v %v", ok, err)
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

func TestAliveIncomplete(t *testing.T) {
	self, err := identify(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	noPID, noBoot := self, self
	noPID.PID = 0
	noBoot.BootID = ""
	for _, id := range []Identity{noPID, noBoot} {
		if ok, err := id.Alive(); err == nil || ok {
			t.Errorf("%+v: live %v, %v, want an error", id, ok, err)
		}
	}
}

func TestAliveAfterPidfdOpen(t *testing.T) {
	cmd := exec.Command("sleep", "20")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p, err := identify(cmd.Process.Pid)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := identify(p.PID); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("identify of an exited process: %v", err)
	}
	old := openPidfd
	t.Cleanup(func() { openPidfd = old })
	openPidfd = func(int) (int, error) { return PidfdOpen(os.Getpid()) }
	if ok, err := p.Alive(); err != nil || ok {
		t.Errorf("exited after pidfd_open: live %v, %v", ok, err)
	}
	self, err := identify(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	openPidfd = func(int) (int, error) { return 1 << 30, nil } // no such file descriptor
	if ok, err := self.Alive(); err == nil || ok {
		t.Errorf("unusable pidfd: live %v, %v, want an error", ok, err)
	}
}
