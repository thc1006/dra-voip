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

const pidfdGetNetNamespace = 0xff04 // _IO(PIDFS_IOCTL_MAGIC, 4)

var errGone = errors.New("proc: process has exited")

var (
	peerPidfd = func(fd int) (int, error) {
		return unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	}
	netnsFD       = func(pidfd int) (int, error) { return unix.IoctlRetInt(pidfd, pidfdGetNetNamespace) }
	initNetNSPath = "/proc/1/ns/net"
)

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

// ProbeNetNSMode returns NetNSIoctl when PIDFD_GET_NET_NAMESPACE works on
// the node's own pidfd, and NetNSProc otherwise.
func ProbeNetNSMode() NetNSMode {
	pidfd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		return NetNSProc
	}
	defer func() { _ = unix.Close(pidfd) }()
	fd, err := netnsFD(pidfd)
	if err != nil {
		return NetNSProc
	}
	_ = unix.Close(fd)
	return NetNSIoctl
}

// SelfNetNS returns the network namespace of the calling process.
func SelfNetNS() (NetNSRef, error) {
	return statNetNS("/proc/self/ns/net")
}

// InitNetNS returns the network namespace of PID 1, which needs privilege
// to read.
func InitNetNS() (NetNSRef, error) {
	return statNetNS(initNetNSPath)
}

func statNetNS(path string) (NetNSRef, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return NetNSRef{}, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return NetNSRef{Dev: st.Dev, Ino: st.Ino}, nil
}

// InHostNetNS reports whether the process of pidfd and pid is in the
// network namespace host. A zero host is an error, never a mismatch.
func InHostNetNS(pidfd, pid int, m NetNSMode, host NetNSRef) (bool, error) {
	if host == (NetNSRef{}) {
		return false, errors.New("proc: no host network namespace to compare with")
	}
	var ref NetNSRef
	switch m {
	case NetNSIoctl:
		fd, err := netnsFD(pidfd)
		if err != nil {
			return false, fmt.Errorf("proc: PIDFD_GET_NET_NAMESPACE: %w", err)
		}
		var st unix.Stat_t
		err = unix.Fstat(fd, &st)
		_ = unix.Close(fd)
		if err != nil {
			return false, err
		}
		ref = NetNSRef{Dev: st.Dev, Ino: st.Ino}
	case NetNSProc:
		var err error
		if ref, err = statNetNS("/proc/" + strconv.Itoa(pid) + "/ns/net"); err != nil {
			return false, err
		}
		// The PID names the pidfd's process only while that one lives.
		if live, err := pidfdLive(pidfd); err != nil || !live {
			return false, errors.Join(errGone, err)
		}
	default:
		return false, fmt.Errorf("proc: network namespace mode %d", m)
	}
	return ref == host, nil
}
