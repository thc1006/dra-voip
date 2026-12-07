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
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

var errGone = errors.New("proc: process has exited")

var peerPidfd = func(fd int) (int, error) {
	return unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_PEERPIDFD)
}

// PeerPidfd returns a pidfd for the peer of c and the peer's PID as the
// pidfd names it. There is no fallback to SO_PEERCRED: a bare PID can be
// reused.
func PeerPidfd(c *net.UnixConn) (pidfd, pid int, err error) {
	rc, err := c.SyscallConn()
	if err != nil {
		return -1, 0, err
	}
	var serr error
	if err := rc.Control(func(fd uintptr) { pidfd, serr = peerPidfd(int(fd)) }); err != nil {
		return -1, 0, err
	}
	if serr != nil {
		return -1, 0, fmt.Errorf("proc: SO_PEERPIDFD: %w", serr)
	}
	if pid, err = pidfdPID(pidfd); err != nil {
		_ = unix.Close(pidfd)
		return -1, 0, err
	}
	return pidfd, pid, nil
}

func pidfdPID(pidfd int) (int, error) {
	b, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(pidfd))
	if err != nil {
		return 0, err
	}
	return fdinfoPID(string(b))
}

func fdinfoPID(fdinfo string) (int, error) {
	for line := range strings.Lines(fdinfo) {
		if v, ok := strings.CutPrefix(line, "Pid:"); ok {
			pid, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return 0, fmt.Errorf("proc: pidfd fdinfo: %w", err)
			}
			if pid <= 0 { // -1 once it exited, 0 outside our PID namespace
				return 0, errGone
			}
			return pid, nil
		}
	}
	return 0, errors.New("proc: no Pid in pidfd fdinfo")
}

// PidfdOpen returns a close-on-exec pidfd for pid.
func PidfdOpen(pid int) (int, error) {
	return unix.PidfdOpen(pid, 0)
}

func pidfdLive(fd int) (bool, error) {
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for {
		_, err := unix.Poll(fds, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false, err
		}
		if fds[0].Revents&(unix.POLLNVAL|unix.POLLERR) != 0 {
			return false, errors.New("proc: unusable pidfd")
		}
		return fds[0].Revents == 0, nil
	}
}

// ProbePeerPidfd checks SO_PEERPIDFD on a socket pair. Without it the node
// cannot identify its callers and must not register.
func ProbePeerPidfd() error {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fds[0]); _ = unix.Close(fds[1]) }()
	fd, err := peerPidfd(fds[0])
	if err != nil {
		return fmt.Errorf("proc: SO_PEERPIDFD: %w", err)
	}
	return unix.Close(fd)
}
