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
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// socketpair returns the two ends of a connected unix socket pair.
func socketpair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	var conns [2]*net.UnixConn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "socketpair")
		c, err := net.FileConn(f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		conns[i] = c.(*net.UnixConn)
	}
	return conns[0], conns[1]
}

func selfPidfd(t *testing.T) int {
	t.Helper()
	fd, err := PidfdOpen(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	return fd
}

func TestPeerPidfdSocketpair(t *testing.T) {
	a, _ := socketpair(t)
	pidfd, pid, err := PeerPidfd(a)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(pidfd) }()
	if pid != os.Getpid() {
		t.Fatalf("pid %d, want %d", pid, os.Getpid())
	}
	if live, err := pidfdLive(pidfd); err != nil || !live {
		t.Fatalf("live %t, %v", live, err)
	}
}

func TestPeerPidfdFails(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pidfd, err := PidfdOpen(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	old := peerPidfd
	t.Cleanup(func() { peerPidfd = old })
	peerPidfd = func(int) (int, error) { return pidfd, nil }
	a, _ := socketpair(t)
	if fd, pid, err := PeerPidfd(a); !errors.Is(err, errGone) {
		t.Errorf("exited peer: pidfd %d, pid %d, %v", fd, pid, err)
	}
	peerPidfd = old
	_ = a.Close()
	if fd, pid, err := PeerPidfd(a); !errors.Is(err, net.ErrClosed) {
		t.Errorf("closed connection: pidfd %d, pid %d, %v", fd, pid, err)
	}
}

func TestNetNSModeBothPaths(t *testing.T) {
	self, err := SelfNetNS()
	if err != nil {
		t.Fatal(err)
	}
	other := NetNSRef{Dev: self.Dev, Ino: self.Ino + 1}
	pidfd, pid := selfPidfd(t), os.Getpid()
	probed := ProbeNetNSMode()
	t.Logf("kernel mode: %v", probed)
	for _, m := range []NetNSMode{NetNSIoctl, NetNSProc} {
		if m == NetNSIoctl && probed != NetNSIoctl {
			t.Logf("skipping %v: the kernel has no PIDFD_GET_NET_NAMESPACE", m)
			continue
		}
		if in, err := InHostNetNS(pidfd, pid, m, self); err != nil || !in {
			t.Errorf("%v, own namespace: %t, %v", m, in, err)
		}
		if in, err := InHostNetNS(pidfd, pid, m, other); err != nil || in {
			t.Errorf("%v, other namespace: %t, %v", m, in, err)
		}
	}
	old := netnsFD
	t.Cleanup(func() { netnsFD = old })
	for _, errno := range []error{unix.ENOTTY, unix.EINVAL} {
		netnsFD = func(int) (int, error) { return -1, errno }
		if m := ProbeNetNSMode(); m != NetNSProc {
			t.Errorf("ioctl failing with %v: mode %v", errno, m)
		}
		if in, err := InHostNetNS(pidfd, pid, NetNSIoctl, self); !errors.Is(err, errno) || in {
			t.Errorf("ioctl failing with %v: in %t, %v", errno, in, err)
		}
	}
	netnsFD = unix.Dup
	if m := ProbeNetNSMode(); m != NetNSIoctl {
		t.Errorf("ioctl that works: mode %v", m)
	}
}

func TestInitNetNSFailsClosed(t *testing.T) {
	if os.Geteuid() != 0 {
		if _, err := InitNetNS(); err == nil {
			t.Error("read /proc/1/ns/net without privilege")
		}
	}
	old := initNetNSPath
	initNetNSPath = filepath.Join(t.TempDir(), "missing")
	t.Cleanup(func() { initNetNSPath = old })
	host, err := InitNetNS()
	if err == nil {
		t.Fatal("no error for a missing namespace file")
	}
	for _, m := range []NetNSMode{NetNSIoctl, NetNSProc} {
		if in, err := InHostNetNS(selfPidfd(t), os.Getpid(), m, host); err == nil || in {
			t.Errorf("%v with no host reference: %t, %v", m, in, err)
		}
	}
}

func TestNoPeerPidfdRefusesRegistration(t *testing.T) {
	if err := ProbePeerPidfd(); err != nil {
		t.Fatalf("probe on this kernel: %v", err)
	}
	old := peerPidfd
	peerPidfd = func(int) (int, error) { return -1, unix.ENOPROTOOPT }
	t.Cleanup(func() { peerPidfd = old })
	if err := ProbePeerPidfd(); err == nil {
		t.Error("probe passed without SO_PEERPIDFD")
	}
	a, _ := socketpair(t)
	if fd, pid, err := PeerPidfd(a); err == nil {
		t.Errorf("identified peer %d (pidfd %d) without SO_PEERPIDFD", pid, fd)
	}
}

func TestFdinfoPID(t *testing.T) {
	const head = "pos:\t0\nflags:\t02000002\nmnt_id:\t15\nino:\t1062\n"
	if pid, err := fdinfoPID(head + "Pid:\t4242\nNSpid:\t4242\n"); err != nil || pid != 4242 {
		t.Errorf("live: %d, %v", pid, err)
	}
	for _, tc := range []struct {
		name, fdinfo string
		gone         bool
	}{
		{"exited", head + "Pid:\t-1\n", true},
		{"other PID namespace", head + "Pid:\t0\n", true},
		{"no Pid line", head, false},
		{"not a number", head + "Pid:\tx\n", false},
	} {
		pid, err := fdinfoPID(tc.fdinfo)
		if err == nil || errors.Is(err, errGone) != tc.gone {
			t.Errorf("%s: %d, %v", tc.name, pid, err)
		}
	}
}

func TestProcModeChecksPidfdAfterRead(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pidfd, err := PidfdOpen(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(pidfd) }()
	_ = cmd.Wait()
	self, err := SelfNetNS()
	if err != nil {
		t.Fatal(err)
	}
	// A live PID with the pidfd of a process that exited, as after PID reuse.
	if in, err := InHostNetNS(pidfd, os.Getpid(), NetNSProc, self); err == nil || in {
		t.Fatalf("in %t, err %v", in, err)
	}
}
