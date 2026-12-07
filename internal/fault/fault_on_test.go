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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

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
		`[{"point": "prepare/after_cas", "action": "delay", "delay": "1ms", "count": 1}]`,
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
