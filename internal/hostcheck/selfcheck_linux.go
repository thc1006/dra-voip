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
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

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
