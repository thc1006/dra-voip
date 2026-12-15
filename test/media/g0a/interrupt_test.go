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

package g0a

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
)

func TestInterrupt(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	if err := interrupt(cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	err := cmd.Wait()
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGINT {
		t.Errorf("sleep ended with %v, want SIGINT", err)
	}
	if err := interrupt(0); err == nil {
		t.Error("interrupt(0) passed")
	}
}

// TestDefaultTcpdumpInterrupt: the podman capture is stopped by g0run's own
// signal, never by a podman command, whose kill AppArmor may refuse.
func TestDefaultTcpdumpInterrupt(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	podman := filepath.Join(t.TempDir(), "podman")
	if err := os.WriteFile(podman, []byte("#!/bin/sh\n: > "+ran+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sleep := exec.Command("sleep", "30")
	if err := sleep.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleep.Process.Kill() })
	err := DefaultTcpdump(&containers.Runtime{Name: podman}).Interrupt(sleep.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := sleep.Wait(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGINT {
		t.Errorf("sleep ended with %v, want SIGINT", err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the interrupt ran podman")
	}
	if err := interrupt(sleep.Process.Pid); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("interrupt of a reaped pid = %v, want ESRCH", err)
	}
}
