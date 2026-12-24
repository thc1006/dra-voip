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
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/runjson"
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
// test ends or the returned file is closed.
func holdLock(t *testing.T, path string) *os.File {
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
	return f
}

// wrapRunM01 calls before ahead of the RunM01 that fakeRun set.
func wrapRunM01(before func()) {
	inner := runM01
	runM01 = func(ctx context.Context, rt *containers.Runtime, td g0a.Tcpdump, tp topology.Topology, dir, runID string, c g0a.Call, v kamailiocfg.Variant) (g0a.Session, error) {
		before()
		return inner(ctx, rt, td, tp, dir, runID, c, v)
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

func TestRunWaitsForLock(t *testing.T) {
	f := holdLock(t, useTempLock(t))
	fakeRun(t, []g0a.Check{{Name: "sip bye answered"}}, func() {})
	// The other run lets the lock go after the second failed try.
	tries := 0
	old := lockTick
	lockTick = func() <-chan time.Time {
		tries++
		if tries == 2 {
			_ = f.Close()
		}
		c := make(chan time.Time, 1)
		c <- time.Time{}
		return c
	}
	t.Cleanup(func() { lockTick = old })
	early := false
	wrapRunM01(func() { early = tries < 2 })
	code, _, stderr := run2("m01", "-out", filepath.Join(t.TempDir(), "run"))
	if code != 0 || early || tries != 2 {
		t.Errorf("exit %d, run started early: %v, ticks %d; want 0, after the lock was let go, 2", code, early, tries)
	}
	if want := "another G0a run (pid 1 variant) holds the run lock; waiting up to 10m0s"; strings.Count(stderr, want) != 1 {
		t.Errorf("stderr %q, want %q once", stderr, want)
	}
}

func TestRunLockWaitEnds(t *testing.T) {
	holdLock(t, useTempLock(t))
	old := LockWait
	LockWait = 300 * time.Millisecond
	t.Cleanup(func() { LockWait = old })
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

func TestLockRunsInterrupted(t *testing.T) {
	holdLock(t, useTempLock(t))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f, err := LockRuns(ctx, "m01", time.Second, func(error) {})
	if f != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("LockRuns after a signal = %v, %v; want no lock and %v", f, err, context.Canceled)
	}
}

// TestVariantDoesNotWait checks that a variant run, whose suite read the
// load just before it, fails at once on a held lock.
func TestVariantDoesNotWait(t *testing.T) {
	holdLock(t, useTempLock(t))
	old := LockWait
	LockWait = 300 * time.Millisecond
	t.Cleanup(func() { LockWait = old })
	fakeRun(t, nil, func() {})
	ran := false
	runItem = func(context.Context, *containers.Runtime, g0a.Tcpdump, string, string, g0a.Call, g0a.Bins, string, string, uint64, runjson.Purpose, g0a.Tone) (g0a.Session, error) {
		ran = true
		return g0a.Session{}, nil
	}
	t.Cleanup(func() { runItem = g0a.RunItem })
	oracleFile, _ := filepath.Abs("../../oracle/testdata/oracle-v1.json")
	code, _, stderr := run2("variant", "-case", "T6", "-variant", "kill", "-out", filepath.Join(t.TempDir(), "run"), "-oracle", oracleFile)
	if want := "g0run: another G0a run (pid 1 variant) holds the run lock\n"; code != 1 || ran || stderr != want {
		t.Errorf("exit %d, run started: %v, stderr %q; want 1, no run and only %q", code, ran, stderr, want)
	}
}
