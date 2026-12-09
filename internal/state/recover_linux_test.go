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
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// archived fails t unless dir holds what the whole corruption path of
// the file old leaves: a new state.db that marks it, and old archived.
func archived(t *testing.T, dir string, old fs.FileInfo) {
	t.Helper()
	mk := firstMarker(t, filepath.Join(dir, DBName))
	if fi, err := os.Stat(mk.Path); err != nil || !os.SameFile(fi, old) || mk.Inode != old.Sys().(*syscall.Stat_t).Ino {
		t.Errorf("marker %+v is not of the old file: %v", mk, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, NewDBName)); !os.IsNotExist(err) {
		t.Errorf("%s is left: %v", NewDBName, err)
	}
}

// stoppedBeforeExchange leaves the directory of path, a state.db, as the
// corruption path does when it stops after the new database, and returns
// the directory and the old file's info.
func stoppedBeforeExchange(t *testing.T, path string) (string, fs.FileInfo) {
	t.Helper()
	old, _ := os.Stat(path)
	defer func(f func(string) error) { renameExchange = f }(renameExchange)
	renameExchange = func(string) error { return syscall.EINVAL }
	if _, err := ArchiveDB(filepath.Dir(path), testMeta.ProductUUID, testBootID, "crc32c mismatch", testNow); err == nil {
		t.Fatal("the exchange did not stop the path")
	}
	return filepath.Dir(path), old
}

func recoverIn(t *testing.T, dir, want string) {
	t.Helper()
	done, r := Recover(context.Background(), dir, testBootID, testNow)
	if r.Verdict != 0 || !strings.HasPrefix(done, want) {
		t.Errorf("Recover = %q, %+v; want %q", done, r, want)
	}
}

// A path stopped before its exchange goes on from the exchange.
func TestRecoverExchange(t *testing.T) {
	path, _ := created(t)
	dir, old := stoppedBeforeExchange(t, path)
	recoverIn(t, dir, "exchanged")
	archived(t, dir, old)
}

// After the exchange the old file may not read at all: its inode and
// size are enough to finish the path, and no file is removed.
func TestRecoverArchiveUnreadable(t *testing.T) {
	path, _ := created(t)
	dir, old := stoppedBeforeExchange(t, path)
	if err := exchange(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { readAt = (*os.File).ReadAt }()
	readAt = func(*os.File, []byte, int64) (int, error) { return 0, syscall.EIO }
	recoverIn(t, dir, "archived")
	readAt = (*os.File).ReadAt
	archived(t, dir, old)
}

// A state.db.new that is not of the path is set aside, and state.db
// stays as it is.
func TestRecoverSetsAside(t *testing.T) {
	path, b := scenarioFile(t)
	dir := filepath.Dir(path)
	if err := newDB(dir, testMeta.ProductUUID, &testMarker); err != nil {
		t.Fatal(err)
	}
	recoverIn(t, dir, "set state.db.new aside in "+filepath.Join(dir, "archive"))
	if got, _ := os.ReadFile(path); !bytes.Equal(got, b) {
		t.Error("state.db changed")
	}
	if _, err := os.Lstat(filepath.Join(dir, NewDBName)); !os.IsNotExist(err) {
		t.Errorf("%s is left: %v", NewDBName, err)
	}
}

// A file this binary does not read, or one it cannot inspect, stops the
// recovery before it changes anything.
func TestRecoverRefuses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		child   string
		verdict Verdict
	}{
		{"newer schema", "", Unreadable},
		{"killed", "kill", Incomplete},
	} {
		path, b := scenarioFile(t)
		dir := filepath.Dir(path)
		if err := newDB(dir, testMeta.ProductUUID, nil); err != nil {
			t.Fatal(err)
		}
		newPath := filepath.Join(dir, NewDBName)
		nb, _ := os.ReadFile(newPath)
		if tc.child == "" {
			nb = edited(t, newPath, nb, func(tx *bolt.Tx) error {
				m, err := readMeta(tx)
				m.Schema = 2
				return errors.Join(err, putMeta(tx, m))
			})
		}
		t.Setenv(childEnv, tc.child)
		if done, r := Recover(context.Background(), dir, testBootID, testNow); r.Verdict != tc.verdict || done != "" {
			t.Errorf("%s: Recover = %q, %+v; want %v", tc.name, done, r, tc.verdict)
		}
		for p, want := range map[string][]byte{path: b, newPath: nb} {
			if got, _ := os.ReadFile(p); !bytes.Equal(got, want) {
				t.Errorf("%s: %s changed", tc.name, p)
			}
		}
	}
}

// A state.db.new alone is renamed when it is a first creation, or a new
// database of the path whose archived file is gone or is the one it
// marks; anything else is set aside for a first creation.
func TestRecoverOnlyNew(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker func(dir string) *Marker
		want   string
	}{
		{"first creation", func(string) *Marker { return nil }, "renamed"},
		{"marked file gone", func(dir string) *Marker {
			mk := testMarker
			mk.Path = filepath.Join(dir, "archive", "x", DBName)
			return &mk
		}, "renamed"},
		{"marked file differs", func(dir string) *Marker {
			mk := testMarker
			mk.Path = filepath.Join(dir, "archive", "x", DBName)
			if err := os.MkdirAll(filepath.Dir(mk.Path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(mk.Path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return &mk
		}, "set state.db.new aside"},
	} {
		dir := t.TempDir()
		if err := newDB(dir, testMeta.ProductUUID, tc.marker(dir)); err != nil {
			t.Fatal(err)
		}
		recoverIn(t, dir, tc.want)
		_, err := os.Lstat(filepath.Join(dir, DBName))
		if renamed := err == nil; renamed != (tc.want == "renamed") {
			t.Errorf("%s: %s there: %t", tc.name, DBName, renamed)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, NewDBName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	recoverIn(t, dir, "set state.db.new aside")
}

// newerSchema writes path as b with meta/schema 2, which this binary
// does not read, and returns the new bytes.
func newerSchema(t *testing.T, path string, b []byte) []byte {
	t.Helper()
	return edited(t, path, b, func(tx *bolt.Tx) error {
		m, err := readMeta(tx)
		m.Schema = 2
		return errors.Join(err, putMeta(tx, m))
	})
}

// A corruption path of a file this binary does not read goes on from
// either point a crash leaves: the marker finds the file without reading it.
func TestRecoverUnreadableArchive(t *testing.T) {
	for _, swapped := range []bool{false, true} {
		path, b := created(t)
		b = newerSchema(t, path, b)
		dir, old := stoppedBeforeExchange(t, path)
		if swapped {
			if err := exchange(dir); err != nil {
				t.Fatal(err)
			}
		}
		recoverIn(t, dir, "")
		archived(t, dir, old)
		mk := firstMarker(t, filepath.Join(dir, DBName))
		if got, _ := os.ReadFile(mk.Path); !bytes.Equal(got, b) {
			t.Errorf("swapped %t: the archived file differs", swapped)
		}
	}
}
