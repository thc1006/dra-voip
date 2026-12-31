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
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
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
	if r := verifyBytes(t, path, stored(TargetSchema-1, 0)); r.Verdict != Unreadable {
		t.Errorf("a writerMaxSchema of 0: %+v, want unreadable", r)
	}
	if r := verifyBytes(t, path, passed); r.Verdict != 0 {
		t.Errorf("after the transitional release: %+v, want usable", r)
	}
	// A database at the target is not migrated, whatever its last writer read.
	if r := verifyBytes(t, path, stored(TargetSchema, TargetSchema-1)); r.Verdict != 0 {
		t.Errorf("at the target: %+v, want usable", r)
	}
	// Without meta/writerMaxSchema the scan judges the file, not this check.
	unknown := edited(t, path, skipped, func(tx *bolt.Tx) error { return tx.Bucket(metaPath[0]).Delete([]byte("writerMaxSchema")) })
	if r := verifyBytes(t, path, unknown); r.Verdict != Corrupt {
		t.Errorf("no writerMaxSchema: %+v, want corrupt", r)
	}
}

// A record, live or archived, whose epochs and claimepochs disagree
// while the counts agree is Corrupt: a claim whose key is gone would be
// authorized a second time.
func TestVerifyClaimEpochs(t *testing.T) {
	path, b := scenarioFile(t)
	const other = "6d2e9a1c-0b3f-4c8d-9e7a-5f4b3c2d1e0f"
	rec := bs("rec", testRecord)
	index := append(rec[:2:2], []byte("claimepochs"))
	key := func(uid string, id ids.EpochID) []byte { return append(uidKey(t, uid), id[:]...) }
	seal := func(tx *bolt.Tx, k []byte, counted int) error {
		g, err := readGen(tx, rec)
		g.Counts.ClaimEpochs += uint64(counted)
		v := Seal(index, k, Header{KindClaimEpoch, payloadV1, Binary}, nil)
		return errors.Join(err, bucketAt(tx, index).Put(k, v), putJSON(tx, rec, genKey, KindGen, &g))
	}
	for _, tc := range []struct {
		name, why string
		edit      func(tx *bolt.Tx) error
	}{
		{"a missing key", "no claimepochs key of its claim " + testUID, func(tx *bolt.Tx) error {
			g, err := readGen(tx, rec)
			g.Counts.ClaimEpochs--
			return errors.Join(err, bucketAt(tx, index).Delete(key(testUID, testEpochID)), putJSON(tx, rec, genKey, KindGen, &g))
		}},
		{"an extra key", "2 keys, the record's 1 epochs", func(tx *bolt.Tx) error { return seal(tx, key(testUID, ids.EpochID{0xe7}), 1) }},
		{"a key under another claim", "no claimepochs key of its claim " + testUID, func(tx *bolt.Tx) error {
			return errors.Join(bucketAt(tx, index).Delete(key(testUID, testEpochID)), seal(tx, key(other, testEpochID), 0))
		}},
		{"a missing key in an archived record", "no claimepochs key of its claim " + other, func(tx *bolt.Tx) error {
			const gone = "lab.10.77.0.13"
			l := &LocalTx{tx}
			err := errors.Join(l.CreateRecord(gone, Gen{Incarnation: 3}),
				l.AddEpoch(gone, testEpochID, Epoch{Block: testDevice, ClaimUID: other, BootID: testBootID}), l.ArchiveRecord(gone))
			archived := bs("archive", string(binary.BigEndian.AppendUint64(nil, 3)), gone)
			g, gerr := readGen(tx, archived)
			g.Counts.ClaimEpochs--
			return errors.Join(err, gerr, bucketAt(tx, append(archived, []byte("claimepochs"))).Delete(key(other, testEpochID)),
				putJSON(tx, archived, genKey, KindGen, &g))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if r := verifyBytes(t, path, edited(t, path, b, tc.edit)); r.Verdict != Corrupt || !strings.Contains(r.Evidence, tc.why) {
				t.Errorf("Verify = %+v, want corrupt with %q", r, tc.why)
			}
		})
	}
}

// BenchmarkVerifyClaimEpochs checks a record of n epochs against its
// claimepochs, as each start's verification does.
func BenchmarkVerifyClaimEpochs(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			db := testDB(b)
			mustUpdate(b, db, func(tx *bolt.Tx) error {
				l := &LocalTx{tx}
				if err := errors.Join(putMeta(tx, testMeta), putRecord(l)); err != nil {
					return err
				}
				for i := range n {
					e := testEpoch
					e.ClaimUID = fmt.Sprintf("00000000-0000-4000-8000-%012x", i)
					if err := l.AddEpoch(testRecord, ids.EpochID(binary.BigEndian.AppendUint64(make([]byte, 8), uint64(i))), e); err != nil {
						return err
					}
				}
				return nil
			})
			b.ResetTimer()
			for range b.N {
				if err := db.View(func(tx *bolt.Tx) error { return verifyClaimEpochs(tx, bs("rec", testRecord)) }); err != nil {
					b.Fatal(err)
				}
			}
		})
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
