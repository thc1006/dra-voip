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

package state

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// stateDir is a state directory with every path of the baseline, on a
// disk file system as far as CheckStateDir sees.
func stateDir(t *testing.T) string {
	t.Helper()
	statfs = func(string, *unix.Statfs_t) error { return nil }
	t.Cleanup(func() { statfs = unix.Statfs })
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CreateDB(dir, testMeta.ProductUUID); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{NewDBName, "lock"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "archive"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestStateDirBaselinePerPath(t *testing.T) {
	if err := CheckStateDir(stateDir(t)); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	for _, name := range []string{"archive", DBName, NewDBName, "lock"} {
		dir := stateDir(t)
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		if err := CheckStateDir(dir); err != nil {
			t.Errorf("no %s: %v", name, err)
		}
		// A lock file of another mode is refused all the same.
		if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, "lock"), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := CheckStateDir(dir); err == nil {
			t.Errorf("no %s: a lock file of another mode passes", name)
		}
	}
	if err := CheckStateDir(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("no state directory: no error")
	}

	for _, name := range []string{"", "archive", DBName, NewDBName, "lock"} {
		for _, tc := range []struct {
			what   string
			change func(path string) error
		}{
			{"a link", func(p string) error {
				if err := os.Rename(p, p+".real"); err != nil {
					return err
				}
				return os.Symlink(filepath.Base(p)+".real", p)
			}},
			{"another type", func(p string) error {
				if err := os.RemoveAll(p); err != nil {
					return err
				}
				if name == "" || name == "archive" {
					return os.WriteFile(p, nil, 0o700)
				}
				return os.Mkdir(p, 0o600)
			}},
			{"a FIFO", func(p string) error {
				if err := os.RemoveAll(p); err != nil {
					return err
				}
				return syscall.Mkfifo(p, 0o600)
			}},
			{"another mode", func(p string) error { return os.Chmod(p, 0o740) }},
		} {
			dir := stateDir(t)
			p := filepath.Join(dir, name)
			if err := tc.change(p); err != nil {
				t.Fatal(err)
			}
			if err := CheckStateDir(dir); err == nil || !strings.Contains(err.Error(), p) {
				t.Errorf("%q as %s: %v", name, tc.what, err)
			}
		}
	}

	dir := stateDir(t)
	euid = func() int { return os.Geteuid() + 1 }
	t.Cleanup(func() { euid = os.Geteuid })
	if err := CheckStateDir(dir); err == nil || strings.Count(err.Error(), "not owned") != 5 {
		t.Errorf("another user's files: %v", err)
	}
	if _, err := OpenDB(filepath.Join(dir, DBName)); err == nil || !strings.Contains(err.Error(), "not owned") {
		t.Errorf("OpenDB of another user's file: %v", err)
	}
}

// A file system that statfs cannot name may be tmpfs.
func TestStateDirStatfsFails(t *testing.T) {
	dir := stateDir(t)
	statfs = func(string, *unix.Statfs_t) error { return unix.EIO }
	if err := CheckStateDir(dir); err == nil || !strings.Contains(err.Error(), "statfs") {
		t.Errorf("statfs fails: %v, want its error", err)
	}
}

func TestStateFilesOpenNoLinks(t *testing.T) {
	path, b := created(t)
	link := filepath.Join(filepath.Dir(path), "link.db")
	if err := os.Symlink(DBName, link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenDB(link); err == nil {
		t.Error("OpenDB opened a link")
	}
	if r := verifyFile(link, testMeta.ProductUUID, 0); r.Verdict != Incomplete {
		t.Errorf("verifying a link: %+v, want incomplete", r)
	}
	if got, _ := os.ReadFile(path); string(got) != string(b) {
		t.Error("the database changed")
	}

	shm, err := os.MkdirTemp("/dev/shm", "state-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shm) })
	if err := CheckStateDir(shm); err == nil || !strings.Contains(err.Error(), "tmpfs") {
		t.Errorf("a state directory on tmpfs: %v", err)
	}

	fifo := filepath.Join(t.TempDir(), DBName)
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan Report, 1)
	go func() { done <- verifyFile(fifo, testMeta.ProductUUID, 0) }()
	select {
	case r := <-done:
		if r.Verdict != Incomplete || !strings.Contains(r.Evidence, "prw") {
			t.Errorf("verifying a FIFO: %+v, want incomplete", r)
		}
	case <-time.After(5 * time.Second):
		t.Error("verifying a FIFO blocks")
	}
}
