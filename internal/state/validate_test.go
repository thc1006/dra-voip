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
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// command runs `state verify path` in this process and returns its
// report, which must match its exit status.
func command(t *testing.T, path string) Report {
	t.Helper()
	var out bytes.Buffer
	code := Command([]string{"verify", path}, &out, io.Discard)
	var r Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || code != r.Verdict.ExitCode() {
		t.Errorf("%q, exit status %d: %v", out.Bytes(), code, err)
	}
	return r
}

// created makes a first database in a new directory and returns its path
// and bytes.
func created(t *testing.T) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	if err := CreateDB(dir, testMeta.ProductUUID); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, DBName)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, b
}

// unchanged fails t unless path still holds want and its directory holds
// nothing else.
func unchanged(t *testing.T, path string, want []byte) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, want) {
		t.Errorf("%s changed: %v", path, err)
	}
	if es, err := os.ReadDir(filepath.Dir(path)); err != nil || len(es) != 1 {
		t.Errorf("%s holds %v: %v", filepath.Dir(path), es, err)
	}
}

func TestVerify(t *testing.T) {
	path, b := created(t)
	if r := command(t, path); r.Verdict != 0 {
		t.Errorf("new database: %+v, want usable", r)
	}
	unchanged(t, path, b)

	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, db, func(tx *bolt.Tx) error { return tx.Bucket([]byte("boots")).Put(make([]byte, 16), nil) })
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path)
	r := command(t, path)
	if r.Verdict != Corrupt || string(bytes.Join(r.Path, []byte("/"))) != "meta/counts" {
		t.Errorf("a key meta/counts leaves out: %+v, want corrupt at meta/counts", r)
	}
	unchanged(t, path, b)
}

// A record's name in the report's path points into bbolt's map, which
// closes before the child writes the report.
func TestVerifyRecordPath(t *testing.T) {
	path, _ := created(t)
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		if err := (&LocalTx{tx}).CreateRecord(testRecord, Gen{Incarnation: 1}); err != nil {
			return err
		}
		return tx.Bucket([]byte("rec")).Bucket([]byte(testRecord)).Delete([]byte("gen"))
	})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	r := command(t, path)
	if r.Verdict != Corrupt || len(r.Path) < 2 || string(r.Path[1]) != testRecord {
		t.Errorf("a record without its gen: %+v, want corrupt at %s", r, testRecord)
	}
}
