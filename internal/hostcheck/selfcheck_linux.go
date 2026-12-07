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

package hostcheck

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/sockdiag"
)

func complete(d sockdiag.Dump, err error) error {
	if err == nil && !d.Complete {
		err = errors.New("incomplete dump")
	}
	return err
}

// boundTCP binds a TCP socket to 127.0.0.1 without listening. Kernels
// before 6.8 leave such sockets out of a dump, and the socket scans would
// pass without seeing them.
func boundTCP() (uint64, func(), error) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return 0, nil, err
	}
	var st unix.Stat_t
	err = unix.Bind(fd, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
	if err == nil {
		err = unix.Fstat(fd, &st)
	}
	if err != nil {
		_ = unix.Close(fd)
		return 0, nil, err
	}
	return st.Ino, func() { _ = unix.Close(fd) }, nil
}

func boundSeen(d sockdiag.Dump, err error, ino uint64) error {
	if err != nil {
		return err
	}
	if slices.ContainsFunc(d.Sockets, func(s sockdiag.Socket) bool { return s.Inode == ino }) {
		return nil
	}
	return fmt.Errorf("the dump lacks a bound TCP socket, inode %d", ino)
}

var (
	// startStopped starts this binary as UID 65534, stopped by ptrace at
	// exec, so none of its code runs.
	startStopped = func() (*exec.Cmd, error) {
		cmd := exec.Command("/proc/self/exe")
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: 65534, Gid: 65534},
			Ptrace:     true,
			Pdeathsig:  syscall.SIGKILL,
		}
		return cmd, cmd.Start()
	}
	statPath = func(path string) error {
		var st unix.Stat_t
		return unix.Stat(path, &st)
	}
)

// namespaceAccess reads the network namespace of a process of another
// user, which takes CAP_SYS_PTRACE over it, as the caller checks do.
func namespaceAccess() error {
	runtime.LockOSThread() // the tracer is the thread that started it
	defer runtime.UnlockOSThread()
	cmd, err := startStopped()
	if err != nil {
		return fmt.Errorf("start a process as UID 65534: %w", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	path := fmt.Sprintf("/proc/%d/ns/net", cmd.Process.Pid)
	if err := statPath(path); err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return nil
}
