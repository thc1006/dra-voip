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

package files

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "files-faults")
	if err != nil {
		panic(err)
	}
	fault.Dir = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// faults points fault.Dir at a new directory with faults.json.
func faults(t *testing.T, json string) {
	t.Helper()
	old := fault.Dir
	fault.Dir = t.TempDir()
	t.Cleanup(func() { fault.Dir = old })
	if err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(json), 0o600); err != nil {
		t.Fatal(err)
	}
}

// pauseAt runs write, paused at point until release is called.
func pauseAt(t *testing.T, point string, write func() error) (release func() error) {
	t.Helper()
	gate := filepath.Join(t.TempDir(), "go")
	faults(t, `[{"point":"`+point+`","action":"pause","count":1,"file":"`+gate+`"}]`)
	done := make(chan error, 1)
	go func() { done <- write() }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if b, _ := os.ReadFile(filepath.Join(fault.Dir, "fault-hits.log")); len(b) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s not reached", point)
		}
	}
	return func() error {
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return <-done
	}
}

func TestTempInSameDirWithUID(t *testing.T) {
	dir := t.TempDir()
	release := pauseAt(t, fault.FilesAfterTmpFsync, func() error {
		_, err := WriteFile(discard, dir, CDIFileName(testUID), CDITempPrefix(testUID), []byte("spec\n"), 0o644)
		return err
	})
	es := entries(t, dir)
	re := regexp.MustCompile(`^dra\.voip-claim-` + testUID + `\.[A-Z2-7]{26}\.tmp$`)
	if len(es) != 1 || !re.MatchString(es[0]) {
		t.Fatalf("dir holds %q, want one temporary file", es)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, es[0])); string(b) != "spec\n" {
		t.Errorf("temporary file holds %q before rename", b)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if es := entries(t, dir); len(es) != 1 || es[0] != CDIFileName(testUID) {
		t.Errorf("dir holds %q", es)
	}
}

func TestWriteFileFailsAtEveryBoundary(t *testing.T) {
	for _, c := range []struct {
		point, want string
	}{
		{fault.FilesAfterTmpFsync, "old\n"},
		{fault.FilesAfterRename, "new\n"},
		{fault.FilesAfterDirFsync, "new\n"},
	} {
		t.Run(c.point, func(t *testing.T) {
			dir := t.TempDir()
			name := CDIFileName(testUID)
			if err := os.WriteFile(filepath.Join(dir, name), []byte("old\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			faults(t, `[{"point":"`+c.point+`","action":"error","count":1,"errno":5}]`)
			if _, err := WriteFile(discard, dir, name, CDITempPrefix(testUID), []byte("new\n"), 0o644); err == nil {
				t.Fatal("no error")
			}
			if es := entries(t, dir); len(es) != 1 || es[0] != name {
				t.Errorf("dir holds %q", es)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != c.want {
				t.Errorf("file holds %q, want %q", b, c.want)
			}
		})
	}
}

func TestWriteFileReadBackMismatch(t *testing.T) {
	dir := t.TempDir()
	name := CDIFileName(testUID)
	release := pauseAt(t, fault.FilesAfterDirFsync, func() error {
		_, err := WriteFile(discard, dir, name, CDITempPrefix(testUID), []byte("new\n"), 0o644)
		return err
	})
	if err := os.WriteFile(filepath.Join(dir, name), []byte("other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if release() == nil {
		t.Error("read back of other bytes passed")
	}
}

func TestConfigDirFaultKeepsDir(t *testing.T) {
	claims := t.TempDir()
	// The point comes after the sync; an error there leaves the directory.
	faults(t, `[{"point":"`+fault.FilesAfterClaimsDirFsync+`","action":"error","count":1,"errno":5}]`)
	if _, err := MakeConfigDir(claims, testUID); err == nil {
		t.Fatal("no error")
	}
	if es := entries(t, claims); len(es) != 1 || es[0] != testUID {
		t.Errorf("claims holds %q", es)
	}
}

func TestClaimsFsyncFailureKeepsIntent(t *testing.T) {
	f := newFillTest(t)
	faults(t, `[{"point":"`+fault.FilesAfterClaimsDirFsync+`","action":"error","count":1,"errno":5}]`)
	if _, err := Fill(context.Background(), testUID, f.deps); err == nil || f.commits != 0 {
		t.Fatalf("Fill = %v after %d commits; want an error and no commit", err, f.commits)
	}
	// The intent stays for the next try, which writes the files.
	if ok, err := Fill(context.Background(), testUID, f.deps); !ok || err != nil {
		t.Errorf("retry = %v, %v", ok, err)
	}
}

func TestAbandonDeleteEIOLeavesFileForUnprepare(t *testing.T) {
	f := newFillTest(t)
	f.abandoned = true
	faults(t, `[{"point":"`+fault.FilesDeleteOwnAfterAbandon+`","action":"error","count":1,"errno":5}]`)
	if _, err := Fill(context.Background(), testUID, f.deps); !errors.Is(err, syscall.EIO) {
		t.Fatalf("Fill = %v, want EIO", err)
	}
	if _, err := os.Lstat(f.cdiPath()); err != nil {
		t.Errorf("the CDI spec is gone: %v", err)
	}
}

// A fill that fails after a write keeps the intent: nothing commits, and
// the next try commits.
func TestFillFaultKeepsIntent(t *testing.T) {
	for _, c := range []struct {
		point string
		cdi   bool // the CDI spec is written when the point fails
	}{
		{fault.PrepareConfigWrite, false},
		{fault.PrepareCDIWrite, true},
		{fault.PrepareBeforeCommit, true},
	} {
		f := newFillTest(t)
		faults(t, `[{"point":"`+c.point+`","action":"error","count":1,"errno":5}]`)
		if _, err := Fill(context.Background(), testUID, f.deps); !errors.Is(err, syscall.EIO) || f.commits != 0 {
			t.Fatalf("%s: Fill = %v after %d commits; want EIO and no commit", c.point, err, f.commits)
		}
		_, err := os.Lstat(f.cdiPath())
		if _, eerr := os.Lstat(f.endpointPath()); eerr != nil || (err == nil) != c.cdi {
			t.Errorf("%s: endpoint.json %v, CDI spec %v; want the CDI spec written %v", c.point, eerr, err, c.cdi)
		}
		if ok, err := Fill(context.Background(), testUID, f.deps); !ok || err != nil {
			t.Errorf("%s: retry = %v, %v", c.point, ok, err)
		}
	}
}

// A CDI spec read back with a changed byte fails the fill before its
// commit, and the next try commits.
func TestFillReadBackFault(t *testing.T) {
	f := newFillTest(t)
	faults(t, `[{"point":"`+fault.PrepareReadback+`","action":"corrupt","count":1}]`)
	if _, err := Fill(context.Background(), testUID, f.deps); err == nil || !strings.Contains(err.Error(), "read back SHA-256") || f.commits != 0 {
		t.Fatalf("Fill = %v after %d commits; want a read back mismatch and no commit", err, f.commits)
	}
	if ok, err := Fill(context.Background(), testUID, f.deps); !ok || err != nil {
		t.Errorf("retry = %v, %v", ok, err)
	}
}

// Each fill point comes after the one before it: with both failing, the
// fill stops at the first, and the second is not hit.
func TestFillFaultOrder(t *testing.T) {
	for _, c := range []struct{ first, then string }{
		{fault.PrepareConfigWrite, fault.PrepareCDIWrite},
		{fault.PrepareCDIWrite, fault.PrepareReadback},
		{fault.PrepareReadback, fault.PrepareBeforeCommit},
	} {
		f := newFillTest(t)
		faults(t, `[{"point":"`+c.first+`","action":"error","count":1,"errno":5},
			{"point":"`+c.then+`","action":"error","count":1,"errno":5}]`)
		_, err := Fill(context.Background(), testUID, f.deps)
		hits, _ := os.ReadFile(filepath.Join(fault.Dir, "fault-hits.log"))
		if want := c.first + " error\n"; !errors.Is(err, syscall.EIO) || string(hits) != want {
			t.Errorf("%s then %s: Fill = %v, hits %q; want EIO and %q", c.first, c.then, err, hits, want)
		}
	}
}
