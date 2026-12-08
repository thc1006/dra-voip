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
	"encoding/binary"
	"errors"
	"os"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// scenarioFile is a first database with the golden scenario's values.
func scenarioFile(t *testing.T) (string, []byte) {
	t.Helper()
	path, _ := created(t)
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, db, scenario)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	return path, b
}

// edited runs f on the database at path and returns its new bytes.
func edited(t *testing.T, path string, b []byte, f func(tx *bolt.Tx) error) []byte {
	t.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := bolt.Open(path, 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, db, f)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(path)
	return out
}

func TestVerifySchemaAndOwner(t *testing.T) {
	path, b := scenarioFile(t)
	if r := verifyBytes(t, path, b); r.Verdict != 0 {
		t.Fatalf("scenario: %+v, want usable", r)
	}
	if r := verifyFile(path, "00000000-0000-4000-8000-000000000001"); r.Verdict != Foreign {
		t.Errorf("another machine: %+v, want foreign", r)
	}
	// Schema 2 stops the scan before the value it cannot read.
	newer := edited(t, path, b, func(tx *bolt.Tx) error {
		k := []byte("schema")
		v := Seal(metaPath, k, Header{KindSchema, 1, Binary}, binary.BigEndian.AppendUint32(nil, 2))
		return errors.Join(tx.Bucket(metaPath[0]).Put(k, v), tx.Bucket([]byte("boots")).Put([]byte("x"), []byte("junk")))
	})
	if r := verifyBytes(t, path, newer); r.Verdict != Unreadable {
		t.Errorf("schema 2: %+v, want unreadable", r)
	}
}
