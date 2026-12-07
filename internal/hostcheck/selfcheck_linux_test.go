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
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestNamespaceAccessNeedsPrivilege(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs as root")
	}
	if err := namespaceAccess(); err == nil {
		t.Fatal("read another user's namespace without privilege")
	}
}

// TestNamespaceAccessReadsTheChild runs the check on a stopped child of
// the test's own user, which needs no privilege, and kills it after.
func TestNamespaceAccessReadsTheChild(t *testing.T) {
	oldStart, oldStat := startStopped, statPath
	t.Cleanup(func() { startStopped, statPath = oldStart, oldStat })
	var pid int
	startStopped = func() (*exec.Cmd, error) {
		cmd := exec.Command("/proc/self/exe")
		cmd.SysProcAttr = &syscall.SysProcAttr{Ptrace: true, Pdeathsig: syscall.SIGKILL}
		err := cmd.Start()
		if err == nil {
			pid = cmd.Process.Pid
		}
		return cmd, err
	}
	if err := namespaceAccess(); err != nil {
		t.Fatalf("own child: %v", err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("child %d left behind: %v", pid, err)
	}
	statPath = func(string) error { return syscall.EACCES }
	if err := namespaceAccess(); !errors.Is(err, syscall.EACCES) {
		t.Errorf("unreadable namespace: %v", err)
	}
}
