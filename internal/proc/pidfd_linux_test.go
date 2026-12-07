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
