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
	"context"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// startFollowed starts dravoip-x on f with a log stream that prints
// G2-READY and then nothing.
func startFollowed(t *testing.T, f *fake) *containers.Runtime {
	t.Helper()
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	rt.Cmd = f.runtime().Cmd
	rt.Attach = func(ctx context.Context, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "echo G2-READY >&2; exec sleep 60")
	}
	if err := rt.Start(t.Context(), containers.Spec{Name: "dravoip-x", Image: "img", FollowLogs: true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rt.Remove(context.Background(), "dravoip-x"); err != nil {
			t.Error(err)
		}
	})
	return rt
}

// WaitLog reads the stream of a container started with FollowLogs, so a
// podman logs slower than the wait does not lose it the line (#3036).
func TestWaitLogFollowed(t *testing.T) {
	f := newFake(t).on("run -d", fixed("", nil)).on("rm -f dravoip-x", fixed("", nil)).hang("logs dravoip-x")
	rt := startFollowed(t, f)
	if err := WaitLog(t.Context(), rt, "dravoip-x", "G2-READY", 2*time.Second); err != nil {
		t.Error(err)
	}
	if calls := f.calls(); slices.Contains(calls, "logs dravoip-x") {
		t.Errorf("calls %q, want no podman logs", calls)
	}
}

// If the stream lacks the line at the end of the wait and podman logs has
// it, LogWith returns the output of podman logs.
func TestWaitLogStreamShort(t *testing.T) {
	f := newFake(t).on("run -d", fixed("", nil)).on("rm -f dravoip-x", fixed("", nil)).
		on("logs dravoip-x", fixed("G2-READY\nG2-DROP\n", nil))
	rt := startFollowed(t, f)
	log, err := LogWith(t.Context(), rt, "dravoip-x", "G2-DROP", 500*time.Millisecond)
	if err != nil || string(log) != "G2-READY\nG2-DROP\n" {
		t.Errorf("LogWith = %q, %v; want podman logs' two lines", log, err)
	}
}

// A line in neither the stream nor podman logs fails the wait, which shows
// podman logs' last lines.
func TestWaitLogTrueMiss(t *testing.T) {
	f := newFake(t).on("run -d", fixed("", nil)).on("rm -f dravoip-x", fixed("", nil)).
		on("logs dravoip-x", fixed("G2-READY\nFROM-PODMAN-LOGS\n", nil))
	rt := startFollowed(t, f)
	wantErr(t, WaitLog(t.Context(), rt, "dravoip-x", "G2-DROP", 500*time.Millisecond), "G2-DROP", "FROM-PODMAN-LOGS")
}

// A podman logs that hangs after the wait is cut short, and says so.
func TestWaitLogLogsHang(t *testing.T) {
	f := newFake(t).on("run -d", fixed("", nil)).on("rm -f dravoip-x", fixed("", nil)).hang("logs dravoip-x")
	rt := startFollowed(t, f)
	done, err := within(5*time.Second, func() error {
		return WaitLog(t.Context(), rt, "dravoip-x", "G2-DROP", 500*time.Millisecond)
	})
	if !done {
		t.Fatal("WaitLog of 500ms still waits after 5s")
	}
	wantErr(t, err, "G2-DROP", "podman logs")
}
