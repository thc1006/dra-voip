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

package kind

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/proc/proctest"
)

// TestCommandContextTerm ends the context of a script that traps SIGTERM,
// as cluster.sh create does to delete what it made, and reads what the
// trap printed.
func TestCommandContextTerm(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() {
		WaitFor(30*time.Second, func() bool { _, err := os.Stat(filepath.Join(dir, "trapped")); return err == nil })
		cancel()
	})
	out, err := CommandContext(ctx, dir, "sh", "-c", `trap 'kill $!; echo stopped; exit 3' TERM; touch trapped; sleep 60 >/dev/null 2>&1 & wait`)
	exit, ok := errors.AsType[*exec.ExitError](err)
	if string(out) != "stopped\n" || !ok || exit.ExitCode() != 3 {
		t.Errorf("CommandContext() = %q, %v, want %q and exit status 3", out, err, "stopped\n")
	}
}

// TestCommandContextGroup ends the context of a script whose child holds
// its output, as cluster.sh load's podman push does, and waits for the
// child to go.
func TestCommandContextGroup(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() {
		WaitFor(30*time.Second, func() bool { _, err := os.Stat(filepath.Join(dir, "child")); return err == nil })
		cancel()
	})
	_, err := CommandContext(ctx, dir, "sh", "-c", `sleep 300 & echo $$ >pid; mv pid child; wait`)
	b, _ := os.ReadFile(filepath.Join(dir, "child"))
	pgid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pgid <= 0 || err == nil {
		t.Fatalf("CommandContext() = %v in group %d, want an error and a group", err, pgid)
	}
	if left := proctest.WaitGroup(t, pgid, 10*time.Second); len(left) > 0 {
		t.Errorf("still running 10 s later: %q", left)
	}
}

// TestCommandSignal sends a signal to the process group of a test binary
// whose Command runs a script that traps it, as cluster.sh create does to
// delete what it made, and reads what the trap wrote. The sleep can miss
// a signal sent before its exec, so it must not hold the script's output.
func TestCommandSignal(t *testing.T) {
	if dir := os.Getenv("KIND_TEST_SIGNAL_DIR"); dir != "" {
		_, err := Command(dir, "sh", "-c", `trap 'echo trapped >trap; exit 3' INT TERM; echo $$ >pid; mv pid ready; sleep 60 >/dev/null 2>&1 & wait`)
		time.Sleep(10 * time.Second) //nolint:forbidigo // the signal raised again ends the binary from another thread
		t.Fatalf("Command() = %v, want the test killed by the signal", err)
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCommandSignal$")
			cmd.Env = append(os.Environ(), "KIND_TEST_SIGNAL_DIR="+dir)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			WaitFor(30*time.Second, func() bool { _, err := os.Stat(filepath.Join(dir, "ready")); return err == nil })
			b, _ := os.ReadFile(filepath.Join(dir, "ready"))
			if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 0 {
				defer func() { _ = syscall.Kill(-pid, syscall.SIGKILL) }()
			}
			if err := syscall.Kill(-cmd.Process.Pid, sig); err != nil {
				t.Fatal(err)
			}
			_, trapped := WaitFor(30*time.Second, func() bool { _, err := os.Stat(filepath.Join(dir, "trap")); return err == nil })
			err := cmd.Wait()
			status, _ := cmd.ProcessState.Sys().(syscall.WaitStatus)
			killed := status.Signaled() && status.Signal() == sig
			if !trapped || killed == signal.Ignored(sig) {
				t.Errorf("script trapped %v: %v; test binary ended with %v, want the trap run and the binary killed by %v unless the signal is ignored here",
					sig, trapped, err, sig)
			}
		})
	}
}

// TestCommandWaitDelay runs a script whose child holds its output after it
// ends, and wants Command to give up on the output after waitDelay.
func TestCommandWaitDelay(t *testing.T) {
	defer func(d time.Duration) { waitDelay = d }(waitDelay)
	waitDelay = 500 * time.Millisecond
	start := time.Now()
	out, err := Command(t.TempDir(), "sh", "-c", `sleep 30 & echo $!`)
	took := time.Since(start)
	if pid, _ := strconv.Atoi(strings.TrimSpace(string(out))); pid > 0 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	if !errors.Is(err, exec.ErrWaitDelay) || took > 10*time.Second {
		t.Errorf("Command() = %v after %v, want exec.ErrWaitDelay within 10 s", err, took)
	}
}

// TestCommandClusterTrap ends the context of a cluster.sh whose TERM trap,
// like a stopped create's delete, runs past waitDelay, and reads what the
// trap printed at its end.
func TestCommandClusterTrap(t *testing.T) {
	defer func(d time.Duration) { waitDelay = d }(waitDelay)
	waitDelay = 500 * time.Millisecond
	root := t.TempDir()
	dir := filepath.Join(root, "hack", "kind")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ntrap 'sleep 2; echo deleted; exit 143' TERM\ntouch started\nsleep 60 >/dev/null 2>&1 &\nwait\n"
	if err := os.WriteFile(filepath.Join(dir, "cluster.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() {
		WaitFor(30*time.Second, func() bool { _, err := os.Stat(filepath.Join(root, "started")); return err == nil })
		cancel()
	})
	out, err := CommandContext(ctx, root, "hack/kind/cluster.sh", "create")
	if string(out) != "deleted\n" {
		t.Errorf("CommandContext() = %q, %v, want %q", out, err, "deleted\n")
	}
}
