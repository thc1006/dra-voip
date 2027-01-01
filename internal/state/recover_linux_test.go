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
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	bolt "go.etcd.io/bbolt"
	"golang.org/x/sys/unix"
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
	done, r := Recover(context.Background(), dir, noMarker, testBootID, testNow)
	if r.Verdict != 0 || !strings.HasPrefix(done, want) {
		t.Errorf("Recover = %q, %+v; want %q", done, r, want)
	}
}

// laterStartIn makes a run directory that shows a later start of the
// boot, and returns its marker path.
func laterStartIn(t *testing.T) string {
	t.Helper()
	run := t.TempDir()
	if err := WriteMirror(run, testRecord, Gen{Incarnation: 1, LocalGen: 1, AckedGen: 1}); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(run, "commit-error")
}

// directReads makes the O_DIRECT reads of the file at path go through f.
func directReads(t *testing.T, path string, f func(p []byte, n int, err error) (int, error)) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	ino := fi.Sys().(*syscall.Stat_t).Ino
	t.Cleanup(func() { directPread = unix.Pread })
	directPread = func(fd int, p []byte, off int64) (int, error) {
		n, err := unix.Pread(fd, p, off)
		var st unix.Stat_t
		if unix.Fstat(fd, &st) == nil && st.Ino == ino {
			return f(p, n, err)
		}
		return n, err
	}
}

// On a later start of the boot the new database a corruption path keeps,
// before or after the exchange, must match the disk; the old file it
// archives is not compared. The boot's first start compares nothing.
func TestRecoverComparesLaterStarts(t *testing.T) {
	for _, c := range []struct {
		name      string
		later     bool
		exchanged bool   // the path stopped after the exchange
		differs   string // the file whose O_DIRECT read differs
		want      Verdict
	}{
		{"first start", false, false, NewDBName, 0},
		{"new database differs", true, false, NewDBName, Incomplete},
		{"new database differs after the exchange", true, true, DBName, Incomplete},
		{"old file differs", true, false, DBName, 0},
		{"old file differs after the exchange", true, true, NewDBName, 0},
	} {
		path, _ := created(t)
		dir, _ := stoppedBeforeExchange(t, path)
		if c.exchanged {
			if err := exchange(dir); err != nil {
				t.Fatal(err)
			}
		}
		marker := noMarker
		if c.later {
			marker = laterStartIn(t)
		}
		directReads(t, filepath.Join(dir, c.differs), func(p []byte, n int, err error) (int, error) {
			if n > 0 {
				p[0] ^= 1
			}
			return n, err
		})
		// At another time than the stopped path, whose archive directory is there.
		done, r := Recover(context.Background(), dir, marker, testBootID, testNow.Add(1))
		_, err := os.Lstat(filepath.Join(dir, NewDBName))
		if r.Verdict != c.want || (r.Verdict == 0) != (done != "") || (r.Verdict != 0) != (err == nil) {
			t.Errorf("%s: Recover = %q, %+v, %s: %v; want verdict %v", c.name, done, r, NewDBName, err, c.want)
		}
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

// On a later start of the boot too, an old file that reads back EIO,
// with O_DIRECT as well, does not stop the path: only the new database
// it keeps is compared with the disk.
func TestRecoverArchiveUnreadableLater(t *testing.T) {
	path, _ := created(t)
	dir, old := stoppedBeforeExchange(t, path)
	if err := exchange(dir); err != nil {
		t.Fatal(err)
	}
	directReads(t, filepath.Join(dir, NewDBName), func([]byte, int, error) (int, error) { return 0, syscall.EIO })
	defer func() { readAt = (*os.File).ReadAt }()
	readAt = func(*os.File, []byte, int64) (int, error) { return 0, syscall.EIO }
	done, r := Recover(context.Background(), dir, laterStartIn(t), testBootID, testNow)
	readAt = (*os.File).ReadAt
	if r.Verdict != 0 || !strings.HasPrefix(done, "archived") {
		t.Fatalf("Recover = %q, %+v; want the path finished", done, r)
	}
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

// A state.db changed or replaced after its marker is not the file marked:
// it stays, and state.db.new is set aside.
func TestRecoverMarkedFileChanged(t *testing.T) {
	defer func() { readAt = (*os.File).ReadAt }()
	for name, change := range map[string]func(path string, b []byte) error{
		"a byte":   func(path string, b []byte) error { b[len(b)-1] ^= 1; return os.WriteFile(path, b, 0o600) },
		"its size": func(path string, b []byte) error { return os.WriteFile(path, append(b, 0), 0o600) },
		"its inode": func(path string, b []byte) error {
			return errors.Join(os.WriteFile(path+".copy", b, 0o600), os.Rename(path+".copy", path))
		},
	} {
		path, b := created(t)
		if name == "its size" {
			// Without a SHA-256 in the marker, only the size differs.
			readAt = func(*os.File, []byte, int64) (int, error) { return 0, syscall.EIO }
		}
		dir, _ := stoppedBeforeExchange(t, path)
		readAt = (*os.File).ReadAt
		if err := change(path, b); err != nil {
			t.Fatal(err)
		}
		want, _ := os.Stat(path)
		done, r := Recover(t.Context(), dir, noMarker, testBootID, testNow.Add(1))
		if r.Verdict != 0 || !strings.HasPrefix(done, "set state.db.new aside") {
			t.Errorf("%s changed: Recover = %q, %+v; want state.db.new set aside", name, done, r)
		}
		if fi, err := os.Stat(path); err != nil || !os.SameFile(fi, want) {
			t.Errorf("%s changed: state.db is another file: %v", name, err)
		}
	}
}

// A file this binary does not read, or one it cannot inspect, stops the
// recovery before it changes anything.
func TestRecoverRefuses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		newer   string // the file of a newer schema
		child   string
		verdict Verdict
	}{
		{"newer schema", NewDBName, "", Unreadable},
		{"state.db of a newer schema", DBName, "", Unreadable},
		{"killed", "", "kill", Incomplete},
	} {
		path, b := scenarioFile(t)
		dir := filepath.Dir(path)
		if err := newDB(dir, testMeta.ProductUUID, nil); err != nil {
			t.Fatal(err)
		}
		newPath := filepath.Join(dir, NewDBName)
		nb, _ := os.ReadFile(newPath)
		switch tc.newer {
		case NewDBName:
			nb = newerSchema(t, newPath, nb)
		case DBName:
			b = newerSchema(t, path, b)
		}
		t.Setenv(childEnv, tc.child)
		if done, r := Recover(context.Background(), dir, noMarker, testBootID, testNow); r.Verdict != tc.verdict || done != "" {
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

// The rename of a first creation's state.db.new is synced, and a start
// whose sync fails does not go on.
func TestRecoverSyncsRename(t *testing.T) {
	dir := t.TempDir()
	if err := newDB(dir, testMeta.ProductUUID, nil); err != nil {
		t.Fatal(err)
	}
	defer func(f func(*os.File) error) { fsync = f }(fsync)
	var calls []string
	fsync = func(f *os.File) error {
		_, err := os.Lstat(filepath.Join(dir, DBName))
		calls = append(calls, fmt.Sprintf("%s renamed=%t", f.Name(), err == nil))
		return syscall.EIO
	}
	_, r := Recover(t.Context(), dir, noMarker, testBootID, testNow)
	if want := []string{dir + " renamed=true"}; r.Verdict != Incomplete || !slices.Equal(calls, want) {
		t.Errorf("Recover = %+v after syncs %q; want %v after %q", r, calls, Incomplete, want)
	}
}

// On a later start of the boot a first creation's state.db.new must
// match the disk before it is renamed.
func TestRecoverOnlyNewComparesLaterStarts(t *testing.T) {
	dir := t.TempDir()
	if err := newDB(dir, testMeta.ProductUUID, nil); err != nil {
		t.Fatal(err)
	}
	newPath := filepath.Join(dir, NewDBName)
	directReads(t, newPath, func(p []byte, n int, err error) (int, error) {
		if n > 0 {
			p[0] ^= 1
		}
		return n, err
	})
	done, r := Recover(t.Context(), dir, laterStartIn(t), testBootID, testNow)
	if r.Verdict != Incomplete || done != "" {
		t.Errorf("Recover = %q, %+v; want %v", done, r, Incomplete)
	}
	if _, err := os.Lstat(newPath); err != nil {
		t.Errorf("%s is gone: %v", NewDBName, err)
	}
}

// newerSchema writes path as b with meta/schema 4, which this binary
// does not read, and returns the new bytes.
func newerSchema(t *testing.T, path string, b []byte) []byte {
	t.Helper()
	return edited(t, path, b, func(tx *bolt.Tx) error {
		m, err := readMeta(tx)
		m.Schema = 4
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
