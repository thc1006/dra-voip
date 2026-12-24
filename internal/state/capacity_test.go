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

import "testing"

// A record's room grows with its history and covers the bytes stored.
func TestRecordBytes(t *testing.T) {
	db := testDB(t)
	mustUpdate(t, db, scenario)
	measure := func() int {
		var n int
		if err := View(db, func(tx *LocalTx) (err error) { n, err = tx.RecordBytes(testRecord); return err }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := measure()
	if err := Update(db, func(tx *LocalTx) error {
		g, err := tx.Gen(testRecord)
		if err != nil {
			return err
		}
		for s := range uint64(4 * WIDChunk) {
			if err := tx.AppendWriteID(testRecord, writeID(g.NextSeq+s)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if after := measure(); before < 4096 || after < before+4*8*WIDChunk {
		t.Errorf("%d bytes before, %d after %d more writeIDs", before, after, 4*WIDChunk)
	}
	if err := View(db, func(tx *LocalTx) error { _, err := tx.RecordBytes("lab.10.77.0.99"); return err }); err == nil {
		t.Error("measured a record that is not there")
	}
}
