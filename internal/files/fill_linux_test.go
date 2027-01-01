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

package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/state"
)

// fillTest is a grant of testUID whose intent stays open unless a test
// says otherwise.
type fillTest struct {
	deps      FillDeps
	stored    state.GrantFiles
	open      bool // the intent is open when Files runs
	abandoned bool // the intent is abandoned when Commit runs
	commits   int
}

func newFillTest(t *testing.T) *fillTest {
	t.Helper()
	cdi, _, err := CDISpec(testUID)
	if err != nil {
		t.Fatal(err)
	}
	f := &fillTest{stored: state.GrantFiles{Endpoint: []byte("endpoint\n"), CDI: cdi}, open: true}
	f.deps = FillDeps{
		UIDLock: locks.NewLock(), Claims: t.TempDir(), Journal: t.TempDir(), CDI: t.TempDir(),
		RelayUID: os.Getuid(), Events: discard,
		Files: func(context.Context) (state.GrantFiles, bool, error) { return f.stored, f.open, nil },
		Commit: func(_ context.Context, back state.GrantFiles) (bool, error) {
			f.commits++
			if !bytes.Equal(back.Endpoint, f.stored.Endpoint) || !bytes.Equal(back.CDI, f.stored.CDI) {
				return false, fmt.Errorf("read back %q, stored %q", back, f.stored)
			}
			return !f.abandoned, nil
		},
	}
	return f
}

func (f *fillTest) cdiPath() string { return filepath.Join(f.deps.CDI, CDIFileName(testUID)) }
func (f *fillTest) endpointPath() string {
	return filepath.Join(f.deps.Claims, testUID, EndpointName)
}

func TestFillWritesStoredBytesNotReencoded(t *testing.T) {
	f := newFillTest(t)
	// Stored bytes another encoder made: indented, still a valid spec.
	f.stored.CDI = bytes.ReplaceAll(f.stored.CDI, []byte(`,"`), []byte(", \""))
	ok, err := Fill(context.Background(), testUID, f.deps)
	if err != nil || !ok || f.commits != 1 {
		t.Fatalf("Fill = %v, %v after %d commits; want a commit", ok, err, f.commits)
	}
	for path, want := range map[string][]byte{f.cdiPath(): f.stored.CDI, f.endpointPath(): f.stored.Endpoint} {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s holds %q, %v; want %q", path, got, err, want)
		}
	}
	if _, err := os.Lstat(filepath.Join(f.deps.Journal, testUID)); err != nil {
		t.Errorf("no journal directory: %v", err)
	}
}

func TestFillSkipsAbandoned(t *testing.T) {
	f := newFillTest(t)
	f.open = false
	if ok, err := Fill(context.Background(), testUID, f.deps); ok || err != nil || f.commits != 0 {
		t.Fatalf("Fill = %v, %v after %d commits; want no commit", ok, err, f.commits)
	}
	if es := entries(t, f.deps.CDI); len(es) != 0 {
		t.Errorf("CDI dir holds %q", es)
	}
	if es := entries(t, f.deps.Claims); len(es) != 0 {
		t.Errorf("claims holds %q", es)
	}
}

func TestFillDeletesOwnFilesWhenAbandonedBeforeCommit(t *testing.T) {
	f := newFillTest(t)
	f.abandoned = true
	if ok, err := Fill(context.Background(), testUID, f.deps); ok || err != nil {
		t.Fatalf("Fill = %v, %v; want false, nil", ok, err)
	}
	for _, path := range []string{f.cdiPath(), f.endpointPath()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stayed: %v", path, err)
		}
	}
}

// Fill returns the error of each step, and commits only once the
// directories and files before it are written and synced.
func TestFillFails(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fail    func(t *testing.T, f *fillTest)
		commits int
	}{
		{"stored files not read", func(_ *testing.T, f *fillTest) {
			f.deps.Files = func(context.Context) (state.GrantFiles, bool, error) { return f.stored, true, syscall.EIO }
		}, 0},
		{"claims not synced", func(t *testing.T, f *fillTest) { failSync(t, f.deps.Claims) }, 0},
		{"journal not synced", func(t *testing.T, f *fillTest) { failSync(t, f.deps.Journal) }, 0},
		{"endpoint.json not synced", func(t *testing.T, f *fillTest) { failSync(t, filepath.Dir(f.endpointPath())) }, 0},
		{"CDI spec not synced", func(t *testing.T, f *fillTest) { failSync(t, f.deps.CDI) }, 0},
		{"removal after an abandon not synced", func(t *testing.T, f *fillTest) {
			f.abandoned = true
			commit := f.deps.Commit
			f.deps.Commit = func(ctx context.Context, back state.GrantFiles) (bool, error) {
				failSync(t, f.deps.CDI)
				return commit(ctx, back)
			}
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFillTest(t)
			tc.fail(t, f)
			if ok, err := Fill(t.Context(), testUID, f.deps); ok || !errors.Is(err, syscall.EIO) || f.commits != tc.commits {
				t.Errorf("Fill = %v, %v after %d commits; want %v after %d", ok, err, f.commits, syscall.EIO, tc.commits)
			}
		})
	}
}

// A commit that returns an error may still have happened, so the files stay.
func TestFillKeepsFilesWhenCommitFails(t *testing.T) {
	f := newFillTest(t)
	f.deps.Commit = func(context.Context, state.GrantFiles) (bool, error) { return false, syscall.EIO }
	if ok, err := Fill(t.Context(), testUID, f.deps); ok || !errors.Is(err, syscall.EIO) {
		t.Errorf("Fill = %v, %v; want %v", ok, err, syscall.EIO)
	}
	for _, path := range []string{f.cdiPath(), f.endpointPath()} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("after the failed commit: %v", err)
		}
	}
}

func TestFillOrderChecker(t *testing.T) {
	f := newFillTest(t)
	local, release, err := locks.Acquire(context.Background(), locks.Local, locks.NewLock(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer func() {
		if recover() == nil {
			t.Error("Fill took the per-UID lock under the local lock")
		}
	}()
	_, _ = Fill(local, testUID, f.deps)
}

func TestNoAPICallUnderPerUIDLock(t *testing.T) {
	f := newFillTest(t)
	var underUID bool
	f.deps.Files = func(ctx context.Context) (state.GrantFiles, bool, error) {
		defer func() { underUID = recover() != nil }()
		locks.NoAPI(ctx)
		return f.stored, true, nil
	}
	if _, err := Fill(context.Background(), testUID, f.deps); err != nil {
		t.Fatal(err)
	}
	if !underUID {
		t.Error("Files ran without the per-UID lock in its context")
	}
}

func TestPerUIDWaitLimit(t *testing.T) {
	f := newFillTest(t)
	_, release, err := locks.Acquire(context.Background(), locks.PerUID, f.deps.UIDLock, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	start := time.Now()
	if _, err := Fill(context.Background(), testUID, f.deps); !errors.Is(err, locks.ErrLockTimeout) || time.Since(start) < locks.PerUIDWait {
		t.Errorf("Fill on a held lock = %v after %v, want ErrLockTimeout after %v", err, time.Since(start), locks.PerUIDWait)
	}
}

func TestFillEventOrder(t *testing.T) {
	f := newFillTest(t)
	var log bytes.Buffer
	f.deps.Events = events.New(&log, "", 0, func() (int64, int64) { return 0, 0 })
	if _, err := Fill(context.Background(), testUID, f.deps); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, l := range strings.Split(strings.TrimSuffix(log.String(), "\n"), "\n") {
		_, rest, ok := strings.Cut(l, `"kind":"`)
		if !ok {
			t.Fatalf("event line %q has no kind", l)
		}
		kind, _, _ := strings.Cut(rest, `"`)
		kinds = append(kinds, kind)
	}
	want := "rename dir-fsync read-back rename dir-fsync read-back uid-lock"
	if got := strings.Join(kinds, " "); got != want {
		t.Errorf("events %q, want %q", got, want)
	}
	if !strings.Contains(log.String(), `"data":{"claim":"`+testUID+`","heldNs":`) {
		t.Errorf("uid-lock event without the claim and its hold: %s", log.String())
	}
}

func TestFillChecksTheSpecWithTheLibrary(t *testing.T) {
	f := newFillTest(t)
	f.stored.CDI = []byte(`{"cdiVersion":"0.3.0","kind":"dra.voip/endpoint","devices":[]}` + "\n")
	if _, err := Fill(context.Background(), testUID, f.deps); err == nil || f.commits != 0 {
		t.Errorf("Fill = %v after %d commits; want an error and no commit", err, f.commits)
	}
}
