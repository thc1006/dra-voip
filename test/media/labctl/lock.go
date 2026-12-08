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

package labctl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// LockName is the lock file in $HOME. There is one lab per host, whatever
// the state directory, so the lock does not live in one.
const LockName = ".dra-voip-lab.lock"

// LockPath returns $HOME/.dra-voip-lab.lock.
func LockPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, LockName), nil
}

// Lock takes the lab lock for command what on stateDir, or fails at once,
// naming the holder. The lock is held until the file is closed.
func Lock(what, stateDir string) (*os.File, error) {
	path, err := LockPath()
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder, _ := os.ReadFile(path)
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("the lab is locked (%s): %s", path, strings.Join(strings.Fields(string(holder)), " "))
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	err = f.Truncate(0)
	if err == nil {
		_, err = fmt.Fprintf(f, "pid %d\ncommand %s\nstate %s\n", os.Getpid(), what, abs)
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return f, nil
}

// InheritedLock takes fd, from the process that started this one, as the
// lab lock: it must be the lock file and its open file description must
// hold the write flock, which /proc/self/fdinfo shows. Flocking it again
// would prove nothing, as a free file locks too. The caller only closes
// the file: unlocking would free the parent's lock as well. The fd is
// closed on exec, so the processes the caller starts do not hold the lock.
func InheritedLock(fd int) (*os.File, error) {
	path, err := LockPath()
	if err != nil {
		return nil, err
	}
	var got, want syscall.Stat_t
	if err := syscall.Fstat(fd, &got); err != nil {
		return nil, fmt.Errorf("lock fd %d: %w", fd, err)
	}
	if err := syscall.Stat(path, &want); err != nil {
		return nil, err
	}
	if got.Dev != want.Dev || got.Ino != want.Ino {
		return nil, fmt.Errorf("fd %d is not the lab lock %s", fd, path)
	}
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err != nil {
		return nil, err
	}
	for l := range strings.Lines(string(info)) {
		f := strings.Fields(l)
		if len(f) >= 5 && f[0] == "lock:" && f[2] == "FLOCK" && f[4] == "WRITE" {
			syscall.CloseOnExec(fd)
			// Made only now: an *os.File closes its fd when collected.
			return os.NewFile(uintptr(fd), path), nil
		}
	}
	return nil, fmt.Errorf("fd %d is the lab lock file but holds no lock", fd)
}
