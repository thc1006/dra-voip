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
	"encoding/binary"
	"errors"
	"os"
	"strings"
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
	if r := verifyFile(path, "00000000-0000-4000-8000-000000000001", 0); r.Verdict != Foreign {
		t.Errorf("another machine: %+v, want foreign", r)
	}
	// Schema 4 stops the scan before the value it cannot read.
	newer := edited(t, path, b, func(tx *bolt.Tx) error {
		k := []byte("schema")
		v := Seal(metaPath, k, Header{KindSchema, 1, Binary}, binary.BigEndian.AppendUint32(nil, 4))
		return errors.Join(tx.Bucket(metaPath[0]).Put(k, v), tx.Bucket([]byte("boots")).Put([]byte("x"), []byte("junk")))
	})
	if r := verifyBytes(t, path, newer); r.Verdict != Unreadable {
		t.Errorf("schema 4: %+v, want unreadable", r)
	}
}

// A database of a schema before the target is refused, unwritten, when
// its last writer did not read the target: the upgrade skipped the
// transitional release. Up to the first release's schema there is none.
func TestVerifySkippedTransition(t *testing.T) {
	path, b := scenarioFile(t)
	stored := func(schema, writer uint32) []byte {
		return edited(t, path, b, func(tx *bolt.Tx) error {
			m, err := readMeta(tx)
			m.Schema, m.WriterMaxSchema = schema, writer
			return errors.Join(err, putMeta(tx, m))
		})
	}
	skipped, passed := stored(TargetSchema-1, TargetSchema-1), stored(TargetSchema-1, TargetSchema)
	if r := verifyBytes(t, path, skipped); r.Verdict != 0 {
		t.Errorf("before the first release: %+v, want usable", r)
	}
	defer func(s uint32) { firstReleaseSchema = s }(firstReleaseSchema)
	firstReleaseSchema = TargetSchema - 1
	r := verifyBytes(t, path, skipped)
	if r.Verdict != Unreadable || !strings.Contains(r.Evidence, "skips a transitional release") || !strings.Contains(r.Refusal(), "helm rollback first") {
		t.Errorf("a skipped transitional release: %+v, %q; want unreadable and a rollback", r, r.Refusal())
	}
	if r := verifyBytes(t, path, passed); r.Verdict != 0 {
		t.Errorf("after the transitional release: %+v, want usable", r)
	}
}

// One key less or one more in any bucket of a whole file is Corrupt, and
// stays so after an unrelated write.
func TestVerifyScan(t *testing.T) {
	path, b := scenarioFile(t)
	var buckets [][][]byte
	for _, v := range storedValues(t) {
		if len(buckets) == 0 || !bytes.Equal(bytes.Join(buckets[len(buckets)-1], []byte("/")), bytes.Join(v.path, []byte("/"))) {
			buckets = append(buckets, v.path)
		}
	}
	for _, p := range buckets {
		for _, more := range []bool{false, true} {
			c := edited(t, path, b, func(tx *bolt.Tx) error {
				bk := bucketAt(tx, p)
				c := bk.Cursor()
				k, v := c.First()
				for v == nil {
					k, v = c.Next()
				}
				if !more {
					return bk.Delete(k)
				}
				h, payload, err := Open(p, k, v)
				// The last byte of a files key is the file's kind.
				i := len(k) - 1
				if string(p[len(p)-1]) == "files" {
					i--
				}
				for k = bytes.Clone(k); bk.Get(k) != nil; {
					k[i]++
				}
				return errors.Join(err, bk.Put(k, Seal(p, k, h, payload)))
			})
			// meta and a record's bucket have fixed keys: one more is
			// a key of a newer format.
			want := Corrupt
			if more && (string(p[0]) == "meta" || string(p[0]) == "rec" && len(p) == 2 || string(p[0]) == "archive" && len(p) == 3) {
				want = Unreadable
			}
			if r := verifyBytes(t, path, c); r.Verdict != want {
				t.Errorf("%q, one more %v: %+v, want %v", p, more, r, want)
			}
		}
	}

	less := edited(t, path, b, func(tx *bolt.Tx) error {
		k, err := UIDKey(testUID)
		return errors.Join(err, tx.Bucket([]byte("claims.revoked")).Delete(k))
	})
	later := edited(t, path, less, func(tx *bolt.Tx) error {
		l := &LocalTx{tx}
		_, err := l.AddClaim(Revoked, "0b6c1b0e-6a39-4f5e-9d6c-2f1e8a7b4c30", ClaimEntry{testRecord, "", 1, SourceUnprepare})
		return errors.Join(err, l.AddBoot("0b6c1b0e-6a39-4f5e-9d6c-2f1e8a7b4c31", Boot{}))
	})
	if r := verifyBytes(t, path, later); r.Verdict != Corrupt {
		t.Errorf("a key gone, then two writes: %+v, want corrupt", r)
	}

	for name, f := range map[string]func(tx *bolt.Tx) error{
		"stray bucket":      func(tx *bolt.Tx) error { _, err := tx.Bucket([]byte("boots")).CreateBucket([]byte("x")); return err },
		"stray root bucket": func(tx *bolt.Tx) error { _, err := tx.CreateBucket([]byte("x")); return err },
		"root bucket gone":  func(tx *bolt.Tx) error { return tx.DeleteBucket([]byte("claims.retired")) },
		"meta key gone":     func(tx *bolt.Tx) error { return tx.Bucket(metaPath[0]).Delete([]byte("dbID")) },
		"crc32c of a record": func(tx *bolt.Tx) error {
			return tx.Bucket([]byte("rec")).Bucket([]byte(testRecord)).Put([]byte("gen"), []byte("DV"))
		},
	} {
		if r := verifyBytes(t, path, edited(t, path, b, f)); r.Verdict != Corrupt {
			t.Errorf("%s: %+v, want corrupt", name, r)
		}
	}
}
