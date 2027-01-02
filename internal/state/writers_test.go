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
	"slices"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"

	"github.com/thc1006/dra-voip/internal/ids"
)

// writers has one write of each kind, on the database of writersDB, and
// the kinds of values that it opens first.
var writers = map[string]struct {
	write func(*LocalTx) error
	opens string
}{
	"AddBoot":      {func(l *LocalTx) error { return l.AddBoot("0a8b3c1d-5e2f-4a6b-8c7d-9e0f1a2b3c4d", Boot{}) }, "counts"},
	"AddClaim":     {func(l *LocalTx) error { _, err := l.AddClaim(Granted, newUID, testGrant); return err }, "counts"},
	"CreateRecord": {func(l *LocalTx) error { return l.CreateRecord("lab.10.77.0.12", testGen) }, "counts"},
	"ChangeGen":    {func(l *LocalTx) error { return l.ChangeGen(testRecord, func(*Gen) error { return nil }) }, "counts gen"},
	"SetIncarnation": {func(l *LocalTx) error {
		r := "lab.10.77.0.12" // testRecord acked a generation
		return errors.Join(l.CreateRecord(r, Gen{Incarnation: 1}), l.SetIncarnation(r, 2))
	}, "counts"},
	"AddBlock": {func(l *LocalTx) error {
		b := BlockRecord{Def: slices.Clone(testDef), State: "Available", StateBootID: testBootID}
		b.Def[4] = "media=udp:41000-41099"
		return l.AddBlock(testRecord, b)
	}, "counts gen"},
	"ChangeBlock": {func(l *LocalTx) error {
		return l.ChangeBlock(testRecord, testName(), func(*BlockRecord) error { return nil })
	}, "block counts"},
	"WriteIntent": {func(l *LocalTx) error {
		return l.WriteIntent(testRecord, ids.TxnID{1}, Intent{Kind: IntentInit, State: IntentSent})
	}, "counts gen"},
	"WriteGrantIntent": {func(l *LocalTx) error {
		in := grantIntent()
		in.Body.ClaimUID = newUID
		return l.WriteGrantIntent(testRecord, ids.TxnID{1}, in, testFiles)
	}, "counts gen"},
	"ChangeIntent": {func(l *LocalTx) error { return l.ChangeIntent(testRecord, testTxn, func(*Intent) error { return nil }) }, "counts intent"},
	"AddAttempt":   {func(l *LocalTx) error { _, err := l.AddAttempt(testRecord, testTxn, writeID(3)); return err }, "counts gen intent"},
	"Abandon":      {func(l *LocalTx) error { return l.Abandon(testRecord, testTxn, 1) }, "counts gen"},
	"DeleteIntent": {func(l *LocalTx) error { return l.DeleteIntent(testRecord, testTxn) }, "counts gen intent"},
	"AddEpoch":     {func(l *LocalTx) error { return l.AddEpoch(testRecord, ids.EpochID{1}, testEpoch) }, "counts gen"},
	"ChangeEpoch": {func(l *LocalTx) error {
		return l.ChangeEpoch(testRecord, testEpochID, func(*Epoch) error { return nil })
	}, "counts epoch"},
	"AddEvent": {func(l *LocalTx) error { return l.AddEvent(testRecord, ids.EventID{1}, testEvent) }, "counts gen"},
	"ChangeEvent": {func(l *LocalTx) error {
		return l.ChangeEvent(testRecord, testEventID, func(*Event) error { return nil })
	}, "counts event"},
	"AddSync":       {func(l *LocalTx) error { return l.AddSync(testRecord, 6, testChange) }, "counts gen"},
	"DeleteSync":    {func(l *LocalTx) error { return l.DeleteSync(testRecord, 5) }, "counts gen sync"},
	"AppendWriteID": {func(l *LocalTx) error { return l.AppendWriteID(testRecord, writeID(1)) }, "counts gen wid"},
	"ArchiveRecord": {func(l *LocalTx) error { return l.ArchiveRecord(testRecord) },
		"abandoned attempt block claimEpoch counts epoch event file gen intent sync wid"},
}

const newUID = "7c1e5a3b-0d2f-4b6a-8e9c-1f2a3b4c5d6e"

func writersDB(t *testing.T) *bolt.DB {
	db := recordDB(t)
	mustUpdate(t, db, putHistory)
	localUpdate(t, db, func(l *LocalTx) error { return l.AppendWriteID(testRecord, writeID(0)) })
	return db
}

// rolledBack runs f in a transaction that is not committed.
func rolledBack(t *testing.T, db *bolt.DB, f func(*bolt.Tx) error) error {
	t.Helper()
	tx, err := db.Begin(true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	return f(tx)
}

// Each writer returns the error of a write that bbolt refuses.
func TestWritersReturnErrors(t *testing.T) {
	db := writersDB(t)
	for name, w := range writers {
		if err := rolledBack(t, db, func(tx *bolt.Tx) error { return w.write(&LocalTx{tx}) }); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if err := View(db, w.write); !errors.Is(err, bolterrors.ErrTxNotWritable) {
			t.Errorf("%s in a read-only transaction: %v", name, err)
		}
	}
}

// Each writer refuses a corrupt value among those that it opens.
func TestWritersRefuseCorrupt(t *testing.T) {
	db := writersDB(t)
	values := valuesOf(t, db)
	for name, w := range writers {
		var refused []string
		for _, v := range values {
			err := rolledBack(t, db, func(tx *bolt.Tx) error {
				bad := bytes.Clone(v.value)
				bad[headerLen] ^= 1
				if err := bucketAt(tx, v.path).Put(v.key, bad); err != nil {
					t.Fatal(err)
				}
				return w.write(&LocalTx{tx})
			})
			if verdict(err) == Corrupt {
				refused = append(refused, v.name)
			} else if err != nil {
				t.Errorf("%s with a corrupt %s: %v", name, v.name, err)
			}
		}
		slices.Sort(refused)
		if got := strings.Join(slices.Compact(refused), " "); got != w.opens {
			t.Errorf("%s refuses a corrupt %q, want %q", name, got, w.opens)
		}
	}
}
