//go:build dravoip_faults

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

package fault

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// killDirEnv makes the test binary run PrepareAfterCAS in that directory
// and exit, for the kill action.
const killDirEnv = "DRAVOIP_FAULT_KILL_DIR"

func TestMain(m *testing.M) {
	if dir := os.Getenv(killDirEnv); dir != "" {
		Dir = dir
		if err := Point(PrepareAfterCAS); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(3)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// faults points Dir at a new directory with faults.json, if not empty.
func faults(t *testing.T, json string) string {
	t.Helper()
	dir := t.TempDir()
	old := Dir
	Dir = dir
	t.Cleanup(func() { Dir = old })
	if json != "" {
		if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(json), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func hits(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "fault-hits.log"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func checkHits(t *testing.T, dir string, want ...string) {
	t.Helper()
	if got := hits(t, dir); !slices.Equal(got, want) {
		t.Errorf("hits %q, want %q", got, want)
	}
}

func TestPointDir(t *testing.T) {
	if Dir != "/var/lib/dra-voip" {
		t.Errorf("Dir %q", Dir)
	}
	// A test that leaves Dir as it is must not read the host's file.
	if err := Point(PrepareAfterCAS); err == nil {
		t.Error("Point read the default Dir in a test")
	}
}

func TestSetDir(t *testing.T) {
	old := Dir
	t.Cleanup(func() { Dir = old })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "faults.json"), []byte(`[{"point": "sync/after-cas", "action": "error", "errno": 5, "count": 1}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A point may run meanwhile: -race checks that SetDir takes the lock.
	done := make(chan error, 1)
	go func() { done <- Point(HeartbeatAfterCAS) }()
	SetDir(dir)
	if err := <-done; err != nil && err.Error() != "fault: a test must set Dir" {
		t.Errorf("point during SetDir: %v", err)
	}
	if err := Point(SyncAfterCAS); !errors.Is(err, syscall.EIO) {
		t.Errorf("Point(%s) = %v, want EIO from %s", SyncAfterCAS, err, dir)
	}
	checkHits(t, dir, "sync/after-cas error")
}

func TestPointActions(t *testing.T) {
	t.Run("no faults.json", func(t *testing.T) {
		dir := faults(t, "")
		if err := Point(PrepareAfterCAS); err != nil {
			t.Fatal(err)
		}
		checkHits(t, dir)
	})

	t.Run("delay, once", func(t *testing.T) {
		dir := faults(t, `[{"point": "prepare/after-intent", "action": "delay", "delay": "200ms", "count": 1}]`)
		start := time.Now()
		if err := Point(PrepareAfterIntent); err != nil || time.Since(start) < 200*time.Millisecond {
			t.Errorf("returned %v after %v", err, time.Since(start))
		}
		start = time.Now()
		if err := Point(PrepareAfterIntent); err != nil || time.Since(start) >= 200*time.Millisecond {
			t.Errorf("used up, returned %v after %v", err, time.Since(start))
		}
		checkHits(t, dir, "prepare/after-intent delay")
	})

	t.Run("error, twice", func(t *testing.T) {
		dir := faults(t, `[{"point": "sync/after-cas", "action": "error", "errno": 28, "count": 2},
			{"point": "heartbeat/after-cas", "action": "error", "errno": 5, "count": 1}]`)
		for i, fire := range []bool{true, true, false} {
			err := Point(SyncAfterCAS)
			if errors.Is(err, syscall.ENOSPC) != fire || !fire && err != nil {
				t.Errorf("call %d: %v", i+1, err)
			}
		}
		if err := Point(HeartbeatAfterCAS); !errors.Is(err, syscall.EIO) {
			t.Errorf("errno 5: %v", err)
		}
		checkHits(t, dir, "sync/after-cas error", "sync/after-cas error", "heartbeat/after-cas error")
	})
}

// A request that the filters do not match leaves no hit and uses no count.
func TestPointCallFilters(t *testing.T) {
	for _, tc := range []struct {
		name, filter    string
		command, callID string // of the first request, which must not fire
	}{
		{"command", `"command": "offer"`, "delete", "m14h-1"},
		{"call", `"call": "m14h-"`, "offer", "c1"},
		{"both, command", `"command": "offer", "call": "m14h-"`, "delete", "m14h-1"},
		{"both, call", `"command": "offer", "call": "m14h-"`, "offer", "c1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := faults(t, `[{"point": "journal/write", "action": "error", "errno": 5, "count": 1, `+tc.filter+`}]`)
			if err := PointCall(JournalWrite, tc.command, tc.callID); err != nil {
				t.Errorf("PointCall(%q, %q) = %v, want nil", tc.command, tc.callID, err)
			}
			// Point matches no filter.
			if err := Point(JournalWrite); err != nil {
				t.Errorf("Point = %v, want nil", err)
			}
			checkHits(t, dir)
			if err := PointCall(JournalWrite, "offer", "m14h-1"); !errors.Is(err, syscall.EIO) {
				t.Errorf("PointCall(offer, m14h-1) = %v, want EIO", err)
			}
			if err := PointCall(JournalWrite, "offer", "m14h-2"); err != nil {
				t.Errorf("used up: PointCall = %v, want nil", err)
			}
			checkHits(t, dir, "journal/write error")
		})
	}
}

func TestPointRefusesBadFaults(t *testing.T) {
	const ok = `{"point": "prepare/after-cas", "action": "delay", "delay": "1ms", "count": 1}`
	for _, bad := range []string{
		`[{"point": "prepare/after-cas", "action": "explode", "count": 1}]`,
		`[{"point": "prepare/after-cas", "action": "delay", "delay": "1ms", "count": 0}]`,
		`[{"point": "prepare/after-cas", "action": "delay", "delay": "1ms", "count": 1, "signal": 9}]`,
		`[{"point": "prepare/after-cas", "action": "delay", "delay": "soon", "count": 1}]`,
		`[{"point": "prepare/after-cas", "action": "delay", "delay": "-5s", "count": 1}]`,
		`[{"point": "prepare/after-cas", "action": "delay", "count": 1}]`,
		`[{"point": "prepare/after-cas", "action": "delay", "delay": "1ms", "errno": 5, "count": 1}]`,
		`[{"point": "prepare/after-cas", "action": "error", "count": 1}]`,
		`[{"point": "prepare/after-cas", "action": "error", "errno": 5, "delay": "1ms", "count": 1}]`,
		`[{"point": "prepare/after-cas", "action": "kill", "errno": 5, "count": 1}]`,
		`[{"point": "prepare/after-cas", "action": "pause", "count": 1}]`,
		`[{"point": "prepare/after-cas", "action": "pause", "file": "/x", "delay": "1ms", "count": 1}]`,
		`[{"point": "prepare/after-cas", "action": "corrupt", "file": "/x", "count": 1}]`,
		`[{"point": "prepare/after_cas", "action": "delay", "delay": "1ms", "count": 1}]`,
		`[{"point": "gate/request-read", "action": "pause", "file": "/x", "count": 1}]`,
		`[{"point": "gate/request-read", "action": "pause", "file": "/x", "call": "c1", "count": 1}]`,
		"[" + ok + ", " + ok + "]",
		ok,
		"[" + ok + "] []",
		"null",
	} {
		dir := faults(t, bad)
		// Any point fails, not only the one named.
		if err := Point(HeartbeatAfterCAS); err == nil {
			t.Errorf("%s: no error", bad)
		}
		checkHits(t, dir)
	}
}

func TestPointProcessActions(t *testing.T) {
	t.Run("corrupt", func(t *testing.T) {
		dir := faults(t, `[{"point": "prepare/readback", "action": "corrupt", "count": 2}]`)
		data := []byte("{}")
		if err := PointData(PrepareReadback, data); err != nil || string(data) == "{}" || data[1] != '}' {
			t.Errorf("data %q, error %v", data, err)
		}
		if err := Point(PrepareReadback); err == nil {
			t.Error("corrupt without data succeeded")
		}
		if err := PointData(PrepareAfterCAS, data); err != nil {
			t.Errorf("point without a fault: %v", err)
		}
		checkHits(t, dir, "prepare/readback corrupt")
	})

	t.Run("pause", func(t *testing.T) {
		dir := faults(t, "")
		resume := filepath.Join(dir, "resume")
		if err := os.WriteFile(filepath.Join(dir, "faults.json"),
			[]byte(`[{"point": "unprepare/after-revoke", "action": "pause", "file": "`+resume+`", "count": 1}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- Point(UnprepareAfterRevoke) }()
		for deadline := time.Now().Add(10 * time.Second); len(hits(t, dir)) == 0; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("no hit logged")
			}
		}
		select {
		case err := <-done:
			t.Fatalf("returned %v before the file appeared", err)
		case <-time.After(200 * time.Millisecond):
		}
		checkHits(t, dir, "unprepare/after-revoke pause")
		if err := os.WriteFile(resume, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("still paused after the file appeared")
		}
	})

	t.Run("kill, once", func(t *testing.T) {
		dir := faults(t, `[{"point": "prepare/after-cas", "action": "kill", "count": 1}]`)
		run := func() error {
			cmd := exec.Command(os.Args[0], "-test.run=^$")
			cmd.Env = append(os.Environ(), killDirEnv+"="+dir)
			return cmd.Run()
		}
		var exit *exec.ExitError
		if err := run(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("first run: %v", err)
		}
		checkHits(t, dir, "prepare/after-cas kill")
		// The hit log keeps the count across restarts.
		if err := run(); err != nil {
			t.Fatalf("second run: %v", err)
		}
		checkHits(t, dir, "prepare/after-cas kill")
	})
}

func TestReorderOnlyAtRegisterEarly(t *testing.T) {
	dir := faults(t, `[{"point": "start/register-early", "action": "reorder", "count": 1}]`)
	if err := Point(StartRegisterEarly); !errors.Is(err, ErrReorder) {
		t.Errorf("first hit: %v", err)
	}
	if err := Point(StartRegisterEarly); err != nil {
		t.Errorf("used up: %v", err)
	}
	checkHits(t, dir, "start/register-early reorder")

	for _, bad := range []string{
		`[{"point": "prepare/after-cas", "action": "reorder", "count": 1}]`,
		`[{"point": "files/after-claims-dir-fsync", "action": "reorder", "count": 1}]`,
		`[{"point": "start/register-early", "action": "reorder", "delay": "1ms", "count": 1}]`,
	} {
		dir := faults(t, bad)
		if err := Point(StartRegisterEarly); err == nil || errors.Is(err, ErrReorder) {
			t.Errorf("%s: %v", bad, err)
		}
		checkHits(t, dir)
	}
}

func TestDropOnlyAtOfferReplyLost(t *testing.T) {
	for _, tc := range []struct {
		e    entry
		want bool
	}{
		{entry{Point: GateOfferReplyLost, Action: "drop", Count: 1}, true},
		{entry{Point: GateOfferAdmitted, Action: "drop", Count: 1}, false},
		{entry{Point: GateOfferReplyLost, Action: "drop", Count: 1, File: "/x"}, false},
		{entry{Point: GateOfferReplyLost, Action: "drop", Count: 1, Delay: "1ms"}, false},
		{entry{Point: GateOfferReplyLost, Action: "drop", Count: 1, Errno: 5}, false},
	} {
		if got := tc.e.valid(); got != tc.want {
			t.Errorf("%+v: valid() = %v, want %v", tc.e, got, tc.want)
		}
	}
}

func TestHoldOnlyAtOwnDeleteHeld(t *testing.T) {
	for _, tc := range []struct {
		e    entry
		want bool
	}{
		{entry{Point: GateOwnDeleteHeld, Action: "hold", Count: 1, File: "/x"}, true},
		{entry{Point: GateOwnDeleteHeld, Action: "hold", Count: 1}, false},
		{entry{Point: GateOfferAdmitted, Action: "hold", Count: 1, File: "/x"}, false},
		{entry{Point: GateOwnDeleteHeld, Action: "hold", Count: 1, File: "/x", Delay: "1ms"}, false},
		{entry{Point: GateOwnDeleteHeld, Action: "hold", Count: 1, File: "/x", Errno: 5}, false},
	} {
		if got := tc.e.valid(); got != tc.want {
			t.Errorf("%+v: valid() = %v, want %v", tc.e, got, tc.want)
		}
	}
}

func TestRollbackReplyHeldOneCallDelay(t *testing.T) {
	for _, tc := range []struct {
		e    entry
		want bool
	}{
		{entry{Point: GateRollbackReplyHeld, Action: "delay", Delay: "1s", Call: "c1", Count: 1}, true},
		{entry{Point: GateRollbackReplyHeld, Action: "delay", Delay: "1s", Count: 1}, false},
		{entry{Point: GateRollbackReplyHeld, Action: "pause", File: "/x", Call: "c1", Count: 1}, false},
		{entry{Point: GateRollbackReplyHeld, Action: "error", Errno: 5, Call: "c1", Count: 1}, false},
		{entry{Point: GateRollbackReplyHeld, Action: "kill", Call: "c1", Count: 1}, false},
	} {
		if got := tc.e.valid(); got != tc.want {
			t.Errorf("%+v: valid() = %v, want %v", tc.e, got, tc.want)
		}
	}
}

func TestHoldReleased(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	dir := faults(t, `[{"point": "gate/own-delete-held", "call": "c1", "action": "hold", "file": "`+release+`", "count": 1}]`)
	if err := PointCall(GateOwnDeleteHeld, "delete", "c1"); !errors.Is(err, ErrHold) {
		t.Fatalf("PointCall = %v, want ErrHold", err)
	}
	checkHits(t, dir, "gate/own-delete-held hold")
	if Released(GateOwnDeleteHeld) {
		t.Error("Released before the file exists = true, want false")
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !Released(GateOwnDeleteHeld) {
		t.Error("Released once the file exists = false, want true")
	}
}

func TestReleasedWithoutEntry(t *testing.T) {
	faults(t, "")
	if !Released(GateOwnDeleteHeld) {
		t.Error("Released without faults.json = false, want true")
	}
	faults(t, `[{"point": "gate/offer-admitted", "action": "pause", "file": "/nonexistent", "count": 1}]`)
	if !Released(GateOwnDeleteHeld) {
		t.Error("Released without an entry for the point = false, want true")
	}
	faults(t, "[")
	if !Released(GateOwnDeleteHeld) {
		t.Error("Released with a bad faults.json = false, want true")
	}
}
