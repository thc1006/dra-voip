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

package node

import (
	"reflect"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

const (
	testRecord = "lab.10.77.0.11"
	testBlock  = "ep-0cb72c033ccec166614dd336"
	testUID    = "3f1e2d4c-5b6a-4978-8c9d-0e1f2a3b4c5d"
)

func testDB(t *testing.T) *bolt.DB {
	t.Helper()
	dir := t.TempDir()
	if err := state.CreateDB(dir, "0b5c2f9e-4d1a-4c3b-9e8f-7a6b5c4d3e2f"); err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(dir + "/" + state.DBName)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	err = state.Update(db, func(l *state.LocalTx) error {
		return l.CreateRecord(testRecord, state.Gen{Incarnation: 1, FirstSeq: 1, NextSeq: 1})
	})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestLedgerIntents(t *testing.T) {
	l := &Ledger{DB: testDB(t), Record: testRecord, Now: func() time.Time { return time.Unix(1, 0) }}
	p := reconcile.Intent{
		TxnID: ids.TxnID{1}, Kind: reconcile.AddBlock, TargetGen: 1,
		Body: reconcile.Body{Block: testBlock, ToState: "Available"},
	}
	err := l.Update(func(tx reconcile.Tx) error {
		if err := tx.SetGens(2, 1); err != nil {
			return err
		}
		if err := tx.WriteIntent(p, reconcile.GrantFiles{}); err != nil {
			return err
		}
		p.State, p.BaseRV, p.Witness = reconcile.Sent, "42", ids.Nonce{7}
		return tx.ChangeIntent(p)
	})
	if err != nil {
		t.Fatal(err)
	}
	var open []reconcile.Intent
	err = l.Update(func(tx reconcile.Tx) error {
		local, acked, err := tx.Gens()
		if err != nil || local != 2 || acked != 1 {
			t.Errorf("gens %d, %d, %v; want 2, 1", local, acked, err)
		}
		open, err = tx.Intents()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || !reflect.DeepEqual(open[0], p) {
		t.Fatalf("intents %+v, want %+v", open, p)
	}
	err = l.Update(func(tx reconcile.Tx) error {
		if err := tx.Abandon(p.TxnID); err != nil {
			return err
		}
		if open, err := tx.Intents(); err != nil || len(open) != 1 || !open[0].Abandoned {
			t.Errorf("after Abandon: %+v, %v", open, err)
		}
		if err := tx.DeleteIntent(p.TxnID); err != nil {
			return err
		}
		open, err = tx.Intents()
		return err
	})
	if err != nil || len(open) != 0 {
		t.Errorf("after DeleteIntent: %+v, %v", open, err)
	}
}

func TestLedgerGrantStoresFiles(t *testing.T) {
	files := reconcile.GrantFiles{Endpoint: []byte("endpoint\n"), CDI: []byte("cdi\n")}
	db := testDB(t)
	l := &Ledger{DB: db, Record: testRecord, Now: time.Now}
	p := reconcile.Intent{TxnID: ids.TxnID{2}, Kind: reconcile.Grant, TargetGen: 1,
		Body: reconcile.Body{Block: testBlock, ToState: "Prepared", ClaimUID: testUID}}
	if err := l.Update(func(tx reconcile.Tx) error { return tx.WriteIntent(p, files) }); err != nil {
		t.Fatal(err)
	}
	err := state.Update(db, func(tx *state.LocalTx) error {
		in, ok, err := tx.Intent(testRecord, p.TxnID)
		if err != nil || !ok {
			t.Fatalf("intent %v, %v", ok, err)
		}
		got, err := tx.GrantFilesFor(testRecord, testUID, in.EndpointSHA256, in.CDISHA256)
		if err != nil || string(got.Endpoint) != "endpoint\n" || string(got.CDI) != "cdi\n" {
			t.Errorf("stored files %q, %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
