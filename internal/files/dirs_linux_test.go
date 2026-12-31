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
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	fi, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(journal, testUID) || fi.Mode() != os.ModeDir|0o700 {
		t.Errorf("made %s mode %v, want %s mode drwx------", dir, fi.Mode(), filepath.Join(journal, testUID))
	}
	if _, err := MakeJournalDir(journal, testUID, os.Getuid()); err != nil {
		t.Errorf("second call: %v", err)
	}
}

// The parent is synced once the new directory is in it, and the journal
// directory goes to the relay's user.
func TestConfigDirCreateFsyncsClaims(t *testing.T) {
	var calls []string
	oldSync, oldChown := syncDir, lchown
	syncDir = func(dir string) error {
		_, err := os.Lstat(filepath.Join(dir, testUID))
		calls = append(calls, fmt.Sprintf("sync %s (%v)", filepath.Base(dir), err))
		return nil
	}
	lchown = func(path string, uid, gid int) error {
		calls = append(calls, fmt.Sprintf("chown %s %d:%d", filepath.Base(path), uid, gid))
		return nil
	}
	t.Cleanup(func() { syncDir, lchown = oldSync, oldChown })
	root := t.TempDir()
	for _, d := range []string{"claims", "journal"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := MakeConfigDir(filepath.Join(root, "claims"), testUID); err != nil {
		t.Fatal(err)
	}
	if _, err := MakeJournalDir(filepath.Join(root, "journal"), testUID, 10001); err != nil {
		t.Fatal(err)
	}
	want := []string{"sync claims (<nil>)", "sync journal (<nil>)", "chown " + testUID + " 10001:10001"}
	if !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
}

// The node takes the relay's journal directory before it empties it, and
// syncs the parent without it. One that is not there is no error.
func TestRemoveJournalDir(t *testing.T) {
	journal := t.TempDir()
	dir, err := MakeJournalDir(journal, testUID, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, JournalName), []byte("records"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls []string
	oldSync, oldChown := syncDir, lchown
	syncDir = func(d string) error {
		_, err := os.Lstat(filepath.Join(d, testUID))
		calls = append(calls, fmt.Sprintf("sync, gone: %v", errors.Is(err, os.ErrNotExist)))
		return nil
	}
	lchown = func(path string, uid, gid int) error {
		_, err := os.Lstat(filepath.Join(path, JournalName))
		calls = append(calls, fmt.Sprintf("chown to the node: %v (%v)", uid == os.Geteuid(), err))
		return oldChown(path, uid, gid)
	}
	t.Cleanup(func() { syncDir, lchown = oldSync, oldChown })
	if err := RemoveJournalDir(journal, testUID); err != nil {
		t.Fatal(err)
	}
	if want := []string{"chown to the node: true (<nil>)", "sync, gone: true"}; !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
	if err := RemoveJournalDir(journal, testUID); err != nil {
		t.Errorf("a second call: %v", err)
	}
	if err := RemoveJournalDir(journal, ".."); err == nil {
		t.Error("RemoveJournalDir accepted a bad UID")
	}
}

// MakeDir makes a directory of the state directory once, syncs the state
// directory with it in, and refuses anything else at the name.
func TestMakeDir(t *testing.T) {
	var synced []string
	old := syncDir
	syncDir = func(dir string) error {
		_, err := os.Lstat(filepath.Join(dir, "claims"))
		synced = append(synced, fmt.Sprintf("%s (%v)", filepath.Base(dir), err))
		return old(dir)
	}
	t.Cleanup(func() { syncDir = old })
	root := t.TempDir()
	claims := filepath.Join(root, "claims")
	for range 2 {
		if err := MakeDir(claims, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if fi, err := os.Lstat(claims); err != nil || fi.Mode() != os.ModeDir|0o700 {
		t.Errorf("%v, %v; want a directory of mode 0700", fi, err)
	}
	if want := filepath.Base(root) + " (<nil>)"; len(synced) == 0 || synced[0] != want {
		t.Errorf("synced %q, want %q first", synced, want)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(claims, link); err != nil {
		t.Fatal(err)
	}
	if err := MakeDir(link, 0o700); err == nil {
		t.Error("MakeDir over a symlink: no error")
	}
}
