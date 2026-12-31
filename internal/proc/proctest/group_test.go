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

package proctest_test

import (
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/proc/proctest"
)

// startGroup runs script in a process group of its own and returns once it
// has printed a line.
func startGroup(t *testing.T, script string) *exec.Cmd {
	t.Helper()
	c := exec.Command("sh", "-c", script)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL); _ = c.Wait() })
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestWaitGroupZombie(t *testing.T) {
	c := startGroup(t, "echo; exec sleep 120")
	if left := proctest.WaitGroup(t, c.Process.Pid, 0); len(left) != 1 || proctest.Exited(c.Process.Pid) {
		t.Errorf("left %q, Exited %v; want the sleep and false", left, proctest.Exited(c.Process.Pid))
	}
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	// Not reaped before the cleanup.
	if left := proctest.WaitGroup(t, c.Process.Pid, 20*time.Second); len(left) > 0 {
		t.Errorf("left %q, want the zombie to count as gone", left)
	}
	if err := syscall.Kill(-c.Process.Pid, 0); err != nil || !proctest.Exited(c.Process.Pid) {
		t.Errorf("signal 0 to the group: %v, Exited %v; want the zombie found and true", err, proctest.Exited(c.Process.Pid))
	}
	_ = c.Wait()
	if !proctest.Exited(c.Process.Pid) {
		t.Error("Exited is false for a reaped process")
	}
}

func TestWaitGroupChild(t *testing.T) {
	c := startGroup(t, "sleep 120 >&2 & echo; wait")
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait()
	left := proctest.WaitGroup(t, c.Process.Pid, 100*time.Millisecond)
	if len(left) != 1 {
		t.Errorf("left %q, want the child of the killed leader", left)
	}
}
