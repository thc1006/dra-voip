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
	"testing"

	"github.com/google/uuid"
	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

// flipStored flips one payload byte of the value at key.
func flipStored(t *testing.T, db *bolt.DB, path [][]byte, key []byte) {
	t.Helper()
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		v := bytes.Clone(getValue(tx, path, key))
		v[headerLen] ^= 1
		return bucketAt(tx, path).Put(key, v)
	})
}

// A delete checks the value first: removing a corrupt one would leave no
// evidence for the next start.
func TestDeleteKeepsCorruptValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		path [][]byte
		key  []byte
		del  func(tx *LocalTx) error
	}{
		{"file", bs("rec", testRecord, "files"), append(uidKey(t, testUID), FileCDI), func(tx *LocalTx) error {
			if err := tx.Abandon(testRecord, grantTxn, 1); err != nil {
				return err
			}
			_, err := tx.DeleteGrantFiles(testRecord, testUID)
			return err
		}},
		{"intent", bs("rec", testRecord, "intents"), grantTxn[:], func(tx *LocalTx) error { return tx.DeleteIntent(testRecord, grantTxn) }},
		{"sync", bs("rec", testRecord, "sync"), []byte{0, 0, 0, 0, 0, 0, 0, 5}, func(tx *LocalTx) error { return tx.DeleteSync(testRecord, 5) }},
	} {
		db := filesDB(t)
		localUpdate(t, db, func(tx *LocalTx) error { return tx.AddSync(testRecord, 5, testChange) })
		flipStored(t, db, tc.path, tc.key)
		if err := Update(db, tc.del); verdict(err) != Corrupt {
			t.Errorf("%s: %v, want corrupt", tc.name, err)
		}
		if err := db.View(func(tx *bolt.Tx) error {
			if getValue(tx, tc.path, tc.key) == nil {
				t.Errorf("%s: the corrupt value is gone", tc.name)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// Reads of binary values open them too: one flipped byte is corrupt.
func TestBinaryReadsRejectCorrupt(t *testing.T) {
	boot, _ := uuid.Parse(testBootID)
	for _, tc := range []struct {
		name string
		path [][]byte
		key  []byte
		read func(tx *LocalTx) error
	}{
		{"boot", bs("boots"), boot[:], func(tx *LocalTx) error { _, _, err := readBoot(tx.tx, testBootID); return err }},
		{"attempt", bs("rec", testRecord, "attempts"), append(testTxn[:], 0, 0, 0, 1), func(tx *LocalTx) error {
			_, err := tx.Attempts(testRecord, testTxn)
			return err
		}},
		{"abandoned", bs("rec", testRecord, "abandoned"), []byte{0x7b, 15: 0}, func(tx *LocalTx) error {
			_, err := tx.Abandoned(testRecord, ids.TxnID{0x7b})
			return err
		}},
	} {
		db := intentDB(t)
		mustUpdate(t, db, putHistory)
		flipStored(t, db, tc.path, tc.key)
		if err := db.View(func(tx *bolt.Tx) error { return tc.read(&LocalTx{tx}) }); verdict(err) != Corrupt {
			t.Errorf("%s: %v, want corrupt", tc.name, err)
		}
	}
}
