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
	"slices"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
)

var (
	testTxn    = ids.TxnID{0x7a}
	testIntent = Intent{
		Kind: IntentGrant, TargetGen: 4, State: IntentWritten, BaseRV: "", Witness: ids.Nonce{0x77},
		Body:           IntentBody{Block: testDevice, ToState: "Prepared", ClaimUID: testUID, PodUID: "5d0e8a1c-2b3f-4c6d-9e7f-8a9b0c1d2e3f"},
		EndpointSHA256: strings.Repeat("ab", 32), CDISHA256: strings.Repeat("cd", 32),
	}
)

// putIntents stores a grant intent with two attempts and one abandoned
// txnID in the test record.
func putIntents(tx *LocalTx) error {
	if err := tx.WriteGrantIntent(testRecord, testTxn, grantIntent(), testFiles); err != nil {
		return err
	}
	for _, w := range []ids.WriteID{{0, 0, 0, 0, 0, 0, 0, 1, 0xa1}, {0, 0, 0, 0, 0, 0, 0, 2, 0xa2}} {
		if _, err := tx.AddAttempt(testRecord, testTxn, w); err != nil {
			return err
		}
	}
	return tx.Abandon(testRecord, ids.TxnID{0x7b}, 1765065600000000005)
}

func intentDB(t *testing.T) *bolt.DB {
	t.Helper()
	db := testDB(t)
	mustUpdate(t, db, func(tx *bolt.Tx) error { return putCounts(tx, Counts{}) })
	localUpdate(t, db, putRecord)
	localUpdate(t, db, putIntents)
	return db
}

func TestIntentsAndAttempts(t *testing.T) {
	db := intentDB(t)
	localUpdate(t, db, func(tx *LocalTx) error {
		in, ok, err := tx.Intent(testRecord, testTxn)
		if !ok || in.Attempts != 2 || in.Body != grantIntent().Body {
			t.Errorf("Intent = %+v, %v, %v", in, ok, err)
		}
		ws, err := tx.Attempts(testRecord, testTxn)
		if len(ws) != 2 || ws[1][8] != 0xa2 {
			t.Errorf("Attempts = %x, %v", ws, err)
		}
		if ok, err := tx.Abandoned(testRecord, ids.TxnID{0x7b}); !ok || err != nil {
			t.Errorf("Abandoned = %v, %v", ok, err)
		}
		relax := testIntent
		relax.Kind, relax.EndpointSHA256, relax.CDISHA256 = IntentRelax, "", ""
		if err := tx.WriteIntent(testRecord, testTxn, relax); err == nil {
			t.Error("WriteIntent wrote over an intent")
		}
		if err := tx.WriteIntent(testRecord, ids.TxnID{0x7c}, testIntent); err == nil {
			t.Error("WriteIntent wrote a grant without its files")
		}
		// Another txnID's attempts sort right after these.
		next := testTxn
		next[15] = 1
		if err := tx.WriteIntent(testRecord, next, relax); err != nil {
			return err
		}
		if _, err := tx.AddAttempt(testRecord, next, ids.WriteID{0x99}); err != nil {
			return err
		}
		if ws, err := tx.Attempts(testRecord, testTxn); len(ws) != 2 || err != nil {
			t.Errorf("Attempts = %x, %v, with another txnID's after them", ws, err)
		}
		before := getValue(tx.tx, bs("rec", testRecord, "abandoned"), []byte{0x7b, 15: 0})
		if err := tx.Abandon(testRecord, ids.TxnID{0x7b}, 1); err != nil {
			return err
		}
		if after := getValue(tx.tx, bs("rec", testRecord, "abandoned"), []byte{0x7b, 15: 0}); !bytes.Equal(before, after) {
			t.Error("a second Abandon changed the first one's time")
		}
		if err := del(tx.tx, bs("claims.revoked"), uidKey(t, testUID)); err == nil {
			t.Error("del removed a claim entry")
		}
		if err := tx.WriteIntent(testRecord, ids.TxnID{0x7b}, relax); err == nil {
			t.Error("WriteIntent reused an abandoned txnID")
		}
		return tx.ChangeIntent(testRecord, testTxn, func(in *Intent) error {
			in.State, in.BaseRV, in.Attempts = IntentSent, "1234", 0
			return nil
		})
	})
	localUpdate(t, db, func(tx *LocalTx) error {
		in, _, err := tx.Intent(testRecord, testTxn)
		if in.State != IntentSent || in.Attempts != 2 {
			t.Errorf("after ChangeIntent: %+v", in)
		}
		if err != nil {
			return err
		}
		return tx.DeleteIntent(testRecord, testTxn)
	})
	if err := db.View(func(tx *bolt.Tx) error {
		g, err := readGen(tx, bs("rec", testRecord))
		if g.Counts.Intents != 1 || g.Counts.Attempts != 3 || g.Counts.Abandoned != 1 {
			t.Errorf("counts %+v", g.Counts)
		}
		if err != nil {
			return err
		}
		return verifyCounts(tx)
	}); err != nil {
		t.Error(err)
	}
}

// A retried txnID never grows its intent beyond the digits of the count.
func TestTenThousandAttempts(t *testing.T) {
	db := intentDB(t)
	db.NoSync = true
	size := func() int {
		var n int
		if err := db.View(func(tx *bolt.Tx) error {
			n = len(getValue(tx, bs("rec", testRecord, "intents"), testTxn[:]))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	first := size()
	for batch := range 10 {
		localUpdate(t, db, func(tx *LocalTx) error {
			for i := range 1000 {
				if batch == 9 && i == 998 {
					break
				}
				if _, err := tx.AddAttempt(testRecord, testTxn, ids.WriteID{0x10, byte(batch), byte(i)}); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if got := size(); got != first+4 {
		t.Errorf("after 10000 attempts the intent is %d bytes, %d with 2", got, first)
	}
}

func TestIntentFields(t *testing.T) {
	for name, change := range map[string]func(*Intent){
		"kind":            func(in *Intent) { in.Kind = "grow" },
		"state":           func(in *Intent) { in.State = "Done" },
		"grant files":     func(in *Intent) { in.CDISHA256 = "" },
		"relax files":     func(in *Intent) { in.Kind = IntentRelax },
		"relax endpoint":  func(in *Intent) { in.Kind, in.CDISHA256 = IntentRelax, "" },
		"grant holder":    func(in *Intent) { in.Body.ClaimUID = "" },
		"block":           func(in *Intent) { in.Body.Block = "ep-x" },
		"to state":        func(in *Intent) { in.Body.ToState = "Ready" },
		"caller boot":     func(in *Intent) { in.Body.CallerBootID = "x" },
		"claim":           func(in *Intent) { in.Body.ClaimUID = "x" },
		"pod":             func(in *Intent) { in.Body.PodUID = "x" },
		"init with block": func(in *Intent) { in.Kind, in.EndpointSHA256, in.CDISHA256 = IntentInit, "", "" },
		"relax, no block": func(in *Intent) { in.Kind, in.EndpointSHA256, in.CDISHA256, in.Body.Block = IntentRelax, "", "", "" },
	} {
		in := testIntent
		change(&in)
		if err := in.checkFields(); err == nil {
			t.Errorf("%s: %+v passed", name, in)
		}
	}
	in := testIntent
	in.Kind, in.EndpointSHA256, in.CDISHA256, in.Body.ToState = IntentInit, "", "", ""
	if err := in.checkFields(); err == nil {
		t.Errorf("init with a block and no state: %+v passed", in)
	}
	checkZeroRoundTrip(t, Intent{})
	checkZeroRoundTrip(t, Change{})
}

// One key less or more in intents, attempts and abandoned is corrupt.
func TestIntentCounts(t *testing.T) {
	for _, bucket := range []string{"intents", "attempts", "abandoned"} {
		for _, more := range []bool{false, true} {
			db := intentDB(t)
			path := bs("rec", testRecord, bucket)
			mustUpdate(t, db, func(tx *bolt.Tx) error {
				b := bucketAt(tx, path)
				k, v := b.Cursor().First()
				if !more {
					return b.Delete(k)
				}
				k2 := bytes.Clone(k)
				k2[0] ^= 1
				return b.Put(k2, reseal(path, k2, v))
			})
			if err := db.View(verifyCounts); verdict(err) != Corrupt {
				t.Errorf("%s, one more %v: %v, want corrupt", bucket, more, err)
			}
		}
	}
}

// A txnID whose attempts are stored stays in use after its intent is
// deleted, and an attempt is never written over.
func TestTxnIDWithAttemptsStaysUsed(t *testing.T) {
	db := intentDB(t)
	relax := testIntent
	relax.Kind, relax.EndpointSHA256, relax.CDISHA256 = IntentRelax, "", ""
	localUpdate(t, db, func(tx *LocalTx) error { return tx.DeleteIntent(testRecord, testTxn) })
	if err := Update(db, func(tx *LocalTx) error { return tx.WriteIntent(testRecord, testTxn, relax) }); err == nil {
		t.Error("reused a txnID whose attempts are stored")
	}
	next := ids.TxnID{0x7d}
	localUpdate(t, db, func(tx *LocalTx) error {
		if err := tx.WriteIntent(testRecord, next, relax); err != nil {
			return err
		}
		_, err := tx.AddAttempt(testRecord, next, ids.WriteID{1})
		return err
	})
	// An intent whose count is behind its attempts.
	mustUpdate(t, db, func(tx *bolt.Tx) error {
		return putJSON(tx, intentPath(testRecord), next[:], KindIntent, &relax)
	})
	if err := Update(db, func(tx *LocalTx) error { _, err := tx.AddAttempt(testRecord, next, ids.WriteID{2}); return err }); err == nil {
		t.Error("AddAttempt wrote over a stored attempt")
	}
}

// Intents lists every uncommitted intent of a record in txnID order, each
// opened and decoded; a corrupt one fails the whole list.
func TestIntentsList(t *testing.T) {
	db := intentDB(t)
	relax := testIntent
	relax.Kind, relax.EndpointSHA256, relax.CDISHA256 = IntentRelax, "", ""
	if err := db.View(func(tx *bolt.Tx) error {
		got, err := (&LocalTx{tx}).Intents("lab.10.77.0.12")
		if len(got) != 0 || err != nil {
			t.Errorf("no record: %v, %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	localUpdate(t, db, func(tx *LocalTx) error {
		for _, txn := range []ids.TxnID{{0x7f}, {0x01}} {
			if err := tx.WriteIntent(testRecord, txn, relax); err != nil {
				return err
			}
		}
		return nil
	})
	if err := db.View(func(tx *bolt.Tx) error {
		got, err := (&LocalTx{tx}).Intents(testRecord)
		if err != nil {
			return err
		}
		var txns []ids.TxnID
		for _, in := range got {
			txns = append(txns, in.TxnID)
		}
		want := []ids.TxnID{{0x01}, testTxn, {0x7f}}
		if !slices.Equal(txns, want) || got[1].Kind != IntentGrant || got[0].Kind != IntentRelax {
			t.Errorf("Intents = %v, want %v", txns, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	flipStored(t, db, intentPath(testRecord), []byte{0x7f, 15: 0})
	if err := db.View(func(tx *bolt.Tx) error {
		got, err := (&LocalTx{tx}).Intents(testRecord)
		if verdict(err) != Corrupt || got != nil {
			t.Errorf("with a corrupt intent: %v, %v, want corrupt", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
