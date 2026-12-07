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
	"io/fs"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Identity names a process across PID reuse and reboots.
type Identity struct {
	PID          int
	StartTicks   uint64
	BootID       string
	PIDNamespace uint64
}

func procPath(pid int, name string) string {
	return "/proc/" + strconv.Itoa(pid) + "/" + name
}

func bootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b)), err
}

func identify(pid int) (Identity, error) {
	b, err := os.ReadFile(procPath(pid, "stat"))
	if err != nil {
		return Identity{}, err
	}
	ticks, err := startTicks(b)
	if err != nil {
		return Identity{}, err
	}
	boot, err := bootID()
	if err != nil {
		return Identity{}, err
	}
	var ns unix.Stat_t
	if err := unix.Stat(procPath(pid, "ns/pid"), &ns); err != nil {
		return Identity{}, &os.PathError{Op: "stat", Path: procPath(pid, "ns/pid"), Err: err}
	}
	return Identity{PID: pid, StartTicks: ticks, BootID: boot, PIDNamespace: ns.Ino}, nil
}

var openPidfd = func(pid int) (int, error) { return unix.PidfdOpen(pid, 0) }

// Alive reports whether the process i names still runs: same boot, same
// start time and PID namespace, and a pidfd that has not signaled exit.
func (i Identity) Alive() (bool, error) {
	if i.PID <= 0 || i.BootID == "" || i.PIDNamespace == 0 {
		return false, errors.New("proc: incomplete process identity")
	}
	boot, err := bootID()
	if err != nil {
		return false, err
	}
	if boot != i.BootID {
		return false, nil
	}
	// The PID may now name a thread that does not lead its thread group:
	// EINVAL up to Linux 6.15, ENOENT from 6.16.
	fd, err := openPidfd(i.PID)
	if errors.Is(err, unix.ESRCH) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(fd) }()
	now, err := identify(i.PID)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if now != i {
		return false, nil
	}
	return pidfdLive(fd)
}

// SendKill sends SIGKILL to the process of pidfd.
func SendKill(pidfd int) error {
	return unix.PidfdSendSignal(pidfd, unix.SIGKILL, nil, 0)
}
