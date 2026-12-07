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
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestMakeConfigDir(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	claims := t.TempDir()
	dir, err := MakeConfigDir(claims, testUID)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(claims, testUID) || fi.Mode() != os.ModeDir|0o755 {
		t.Errorf("made %s mode %v, want %s mode drwxr-xr-x", dir, fi.Mode(), filepath.Join(claims, testUID))
	}
	// Made once: a second call keeps the directory a relay may have mounted.
	if _, err := MakeConfigDir(claims, testUID); err != nil {
		t.Fatal(err)
	}
	if again, err := os.Lstat(dir); err != nil || !os.SameFile(fi, again) {
		t.Error("the directory was made again")
	}
	if _, err := MakeConfigDir(claims, "../x"); err == nil {
		t.Error("MakeConfigDir accepted a bad UID")
	}
	other := t.TempDir()
	if err := os.Symlink(claims, filepath.Join(other, testUID)); err != nil {
		t.Fatal(err)
	}
	if _, err := MakeConfigDir(other, testUID); err == nil {
		t.Error("MakeConfigDir took a symlink for the directory")
	}
}

func TestMakeJournalDir(t *testing.T) {
	journal := t.TempDir()
	dir, err := MakeJournalDir(journal, testUID, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(dir); err != nil || dir != filepath.Join(journal, testUID) || fi.Mode() != os.ModeDir|0o700 {
		t.Errorf("made %s mode %v (%v), want %s mode drwx------", dir, fi.Mode(), err, filepath.Join(journal, testUID))
	}
	if _, err := MakeJournalDir(journal, testUID, os.Getuid()); err != nil {
		t.Errorf("second call: %v", err)
	}
}
