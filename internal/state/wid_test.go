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
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

// writeID is the test's writeID for seq: its random half is derived from
// seq, so a lookup can check it.
func writeID(seq uint64) ids.WriteID {
	var w ids.WriteID
	binary.BigEndian.PutUint64(w[:8], seq)
	binary.BigEndian.PutUint64(w[8:], seq*0x9e3779b97f4a7c15+1)
	return w
}

func appendWriteIDs(t *testing.T, db *bolt.DB, r string, from, to uint64) {
	t.Helper()
	localUpdate(t, db, func(tx *LocalTx) error {
		for s := from; s < to; s++ {
			if err := tx.AppendWriteID(r, writeID(s)); err != nil {
				return err
			}
		}
		return nil
	})
}

// historyDB has record r with writeIDs 0 to n-1, then transferred: the
// old record is archived and a new incarnation goes on from n.
func historyDB(t *testing.T, n, after uint64) *bolt.DB {
	t.Helper()
	db := testDB(t)
	db.NoSync = true
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	localUpdate(t, db, func(tx *LocalTx) error { return tx.CreateRecord(testRecord, Gen{Incarnation: 1}) })
	appendWriteIDs(t, db, testRecord, 0, n)
	localUpdate(t, db, func(tx *LocalTx) error {
		if err := tx.ArchiveRecord(testRecord); err != nil {
			return err
		}
		return tx.CreateRecord(testRecord, Gen{Incarnation: 2, FirstSeq: n, NextSeq: n})
	})
	appendWriteIDs(t, db, testRecord, n, n+after)
	return db
}

func inHistory(t *testing.T, db *bolt.DB, w ids.WriteID) bool {
	t.Helper()
	var in bool
	if err := db.View(func(tx *bolt.Tx) (err error) {
		in, err = (&LocalTx{tx}).InHistory(testRecord, w)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return in
}

// Every sequence number before, at and after a transfer whose count is 0,
// 1 or N-1 modulo N is found with its own random half, and not with
// another; one past the end is not found.
func TestWriteIDLookup(t *testing.T) {
	for _, n := range []uint64{WIDChunk, WIDChunk + 1, WIDChunk - 1} {
		db := historyDB(t, n, WIDChunk+2)
		end := n + WIDChunk + 2
		for s := uint64(0); s < end; s++ {
			w := writeID(s)
			if !inHistory(t, db, w) {
				t.Fatalf("n %d: writeID %d is not found", n, s)
			}
			w[15] ^= 1
			if inHistory(t, db, w) {
				t.Fatalf("n %d: writeID %d matched another random half", n, s)
			}
		}
		if inHistory(t, db, writeID(end)) {
			t.Errorf("n %d: the next writeID is in the history", n)
		}
		if err := db.View(verifyCounts); err != nil {
			t.Errorf("n %d: %v", n, err)
		}
	}
}

// The four edges of a Seek: an empty bucket, a number before the first
// chunk, one after the last, and the first one after a transfer.
func TestWriteIDLookupEdges(t *testing.T) {
	db := historyDB(t, 10, 3)
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		_, err := tx.Bucket([]byte("rec")).Bucket([]byte(testRecord)).CreateBucket([]byte("wid-empty"))
		return err
	})
	if err := db.View(func(tx *bolt.Tx) error {
		live := bs("rec", testRecord, "wid")
		for _, tc := range []struct {
			name  string
			path  [][]byte
			seq   uint64
			found bool
		}{
			{"no bucket", bs("rec", "lab.10.77.0.12", "wid"), 0, false},
			{"empty bucket", bs("rec", testRecord, "wid-empty"), 0, false},
			{"before the first chunk", live, 9, false},
			{"after the last", live, 13, false},
			{"start after the transfer", live, 10, true},
			{"last", live, 12, true},
		} {
			got, found, err := lookup(tx, tc.path, tc.seq)
			want := writeID(tc.seq)
			if err != nil || found != tc.found || found && !bytes.Equal(got[:], want[8:]) {
				t.Errorf("%s: %x, %v, %v", tc.name, got, found, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Chunks hold N writeIDs and follow each other; a missing chunk or one
// that does not join is corrupt.
func TestWriteIDChunks(t *testing.T) {
	db := historyDB(t, 0, 2*WIDChunk+1)
	path := bs("rec", testRecord, "wid")
	if err := db.View(func(tx *bolt.Tx) error {
		var starts []uint64
		var sizes []int
		_ = bucketAt(tx, path).ForEach(func(k, v []byte) error {
			starts, sizes = append(starts, binary.BigEndian.Uint64(k)), append(sizes, len(v)-EnvelopeLen)
			return nil
		})
		if len(starts) != 3 || starts[1] != WIDChunk || starts[2] != 2*WIDChunk || sizes[0] != 8*WIDChunk || sizes[2] != 8 {
			t.Errorf("chunks at %v of %v bytes", starts, sizes)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(b *bolt.Bucket) error{
		"missing": func(b *bolt.Bucket) error { return b.Delete(binary.BigEndian.AppendUint64(nil, WIDChunk)) },
		"shifted": func(b *bolt.Bucket) error {
			k, v := b.Cursor().Last()
			k2 := binary.BigEndian.AppendUint64(nil, binary.BigEndian.Uint64(k)+1)
			v2 := Seal(path, k2, Header{KindWID, 1, Binary}, v[headerLen:len(v)-4])
			return errors.Join(b.Delete(bytes.Clone(k)), b.Put(k2, v2))
		},
		"gap": func(b *bolt.Bucket) error {
			k := binary.BigEndian.AppendUint64(nil, 2*WIDChunk)
			v := Seal(path, k, Header{KindWID, 1, Binary}, make([]byte, 16))
			return b.Put(k, v)
		},
	} {
		db := historyDB(t, 0, 2*WIDChunk+1)
		mustUpdate(t, db, func(tx *bolt.Tx) error { return f(bucketAt(tx, path)) })
		if err := db.View(verifyCounts); verdict(err) != Corrupt {
			t.Errorf("%s chunk: %v, want corrupt", name, err)
		}
	}
	// A bad last chunk is never extended and resealed.
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		b := bucketAt(tx, path)
		k, v := b.Cursor().Last()
		bad := bytes.Clone(v)
		bad[headerLen] ^= 1
		return b.Put(bytes.Clone(k), bad)
	})
	err := Update(db, func(tx *LocalTx) error { return tx.AppendWriteID(testRecord, writeID(2*WIDChunk+1)) })
	if verdict(err) != Corrupt {
		t.Errorf("append to a bad chunk: %v, want corrupt", err)
	}
	// Nor is a new chunk started after a full one that ends elsewhere.
	full := historyDB(t, 0, WIDChunk+1)
	mustUpdate(t, full, func(tx *bolt.Tx) error {
		return bucketAt(tx, path).Delete(binary.BigEndian.AppendUint64(nil, WIDChunk))
	})
	if err := Update(full, func(tx *LocalTx) error { return tx.AppendWriteID(testRecord, writeID(WIDChunk+1)) }); verdict(err) != Corrupt {
		t.Errorf("append after a full chunk that ends early: %v, want corrupt", err)
	}
	// A caller's wrong sequence number is its own error, not corruption.
	if err := Update(db, func(tx *LocalTx) error { return tx.AppendWriteID(testRecord, writeID(5)) }); err == nil || verdict(err) != 0 {
		t.Errorf("append out of sequence: %v", err)
	}
}

// N writeIDs make a leaf element of 16 + 8 + E + 8N bytes, and two of them
// with a page header must fit in two pages: 504 does, 507 does not.
func TestWIDChunkFitsTwoPages(t *testing.T) {
	fits := func(n int) bool { return 16+2*(16+8+EnvelopeLen+8*n) <= 2*4096 }
	if !fits(WIDChunk) || !fits(506) || fits(507) {
		t.Errorf("N %d does not fit two 4096-byte pages, or 507 does", WIDChunk)
	}
	db := historyDB(t, 0, 1)
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		if err := (&LocalTx{tx}).AppendWriteID(testRecord, writeID(1)); err != nil {
			return err
		}
		if fp := bucketAt(tx, bs("rec", testRecord, "wid")).FillPercent; fp != 1.0 {
			t.Errorf("FillPercent %v, want 1.0", fp)
		}
		return nil
	})
}

// With no chunk left, a new writeID must be the record's first one.
func TestAppendWithNoChunks(t *testing.T) {
	db := historyDB(t, 0, 3)
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		return bucketAt(tx, bs("rec", testRecord)).DeleteBucket([]byte("wid"))
	})
	err := Update(db, func(tx *LocalTx) error { return tx.AppendWriteID(testRecord, writeID(3)) })
	if verdict(err) != Corrupt {
		t.Errorf("append with no chunks after 3 writeIDs: %v, want corrupt", err)
	}
}
