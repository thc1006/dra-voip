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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

var testNow = time.Unix(1765065600, 7)

// firstMarker reads marker 1 of the database at path.
func firstMarker(t *testing.T, path string) Marker {
	t.Helper()
	if r := verifyFile(path, testMeta.ProductUUID, 0); r.Verdict != 0 {
		t.Fatalf("verify %s: %+v", path, r)
	}
	db, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var mk Marker
	k := []byte{0, 0, 0, 0, 0, 0, 0, 1}
	if err := db.View(func(tx *bolt.Tx) error {
		return openJSON(bs("markers"), k, getValue(tx, bs("markers"), k), KindMarker, &mk)
	}); err != nil {
		t.Fatal(err)
	}
	return mk
}

// The old file ends up whole in the archive directory, and state.db is a
// new database whose marker names it.
func TestArchiveDB(t *testing.T) {
	path, b := created(t)
	dir := filepath.Dir(path)
	old, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	arch, err := ArchiveDB(dir, testMeta.ProductUUID, testBootID, "crc32c mismatch", testNow)
	if want := filepath.Join(dir, "archive", testBootID+"-1765065600000000007"); err != nil || arch != want {
		t.Fatalf("ArchiveDB = %q, %v; want %q", arch, err, want)
	}
	moved := filepath.Join(arch, DBName)
	if fi, err := os.Stat(moved); err != nil || !os.SameFile(fi, old) {
		t.Errorf("%s is not the old file: %v", moved, err)
	}
	if got, _ := os.ReadFile(moved); !bytes.Equal(got, b) {
		t.Error("the archived file changed")
	}
	if _, err := os.Lstat(filepath.Join(dir, NewDBName)); !os.IsNotExist(err) {
		t.Errorf("%s is left: %v", NewDBName, err)
	}
	sum := sha256.Sum256(b)
	want := Marker{Path: moved, SHA256: hex.EncodeToString(sum[:]), ReadTo: uint64(len(b)), Size: uint64(len(b)),
		Reason: "crc32c mismatch", BootID: testBootID, Time: testNow.UnixNano(), Inode: old.Sys().(*syscall.Stat_t).Ino}
	mk := firstMarker(t, path)
	mk.FSID = [2]int32{}
	if mk != want {
		t.Errorf("marker %+v\nwant %+v", mk, want)
	}
	m, _ := readCreated(t, dir)
	if m.WriterMaxSchema != MaxSupportedSchema() || m.ProductUUID != testMeta.ProductUUID {
		t.Errorf("meta %+v", m)
	}
	for _, d := range []string{filepath.Dir(arch), arch} {
		if fi, err := os.Lstat(d); err != nil || fi.Mode() != os.ModeDir|0o700 {
			t.Errorf("%s: %v, %v", d, fi.Mode(), err)
		}
	}
}

// A second archive under the name of the first fails and leaves it whole.
func TestArchiveDBNameTaken(t *testing.T) {
	path, b := created(t)
	dir := filepath.Dir(path)
	arch, err := ArchiveDB(dir, testMeta.ProductUUID, testBootID, "crc32c mismatch", testNow)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := ArchiveDB(dir, testMeta.ProductUUID, testBootID, "crc32c mismatch", testNow); err == nil {
		t.Errorf("archived again in %s", again)
	}
	if got, _ := os.ReadFile(filepath.Join(arch, DBName)); !bytes.Equal(got, b) {
		t.Error("the archived file changed")
	}
}

// Each step of the archive reaches the disk before the next one: the
// archive directories, the exchange and the old file's rename are synced
// in that order, and the error of any of these syncs is returned.
func TestArchiveDBSyncs(t *testing.T) {
	arch := filepath.Join("archive", testBootID+"-1765065600000000007")
	want := []string{
		". with the old file at " + DBName,
		"archive with the old file at " + DBName,
		". with the old file at " + NewDBName,
		arch + " with the old file at " + filepath.Join(arch, DBName),
		". with the old file at " + filepath.Join(arch, DBName),
	}
	defer func(f func(*os.File) error) { fsync = f }(fsync)
	for i := range want {
		path, _ := created(t)
		dir := filepath.Dir(path)
		old, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		var calls []string
		fsync = func(f *os.File) error {
			d, _ := filepath.Rel(dir, f.Name())
			for _, at := range []string{DBName, NewDBName, filepath.Join(arch, DBName)} {
				if fi, err := os.Lstat(filepath.Join(dir, at)); err == nil && os.SameFile(fi, old) {
					calls = append(calls, d+" with the old file at "+at)
				}
			}
			if len(calls) == i+1 {
				return syscall.EIO
			}
			return nil
		}
		if _, err := ArchiveDB(dir, testMeta.ProductUUID, testBootID, "crc32c mismatch", testNow); !errors.Is(err, syscall.EIO) {
			t.Errorf("ArchiveDB with sync %d failing = %v, want its error", i, err)
		}
		if len(calls) < i+1 || !slices.Equal(calls[:i+1], want[:i+1]) {
			t.Errorf("syncs %q, want %q", calls, want[:i+1])
		}
	}
}

// A marker holds the file's hash, size and inode; a read error stops the
// hash, and the marker says where.
func TestMarkOf(t *testing.T) {
	path, b := created(t)
	fi, _ := os.Stat(path)
	sum := sha256.Sum256(b)
	want := Marker{SHA256: hex.EncodeToString(sum[:]), ReadTo: uint64(len(b)), Size: uint64(len(b)), Inode: fi.Sys().(*syscall.Stat_t).Ino}
	mk, err := markOf(path)
	if mk.FSID = want.FSID; err != nil || mk != want {
		t.Errorf("markOf = %+v, %v; want %+v", mk, err, want)
	}
	defer func() { readAt = (*os.File).ReadAt }()
	readAt = func(f *os.File, p []byte, off int64) (int, error) {
		n, _ := f.ReadAt(p[:4096], off)
		return n, syscall.EIO
	}
	if mk, err := markOf(path); err != nil || mk.SHA256 != "unreadable" || mk.ReadTo != 4096 || mk.Size != uint64(len(b)) {
		t.Errorf("markOf = %+v, %v; want unreadable at 4096 of %d", mk, err, len(b))
	}
}

// Without RENAME_EXCHANGE the path stops after the new database: state.db
// is still the old file, never missing between two renames.
func TestArchiveDBNoExchange(t *testing.T) {
	path, _ := created(t)
	dir := filepath.Dir(path)
	old, _ := os.Stat(path)
	defer func(f func(string) error) { renameExchange = f }(renameExchange)
	renameExchange = func(string) error { return syscall.EINVAL }
	if _, err := ArchiveDB(dir, testMeta.ProductUUID, testBootID, "crc32c mismatch", testNow); !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("ArchiveDB = %v, want EINVAL", err)
	}
	if fi, err := os.Stat(path); err != nil || !os.SameFile(fi, old) {
		t.Errorf("%s is not the old file: %v", path, err)
	}
	if mk := firstMarker(t, filepath.Join(dir, NewDBName)); mk.Inode != old.Sys().(*syscall.Stat_t).Ino {
		t.Errorf("marker %+v", mk)
	}
}
