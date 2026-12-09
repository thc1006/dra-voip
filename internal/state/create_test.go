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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

func readCreated(t *testing.T, dir string) (Meta, []string) {
	t.Helper()
	db, err := OpenDB(filepath.Join(dir, DBName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if ps := db.Info().PageSize; ps != 4096 {
		t.Errorf("page size %d, want 4096", ps)
	}
	var m Meta
	var roots []string
	if err := db.View(func(tx *bolt.Tx) (err error) {
		if err := tx.ForEach(func(name []byte, _ *bolt.Bucket) error { roots = append(roots, string(name)); return nil }); err != nil {
			return err
		}
		if m, err = readMeta(tx); err != nil {
			return err
		}
		return verifyCounts(tx)
	}); err != nil {
		t.Fatal(err)
	}
	return m, roots
}

func TestCreateDB(t *testing.T) {
	dir := t.TempDir()
	if err := CreateDB(dir, testMeta.ProductUUID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, NewDBName)); !os.IsNotExist(err) {
		t.Errorf("%s is left: %v", NewDBName, err)
	}
	if fi, err := os.Lstat(filepath.Join(dir, DBName)); err != nil || fi.Mode() != 0o600 {
		t.Errorf("%s: %v, %v", DBName, fi.Mode(), err)
	}
	m, roots := readCreated(t, dir)
	if m.Schema != TargetSchema || m.WriterMaxSchema != MaxSupportedSchema() || m.ProductUUID != testMeta.ProductUUID || m.DBID == (ids.DBID{}) {
		t.Errorf("meta %+v", m)
	}
	want := []string{"archive", "boots", "claims.granted", "claims.retired", "claims.revoked", "markers", "meta", "rec"}
	if !slices.Equal(roots, want) {
		t.Errorf("root buckets %q, want %q", roots, want)
	}
	other := t.TempDir()
	if err := CreateDB(other, testMeta.ProductUUID); err != nil {
		t.Fatal(err)
	}
	if m2, _ := readCreated(t, other); m2.DBID == m.DBID {
		t.Error("two databases got the same dbID")
	}
}

// The directory is synced once, after the rename, and its error returned.
// That the entry reaches the disk needs a sync point tool.
func TestCreateDBSyncsDirAfterRename(t *testing.T) {
	dir := t.TempDir()
	var calls []string
	defer func(f func(*os.File) error) { fsync = f }(fsync)
	fsync = func(f *os.File) error {
		_, err := os.Lstat(filepath.Join(dir, DBName))
		calls = append(calls, fmt.Sprintf("%s renamed=%t", f.Name(), err == nil))
		return syscall.EIO
	}
	if err := CreateDB(dir, testMeta.ProductUUID); !errors.Is(err, syscall.EIO) {
		t.Errorf("CreateDB = %v, want the fsync error", err)
	}
	if want := []string{dir + " renamed=true"}; !slices.Equal(calls, want) {
		t.Errorf("fsync calls %q, want %q", calls, want)
	}
}

// Creation is only for a directory with neither file; it changes nothing
// otherwise, and refuses a bad product_uuid before it makes any file.
func TestCreateDBRefuses(t *testing.T) {
	for _, name := range []string{DBName, NewDBName} {
		dir := t.TempDir()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := CreateDB(dir, testMeta.ProductUUID); err == nil {
			t.Errorf("created a database next to %s", name)
		}
		if b, _ := os.ReadFile(path); !bytes.Equal(b, []byte("x")) {
			t.Errorf("%s changed", name)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Errorf("next to %s: %d files", name, len(entries))
		}
	}
	dir := t.TempDir()
	if err := CreateDB(dir, "4C4C4544-0035-4810-8031-B4C04F4E3432"); err == nil {
		t.Error("created a database for an uppercase product_uuid")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("a refused creation left %d files", len(entries))
	}
}

// bbolt opens state.db.new only if it is not there yet, and never through
// a symlink.
func TestExclusiveOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, NewDBName)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := exclusive(path, os.O_RDWR|os.O_CREATE, 0o600); err == nil {
		_ = f.Close()
		t.Error("opened a file that was there")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), link); err != nil {
		t.Fatal(err)
	}
	if f, err := exclusive(link, os.O_RDWR|os.O_CREATE, 0o600); err == nil {
		_ = f.Close()
		t.Error("created a file through a symlink")
	}
}

// A new database may carry one marker, counted, and still verifies.
func TestNewDBWithMarker(t *testing.T) {
	dir := t.TempDir()
	if err := newDB(dir, testMeta.ProductUUID, &testMarker); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, NewDBName)
	if r := verifyFile(path, testMeta.ProductUUID, 0); r.Verdict != 0 {
		t.Fatalf("verify: %+v", r)
	}
	db, err := OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var got Marker
	if err := db.View(func(tx *bolt.Tx) error {
		k := []byte{0, 0, 0, 0, 0, 0, 0, 1}
		return openJSON(bs("markers"), k, getValue(tx, bs("markers"), k), KindMarker, &got)
	}); err != nil || got != testMarker {
		t.Errorf("marker %+v, %v; want %+v", got, err, testMarker)
	}
}
