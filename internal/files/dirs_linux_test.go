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

// Both return the error of the parent's sync, and MakeJournalDir that of
// the chown.
func TestMakeDirFails(t *testing.T) {
	parent := t.TempDir()
	old := lchown
	lchown = func(string, int, int) error { return syscall.EPERM }
	t.Cleanup(func() { lchown = old })
	if _, err := MakeJournalDir(parent, testUID, 10001); !errors.Is(err, syscall.EPERM) {
		t.Errorf("MakeJournalDir without the chown = %v, want %v", err, syscall.EPERM)
	}
	lchown = func(string, int, int) error { return nil }
	failSync(t, parent)
	if _, err := MakeJournalDir(parent, testUID, 10001); !errors.Is(err, syscall.EIO) {
		t.Errorf("MakeJournalDir without the sync = %v, want %v", err, syscall.EIO)
	}
	if _, err := MakeConfigDir(parent, testUID); !errors.Is(err, syscall.EIO) {
		t.Errorf("MakeConfigDir without the sync = %v, want %v", err, syscall.EIO)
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

// A journal directory set aside is listed and goes, once the node took it
// from the relay's user; that of another claim stays, and so does a name
// without a UID, which cannot be set aside. With none there is no error.
func TestRemoveJournalDirs(t *testing.T) {
	const otherUID = "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d"
	journal := t.TempDir()
	for _, uid := range []string{testUID, otherUID} {
		dir, err := MakeJournalDir(journal, uid, os.Getuid())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, JournalName), []byte("records"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := SetAsideJournalDir(journal, testUID); err != nil {
		t.Fatal(err)
	}
	const noUID = ".removed-notes"
	if err := os.Mkdir(filepath.Join(journal, noUID), 0o700); err != nil {
		t.Fatal(err)
	}
	var calls []string
	old := lchown
	lchown = func(path string, uid, gid int) error {
		_, err := os.Lstat(filepath.Join(path, JournalName))
		calls = append(calls, fmt.Sprintf("chown %s to the node: %v (%v)", filepath.Base(path), uid == os.Geteuid(), err))
		return old(path, uid, gid)
	}
	t.Cleanup(func() { lchown = old })
	for range 2 {
		uids, err := JournalsSetAside(journal)
		if err := errors.Join(err, RemoveJournalDirs(journal, uids)); err != nil {
			t.Error(err)
		}
	}
	if want := []string{"chown .removed-" + testUID + " to the node: true (<nil>)"}; !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
	for _, uid := range []string{"..", noUID} {
		if err := SetAsideJournalDir(journal, uid); err == nil {
			t.Errorf("SetAsideJournalDir accepted UID %q", uid)
		}
	}
	if left, err := os.ReadDir(journal); err != nil || len(left) != 2 || left[0].Name() != noUID || left[1].Name() != otherUID {
		t.Errorf("left %v, %v; want %s and %s", left, err, noUID, otherUID)
	}
}

// RemoveConfigDir refuses what is no UID and keeps every claim's directory.
func TestRemoveConfigDirUID(t *testing.T) {
	claims := filepath.Join(t.TempDir(), "claims")
	dir := filepath.Join(claims, testUID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{"", ".", ".."} {
		if err := RemoveConfigDir(claims, uid); err == nil {
			t.Errorf("RemoveConfigDir accepted UID %q", uid)
		}
		if _, err := os.Lstat(dir); err != nil {
			t.Fatalf("after UID %q: %v", uid, err)
		}
	}
}

// Each step of a removal returns its error.
func TestRemoveFails(t *testing.T) {
	old := lchown
	lchown = func(string, int, int) error { return nil }
	t.Cleanup(func() { lchown = old })
	file := filepath.Join(t.TempDir(), "file") // no directory, so nothing is removed in it
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, remove := range map[string]func(dir, uid string) error{
		"RemoveFile":         RemoveFile,
		"RemoveConfigDir":    RemoveConfigDir,
		"SetAsideJournalDir": SetAsideJournalDir,
		"JournalsSetAside":   func(dir, _ string) error { _, err := JournalsSetAside(dir); return err },
		"RemoveJournalDirs":  func(dir, uid string) error { return RemoveJournalDirs(dir, []string{uid}) },
	} {
		if err := remove(file, testUID); !errors.Is(err, syscall.ENOTDIR) {
			t.Errorf("%s = %v, want %v", name, err, syscall.ENOTDIR)
		}
	}
}

// RemoveJournalDirs keeps a directory it cannot take from the relay's user
// and removes the others.
func TestRemoveJournalDirsChownFails(t *testing.T) {
	journal := t.TempDir()
	kept := asidePrefix + "a"
	for _, name := range []string{kept, asidePrefix + "b"} {
		if err := os.Mkdir(filepath.Join(journal, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := lchown
	lchown = func(path string, _, _ int) error {
		if filepath.Base(path) == kept {
			return syscall.EPERM
		}
		return nil
	}
	t.Cleanup(func() { lchown = old })
	err := RemoveJournalDirs(journal, []string{"a", "b"})
	if left := entries(t, journal); !errors.Is(err, syscall.EPERM) || !slices.Equal(left, []string{kept}) {
		t.Errorf("RemoveJournalDirs = %v, left %q; want %v and %s", err, left, syscall.EPERM, kept)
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
