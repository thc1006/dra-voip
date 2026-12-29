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

package x04

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// startLab starts labCmd's command in a process group of its own, as the
// G3 runner does, with the lab lock as fd 3, and returns once it is in
// row. lock is the lock's file, which nothing else holds then.
func startLab(t *testing.T, variant, row string, env ...string) (cmd *exec.Cmd, log, out, lock string) {
	t.Helper()
	cmd, log, out = labCmd(t, variant, "60", env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	lock = filepath.Join(t.TempDir(), "lock")
	f, err := os.Create(lock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	cmd.ExtraFiles = []*os.File{f}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	poll(t, "row "+row, func() bool { return strings.Contains(read(filepath.Join(out, "steps.txt")), " row "+row+"\n") })
	return cmd, log, out, lock
}

// poll waits at most a minute for ok.
func poll(t *testing.T, what string, ok func() bool) {
	t.Helper()
	end := time.After(time.Minute)
	for !ok() {
		select {
		case <-end:
			t.Fatalf("no %s within a minute", what)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// ended waits for cmd, and then for the rest of its process group.
func ended(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait() // the caller judges what it left
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("the driver still runs after a minute")
	}
	poll(t, "end of the driver's process group", func() bool { return syscall.Kill(-cmd.Process.Pid, 0) != nil })
}

// TestX04LabStopped stops the driver as the G3 runner does, with TERM to
// its process group, while call b is up and injector runs.
func TestX04LabStopped(t *testing.T) {
	cmd, log, out, _ := startLab(t, "stale-sender", "12", "FAKE_NO_CLEANING=1")
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	ended(t, cmd)
	calls := read(log)
	for _, want := range []string{"forge stopped\n", "sipcase stopped b\n", "labcap stopped\n"} {
		if !strings.Contains(calls, want) {
			t.Errorf("calls\n%s\nwant %q", calls, want)
		}
	}
	if steps := read(filepath.Join(out, "steps.txt")); strings.Contains(steps, "missed ") || strings.Contains(steps, " done\n") {
		t.Errorf("steps\n%s\nwant neither missed nor done", steps)
	}
	for _, f := range []string{"calls/b/exit", "labcap.exit", "journal-worker-a-u-relay-a.ng.journal"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Error(err)
		}
	}
}

// TestX04LabLimits has the driver, and then its exit with a call that
// does not stop, take longer than they may.
func TestX04LabLimits(t *testing.T) {
	cmd, _, out := labCmd(t, "main", "60", "X04_LIMIT=1s", "FAKE_NO_READY=1")
	b, err := cmd.CombinedOutput()
	if cmd.ProcessState.ExitCode() != 124 || strings.Contains(read(filepath.Join(out, "steps.txt")), " done\n") {
		t.Errorf("a driver longer than X04_LIMIT ended with %v, want status 124; output\n%s", err, b)
	}
	cmd, _, _, _ = startLab(t, "main", "6", "X04_EXIT=2s", "FAKE_DEAF_CALL=1", "FAKE_STUCK=b-invite")
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	ended(t, cmd)
	// A TERM within the exit, as when the limit passes there, does not cut it short.
	if calls, _, _ := driver(t, `at_exit 'echo cleaned >>"$calls"'
at_exit 'kill $$; command sleep 0.2'
`); !strings.Contains(calls, "cleaned\n") {
		t.Errorf("a TERM within the exit cut it short, calls\n%s", calls)
	}
	for name, script := range map[string]string{
		"as the exit starts":          `trap 'kill $$; drv_exit' EXIT`,
		"as a pipeline starts":        `s() { command sleep 0.02; false; }; { kill $$; false; } | s | s | s | s | s | s | s || true`,
		"to a subshell with its trap": `(eval "$(trap -p TERM)"; kill "$BASHPID")`,
	} {
		if calls, _, ok := driver(t, `at_exit 'echo cleaned >>"$calls"'`+"\n"+script); ok || strings.Count(calls, "cleaned\n") != 1 {
			t.Errorf("a TERM %s: ok %t, calls\n%s\nwant a failure and the exit commands run once", name, ok, calls)
		}
	}
	// Nor does the second of two in a row, which timeout sends: one to the
	// driver and one to its group.
	if calls, _, _ := driver(t, `for _ in {1..40}; do
  (at_exit 'echo cleaned >>"$calls"'; drv_up; d=$BASHPID; (kill "$d"; kill "$d"); command sleep 0.1) || true
done
`); strings.Count(calls, "cleaned\n") != 40 {
		t.Errorf("of 40 drivers with two TERMs %d ran their exit commands", strings.Count(calls, "cleaned\n"))
	}
}

// TestX04LabLock kills the driver alone: what it started in the
// background must not go on holding the lab lock.
func TestX04LabLock(t *testing.T) {
	cmd, _, _, lock := startLab(t, "main", "6", "FAKE_STUCK=b-invite")
	children, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%[1]d/children", cmd.Process.Pid))
	pid, errPID := strconv.Atoi(strings.TrimSpace(string(children)))
	if err != nil || errPID != nil {
		t.Fatalf("the children of timeout are %q, %v", children, err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	f, err := os.Open(lock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	poll(t, "free lab lock", func() bool { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil })
	if err := syscall.Kill(-cmd.Process.Pid, 0); err != nil {
		t.Errorf("the driver left nothing in the background, so the test shows nothing: %v", err)
	}
}
