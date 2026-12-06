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

package labctl

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const (
	testBuild  = "lab-20261207T010203Z-a1b2"
	otherBuild = "lab-20261207T040506Z-c3d4"
)

func TestNewAttemptExclusive(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewAttempt(dir, testBuild); err != nil {
		t.Fatal(err)
	}
	if _, err := NewAttempt(dir, testBuild); err == nil {
		t.Error("a second attempt with the same build ID was made")
	}
	if _, err := NewAttempt(dir, otherBuild); err == nil {
		t.Error("a second attempt was made while one is pending")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "pending")); err != nil || string(b) != testBuild+"\n" {
		t.Errorf("pending holds %q %v, want %s", b, err, testBuild)
	}
	if _, err := os.Lstat(filepath.Join(dir, "current")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("current: %v, want none", err)
	}
	for _, id := range []string{"", ".", "..", "a/b", "lab x"} {
		if _, err := NewAttempt(t.TempDir(), id); err == nil {
			t.Errorf("build ID %q was taken", id)
		}
	}
}

// failWrites makes the write of the file named base stop halfway with
// ENOSPC.
func failWrites(t *testing.T, base string) {
	t.Helper()
	old := writeData
	writeData = func(f *os.File, b []byte) (int, error) {
		if !isTemp(f.Name(), base) {
			return old(f, b)
		}
		n, _ := old(f, b[:len(b)/2])
		return n, syscall.ENOSPC
	}
	t.Cleanup(func() { writeData = old })
}

// isTemp reports whether p is a temporary file for a file named base.
func isTemp(p, base string) bool {
	return strings.HasPrefix(filepath.Base(p), "."+base+".tmp-")
}

func TestWriteFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "state.json")
	for _, data := range []string{"one\n", "two\n"} {
		if err := writeFile(p, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "two\n" {
		t.Errorf("state.json holds %q %v, want two", b, err)
	}
	failWrites(t, "state.json")
	if err := writeFile(p, []byte("three\n")); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("a write that stops halfway: %v, want ENOSPC", err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "two\n" {
		t.Errorf("after a failed write state.json holds %q %v, want the old two", b, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("directory holds %v %v, want only state.json", entries, err)
	}
}

func TestCreateFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "pending")
	if err := createFile(p, []byte("a\n")); err != nil {
		t.Fatal(err)
	}
	if err := createFile(p, []byte("b\n")); !errors.Is(err, os.ErrExist) {
		t.Errorf("a second create: %v, want ErrExist", err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "a\n" {
		t.Errorf("pending holds %q %v, want a", b, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("directory holds %v %v, want only pending", entries, err)
	}
}
