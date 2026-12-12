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

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// useTempLock points the run lock at a directory of the test and returns
// its path.
func useTempLock(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := lockDir
	lockDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { lockDir = old })
	return filepath.Join(dir, lockName)
}

// tryLock takes and lets go of the run lock, or returns why it could not.
func tryLock(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// holdLock takes the run lock at path as run "pid 1 variant" until the
// test ends.
func holdLock(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err == nil {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err == nil {
		_, err = f.WriteString("pid 1 variant\n")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
}

// wrapRunM01 calls before ahead of the RunM01 that fakeRun set.
func wrapRunM01(before func()) {
	inner := runM01
	runM01 = func(ctx context.Context, rt *containers.Runtime, td g0a.Tcpdump, tp topology.Topology, dir, runID string, c g0a.Call) (g0a.Session, error) {
		before()
		return inner(ctx, rt, td, tp, dir, runID, c)
	}
}

func TestRunHoldsLock(t *testing.T) {
	path := useTempLock(t)
	var during, after error
	var holder []byte
	fakeRun(t, []g0a.Check{{Name: "sip bye answered"}}, func() { after = tryLock(path) })
	wrapRunM01(func() {
		during = tryLock(path)
		holder, _ = os.ReadFile(path)
	})
	if code, _, stderr := run2("m01", "-out", filepath.Join(t.TempDir(), "run")); code != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
	}
	if !errors.Is(during, syscall.EWOULDBLOCK) || after != nil {
		t.Errorf("flock during the run: %v, during the analysis: %v; want %v and none", during, after, syscall.EWOULDBLOCK)
	}
	if want := fmt.Sprintf("pid %d m01\n", os.Getpid()); string(holder) != want {
		t.Errorf("lock file %q during the run, want %q", holder, want)
	}
}

func TestRunLockHeld(t *testing.T) {
	holdLock(t, useTempLock(t))
	fakeRun(t, []g0a.Check{{Name: "sip bye answered"}}, func() {})
	ran := false
	wrapRunM01(func() { ran = true })
	out := filepath.Join(t.TempDir(), "run")
	code, _, stderr := run2("m01", "-out", out)
	if want := "g0run: another G0a run (pid 1 variant) holds the run lock\n"; code != 1 || ran || !strings.HasSuffix(stderr, want) {
		t.Errorf("exit %d, run started: %v, stderr %q; want 1, no run and %q last", code, ran, stderr, want)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s: %v; want no run directory", out, err)
	}
}
