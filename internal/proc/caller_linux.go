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
	"io/fs"
	"os"
	"slices"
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

// CgroupReader returns the contents of /proc/<pid>/cgroup.
type CgroupReader func(pid int) (string, error)

// ReadCgroup reads /proc/<pid>/cgroup.
func ReadCgroup(pid int) (string, error) {
	b, err := os.ReadFile(procPath(pid, "cgroup"))
	return string(b), err
}

// CheckFailure names the caller check that refused a process.
type CheckFailure string

const (
	FailNetNS  CheckFailure = "netns"
	FailNSpid  CheckFailure = "nspid"
	FailCgroup CheckFailure = "cgroup"
	FailGone   CheckFailure = "gone"
)

// CallerError is a refused caller.
type CallerError struct {
	Check CheckFailure
	Err   error
}

func (e *CallerError) Error() string {
	return "proc: caller check " + string(e.Check) + ": " + e.Err.Error()
}

func (e *CallerError) Unwrap() error { return e.Err }

func refuse(check CheckFailure, err error) *CallerError {
	if errors.Is(err, errGone) || errors.Is(err, unix.ESRCH) || errors.Is(err, fs.ErrNotExist) {
		check = FailGone
	}
	return &CallerError{Check: check, Err: err}
}

// CheckCaller checks that the process of pidfd and pid runs in the network
// namespace host, in a cgroup of the Pod podUID and of no other Pod, as PID 1
// of a PID namespace one level below the host's, and that it was still alive
// after these reads. The caller's UID is not checked.
func CheckCaller(pidfd, pid int, podUID string, m NetNSMode, host NetNSRef, cg CgroupReader) (Identity, error) {
	in, err := InHostNetNS(pidfd, pid, m, host)
	if err != nil {
		return Identity{}, refuse(FailNetNS, err)
	}
	if !in {
		return Identity{}, refuse(FailNetNS, fmt.Errorf("process %d is not in the host network namespace", pid))
	}
	cgroup, err := cg(pid)
	if err != nil {
		return Identity{}, refuse(FailCgroup, err)
	}
	// One Pod only: a process that may create cgroups could add pod<uid>
	// of another Pod below its own.
	if uids := PodUIDsInCgroup(cgroup); len(uids) == 0 || slices.ContainsFunc(uids, func(u string) bool { return u != podUID }) {
		return Identity{}, refuse(FailCgroup, fmt.Errorf("cgroup %q does not name Pod %s alone", strings.TrimSpace(cgroup), podUID))
	}
	status, err := os.ReadFile(procPath(pid, "status"))
	if err != nil {
		return Identity{}, refuse(FailNSpid, err)
	}
	if !privateInit(string(status), pid) {
		return Identity{}, refuse(FailNSpid, fmt.Errorf("process %d is not PID 1 one namespace down", pid))
	}
	id, err := identify(pid)
	if err != nil {
		return Identity{}, refuse(FailNSpid, err)
	}
	if live, err := pidfdLive(pidfd); err != nil || !live {
		return Identity{}, refuse(FailGone, errors.Join(errGone, err))
	}
	return id, nil
}

func procPath(pid int, name string) string {
	return "/proc/" + strconv.Itoa(pid) + "/" + name
}

// HoldsSocket reports whether process pid has the socket inode open.
func HoldsSocket(pid int, inode uint64) (bool, error) {
	dir := procPath(pid, "fd/")
	fds, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	want := "socket:[" + strconv.FormatUint(inode, 10) + "]"
	for _, fd := range fds {
		if l, _ := os.Readlink(dir + fd.Name()); l == want {
			return true, nil
		}
	}
	return false, nil
}

func bootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b)), err
}

// ReadStartTicks returns the start time of process pid in clock ticks
// after boot.
func ReadStartTicks(pid int) (uint64, error) {
	b, err := os.ReadFile(procPath(pid, "stat"))
	if err != nil {
		return 0, err
	}
	return StartTicks(b)
}

func identify(pid int) (Identity, error) {
	ticks, err := ReadStartTicks(pid)
	if err != nil {
		return Identity{}, err
	}
	boot, err := bootID()
	if err != nil {
		return Identity{}, err
	}
	ns, err := PIDNamespace(pid)
	if err != nil {
		return Identity{}, err
	}
	return Identity{PID: pid, StartTicks: ticks, BootID: boot, PIDNamespace: ns}, nil
}

// PIDNamespace returns the inode of the PID namespace of process pid.
func PIDNamespace(pid int) (uint64, error) {
	var ns unix.Stat_t
	if err := unix.Stat(procPath(pid, "ns/pid"), &ns); err != nil {
		return 0, &os.PathError{Op: "stat", Path: procPath(pid, "ns/pid"), Err: err}
	}
	return ns.Ino, nil
}

var openPidfd = func(pid int) (int, error) { return unix.PidfdOpen(pid, 0) }

// Alive reports whether the process i names still runs: same boot, same
// start time and PID namespace, and a pidfd that has not signaled exit.
// An identity stored before a restart has no PID namespace; the boot and
// start time name the process (design L286).
func (i Identity) Alive() (bool, error) {
	if i.PID <= 0 || i.BootID == "" {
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
	if i.PIDNamespace == 0 {
		now.PIDNamespace = 0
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
