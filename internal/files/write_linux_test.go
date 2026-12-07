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
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// fixedRand makes the temporary file's name known.
func fixedRand(t *testing.T, s string) {
	t.Helper()
	old := randText
	randText = func() string { return s }
	t.Cleanup(func() { randText = old })
}

// entries lists dir's names.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func TestWriteFileReplaces(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	dir := t.TempDir()
	name := CDIFileName(testUID)
	for _, data := range []string{"first\n", "second\n"} {
		if err := WriteFile(dir, name, CDITempPrefix(testUID), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(filepath.Join(dir, name)); string(got) != data || fi.Mode() != 0o644 {
			t.Errorf("file %q mode %v, want %q mode 0644", got, fi.Mode(), data)
		}
		if es := entries(t, dir); len(es) != 1 {
			t.Errorf("dir holds %q", es)
		}
	}
}

func TestTempNoFollow(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	fixedRand(t, "R")
	target := filepath.Join(outside, "target")
	temp := filepath.Join(dir, CDITempPrefix(testUID)+".R.tmp")
	if err := os.Symlink(target, temp); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(dir, CDIFileName(testUID), CDITempPrefix(testUID), []byte("x"), 0o644); !errors.Is(err, os.ErrExist) {
		t.Errorf("WriteFile over a symlink = %v, want ErrExist", err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("symlink target written: %v", err)
	}
	// The temporary name was not ours, so it stays.
	if fi, err := os.Lstat(temp); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("symlink removed: %v", err)
	}
}

func TestRemoveFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 { // a missing file is already removed
		if err := RemoveFile(dir, "a"); err != nil {
			t.Fatal(err)
		}
	}
	if es := entries(t, dir); len(es) != 0 {
		t.Errorf("dir holds %q", es)
	}
}
