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
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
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
		if err := tx.WriteIntent(p); err != nil {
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

// storedFiles returns the files stored with grant intent txn.
func storedFiles(t *testing.T, db *bolt.DB, txn ids.TxnID) state.GrantFiles {
	t.Helper()
	var got state.GrantFiles
	err := state.Update(db, func(tx *state.LocalTx) error {
		in, ok, err := tx.Intent(testRecord, txn)
		if err != nil || !ok {
			return fmt.Errorf("intent %v: %v, %w", txn, ok, err)
		}
		got, err = tx.GrantFilesFor(testRecord, in.Body.ClaimUID, in.EndpointSHA256, in.CDISHA256)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// grantFiles is a Ledger's GrantFiles that needs the block: the files
// are its def and a number that counts the calls.
func grantFiles() func(*state.LocalTx, reconcile.Body) (state.GrantFiles, error) {
	n := 0
	return func(tx *state.LocalTx, b reconcile.Body) (state.GrantFiles, error) {
		blk, ok, err := tx.Block(testRecord, b.Block)
		if err != nil || !ok {
			return state.GrantFiles{}, fmt.Errorf("block %s: %v, %w", b.Block, ok, err)
		}
		n++
		f := fmt.Appendf(nil, "%s %d\n", strings.Join(blk.Def, ","), n)
		return state.GrantFiles{Endpoint: f, CDI: f}, nil
	}
}

// addBlock stores testBlock, block 1 of worker-a, as Available.
func addBlock(t *testing.T, db *bolt.DB) {
	t.Helper()
	def := strings.Split("dra-voip-block-v2,realm=lab,localIP=10.77.0.11,advertisedIP=10.77.0.11,"+
		"media=udp:20000-20255,gateIngress=udp:10.77.0.11:25001,relayBackend=tcp:127.0.0.1:26001,"+
		"kamailioSetID=1,authority=dra", ",")
	err := state.Update(db, func(tx *state.LocalTx) error {
		return tx.AddBlock(testRecord, state.BlockRecord{Def: def, State: "Available", StateBootID: testUID})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLedgerHoldings(t *testing.T) {
	db := testDB(t)
	addBlock(t, db)
	l := &Ledger{DB: db, Record: testRecord, Now: time.Now}
	holdings := func() reconcile.Holding {
		t.Helper()
		var got map[string]reconcile.Holding
		if err := l.Update(func(tx reconcile.Tx) (err error) { got, err = tx.Holdings(); return err }); err != nil || len(got) != 1 {
			t.Fatalf("holdings %+v, %v; want one block", got, err)
		}
		return got[testBlock]
	}
	if got := holdings(); got != (reconcile.Holding{State: "Available"}) {
		t.Errorf("block never authorized: %+v", got)
	}
	epoch := ids.EpochID{3}
	err := state.Update(db, func(tx *state.LocalTx) error {
		if err := tx.AddEpoch(testRecord, epoch, state.Epoch{Block: testBlock, ClaimUID: testUID, BootID: testUID}); err != nil {
			return err
		}
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.State, b.Epoch = "Serving", epoch
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := holdings(), (reconcile.Holding{State: "Serving", Epoch: epoch, ClaimUID: testUID}); got != want {
		t.Errorf("serving block: %+v, want %+v", got, want)
	}
}

func TestLedgerGrantStoresFiles(t *testing.T) {
	db := testDB(t)
	addBlock(t, db)
	l := &Ledger{DB: db, Record: testRecord, Now: time.Now, GrantFiles: grantFiles()}
	p := reconcile.Intent{TxnID: ids.TxnID{2}, Kind: reconcile.Grant, TargetGen: 1,
		Body: reconcile.Body{Block: testBlock, ToState: "Prepared", ClaimUID: testUID}}
	if err := l.Update(func(tx reconcile.Tx) error { return tx.WriteIntent(p) }); err != nil {
		t.Fatal(err)
	}
	want := "dra-voip-block-v2,realm=lab,"
	if got := storedFiles(t, db, p.TxnID); !strings.HasPrefix(string(got.Endpoint), want) || !strings.HasPrefix(string(got.CDI), want) {
		t.Errorf("stored files %q, want the block's", got)
	}
}

func TestLedgerGrantNeedsBlock(t *testing.T) {
	db := testDB(t)
	l := &Ledger{DB: db, Record: testRecord, Now: time.Now, GrantFiles: grantFiles()}
	p := reconcile.Intent{TxnID: ids.TxnID{3}, Kind: reconcile.Grant, TargetGen: 1,
		Body: reconcile.Body{Block: testBlock, ToState: "Prepared", ClaimUID: testUID}}
	if err := l.Update(func(tx reconcile.Tx) error { return tx.WriteIntent(p) }); err == nil {
		t.Error("grant intent written without its block")
	}
	err := l.Update(func(tx reconcile.Tx) error {
		open, err := tx.Intents()
		if len(open) != 0 {
			t.Errorf("intents %+v, want none", open)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// An abandoned grant was never a grant: the claim may ask again.
func TestLedgerRegrantAfterAbandon(t *testing.T) {
	db := testDB(t)
	addBlock(t, db)
	l := &Ledger{DB: db, Record: testRecord, Now: time.Now, GrantFiles: grantFiles()}
	first := reconcile.Intent{TxnID: ids.TxnID{5}, Kind: reconcile.Grant, TargetGen: 1,
		Body: reconcile.Body{Block: testBlock, ToState: "Prepared", ClaimUID: testUID}}
	second := first
	second.TxnID = ids.TxnID{6}
	err := l.Update(func(tx reconcile.Tx) error {
		if err := tx.WriteIntent(first); err != nil {
			return err
		}
		return tx.Abandon(first.TxnID)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = l.Update(func(tx reconcile.Tx) error { return tx.WriteIntent(second) })
	if err != nil {
		t.Fatalf("second grant intent: %v", err)
	}
	if got := storedFiles(t, db, second.TxnID); !strings.HasSuffix(string(got.CDI), " 2\n") {
		t.Errorf("stored files %q, want the second ones", got)
	}
}

// Two writeIDs taken at one sequence number, as after an older state.db came
// back, differ.
func TestWriteIDsOfOneSequence(t *testing.T) {
	l := &Ledger{DB: testDB(t), Record: testRecord, Now: time.Now}
	undone := errors.New("undone")
	var got [2]ids.WriteID
	for i := range got {
		err := l.Update(func(tx reconcile.Tx) (err error) {
			got[i], err = tx.NextWriteID()
			return errors.Join(err, undone)
		})
		if !errors.Is(err, undone) || got[i].Seq() != 1 {
			t.Fatalf("writeID %v, %v; want sequence number 1 and the transaction undone", got[i], err)
		}
	}
	if got[0] == got[1] {
		t.Errorf("writeID %v twice, want two", got[0])
	}
}

func TestLedgerWriteIDs(t *testing.T) {
	l := &Ledger{DB: testDB(t), Record: testRecord, Now: time.Now}
	txn := ids.TxnID{3}
	err := l.Update(func(tx reconcile.Tx) error {
		if err := tx.WriteIntent(reconcile.Intent{TxnID: txn, Kind: reconcile.AddBlock, TargetGen: 1,
			Body: reconcile.Body{Block: testBlock, ToState: "Available"}}); err != nil {
			return err
		}
		var got []ids.WriteID
		for want := uint64(1); want <= 2; want++ {
			w, err := tx.NextWriteID()
			if err != nil {
				return err
			}
			if w.Seq() != want {
				t.Errorf("writeID seq %d, want %d", w.Seq(), want)
			}
			if err := tx.AddAttempt(txn, w); err != nil {
				return err
			}
			got = append(got, w)
		}
		open, err := tx.Intents()
		if err != nil || len(open) != 1 || !slices.Equal(open[0].Attempts, got) {
			t.Errorf("intents %+v, %v; want attempts %v", open, err, got)
		}
		if seen, err := tx.WriteIDSeen(got[1]); err != nil || !seen {
			t.Errorf("WriteIDSeen(%v) = %v, %v", got[1], seen, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLedgerUnderTighten(t *testing.T) {
	db := testDB(t)
	l := &Ledger{DB: db, Record: testRecord, Now: time.Now}
	r := reconcile.New(reconcile.Config{Name: testRecord, Ledger: l})
	open := reconcile.Intent{TxnID: ids.TxnID{4}, Kind: reconcile.AddBlock, TargetGen: 1,
		Body: reconcile.Body{Block: testBlock, ToState: "Available"}}
	err := l.Update(func(tx reconcile.Tx) error {
		if err := tx.WriteIntent(open); err != nil {
			return err
		}
		return r.Tighten(tx, reconcile.Change{Block: testBlock, ToState: "Quarantined", Reason: "ForeignSocket"})
	})
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(db, func(tx *state.LocalTx) error {
		g, err := tx.Gen(testRecord)
		if err != nil || g.LocalGen != 1 || g.AckedGen != 0 {
			t.Errorf("gen %+v, %v; want localGen 1, ackedGen 0", g, err)
		}
		if c, ok, err := tx.Sync(testRecord, 1); err != nil || !ok || c.ToState != "Quarantined" {
			t.Errorf("sync 1 = %+v, %v, %v", c, ok, err)
		}
		if abandoned, err := tx.Abandoned(testRecord, open.TxnID); err != nil || !abandoned {
			t.Errorf("open relaxation of the block not abandoned: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLedgerTakesLocalLock(t *testing.T) {
	l := &Ledger{DB: testDB(t), Record: testRecord, Now: time.Now}
	uid, release, err := locks.Acquire(context.Background(), locks.PerUID, locks.NewLock(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := l.update(uid, func(*ledgerTx) error { return nil }); err != nil {
		t.Errorf("under a per-UID lock: %v", err)
	}
	local, release2, err := locks.Acquire(context.Background(), locks.Local, locks.NewLock(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release2()
	defer func() {
		if recover() == nil {
			t.Error("a second local lock taken without a panic")
		}
	}()
	_ = l.update(local, func(*ledgerTx) error { return nil })
}

// The stored kind and state are state.db's strings; reading back,
// state's one init and one relax kind stand for two kinds each.
func TestLedgerKindsAndStates(t *testing.T) {
	for i, c := range []struct {
		kind, back reconcile.RelaxKind
		stored     string
	}{
		{reconcile.Grant, reconcile.Grant, state.IntentGrant},
		{reconcile.AuthorizeStart, reconcile.AuthorizeStart, state.IntentAuthorize},
		{reconcile.AddBlock, reconcile.AddBlock, state.IntentRelax},
		{reconcile.CoolingToAvailable, reconcile.AddBlock, state.IntentRelax},
		{reconcile.Init6, reconcile.Init6, state.IntentInit},
		{reconcile.Init7, reconcile.Init6, state.IntentInit},
	} {
		db := testDB(t)
		addBlock(t, db)
		l := &Ledger{DB: db, Record: testRecord, Now: time.Now, GrantFiles: grantFiles(),
			StartCheck: func(*state.LocalTx, reconcile.Body) error { return nil }}
		in := reconcile.Intent{TxnID: ids.TxnID{byte(i + 1)}, Kind: c.kind, TargetGen: 1,
			Body: reconcile.Body{Block: testBlock, ToState: "Starting", ClaimUID: testUID, Proto: 2}}
		if c.stored == state.IntentInit {
			in.Body = reconcile.Body{}
		}
		for _, st := range []struct {
			state  reconcile.IntentState
			stored string
		}{{reconcile.Written, state.IntentWritten}, {reconcile.Sent, state.IntentSent}, {reconcile.Confirmed, state.IntentConfirmed}} {
			in.State = st.state
			err := l.Update(func(tx reconcile.Tx) error {
				if st.state == reconcile.Written {
					return tx.WriteIntent(in)
				}
				return tx.ChangeIntent(in)
			})
			if err != nil {
				t.Fatalf("kind %d, state %d: %v", c.kind, st.state, err)
			}
			_ = state.Update(db, func(tx *state.LocalTx) error {
				s, _, err := tx.Intent(testRecord, in.TxnID)
				if err != nil || s.Kind != c.stored || s.State != st.stored {
					t.Errorf("kind %d, state %d: stored %q, %q, %v; want %q, %q", c.kind, st.state, s.Kind, s.State, err, c.stored, st.stored)
				}
				return nil
			})
			_ = l.Update(func(tx reconcile.Tx) error {
				open, err := tx.Intents()
				if err != nil || len(open) != 1 || open[0].Kind != c.back || open[0].State != st.state || open[0].Init != (c.stored == state.IntentInit) || open[0].Body != in.Body {
					t.Errorf("kind %d, state %d: read back %+v, %v; want kind %d, body %+v", c.kind, st.state, open, err, c.back, in.Body)
				}
				return nil
			})
		}
	}
}

// A transaction that gives up waiting for the local lock is noted as
// refused.
func TestLedgerNotesGivenUpWait(t *testing.T) {
	l := &Ledger{DB: testDB(t), Record: testRecord, Now: time.Now}
	_, release, err := locks.Acquire(t.Context(), locks.Local, localLock, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	err = l.update(ctx, func(*ledgerTx) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) || !l.refused.Load() {
		t.Errorf("update: %v, noted as refused: %t; want a deadline and true", err, l.refused.Load())
	}
}

// A generation mirror that cannot be written freezes the ledger: its
// commit stands, and later transactions fail without running until the
// mirror is written again, with the generation state.db holds.
func TestLedgerMirrorFailureFreezes(t *testing.T) {
	run := filepath.Join(t.TempDir(), "run")
	l := &Ledger{DB: testDB(t), Record: testRecord, Now: time.Now, Mirror: run}
	if err := l.Update(func(tx reconcile.Tx) error { return tx.SetGens(5, 5) }); err != nil {
		t.Fatalf("commit with the mirror failing: %v", err)
	}
	ran := false
	if err := l.Update(func(reconcile.Tx) error { ran = true; return nil }); ran || !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("Update while the mirror fails: ran %t, %v; want ErrRetry without running", ran, err)
	}
	if !l.refused.Load() {
		t.Error("Update while the mirror fails: not noted as refused")
	}
	if err := os.Mkdir(run, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := l.Update(func(reconcile.Tx) error { ran = true; return nil }); !ran || err != nil {
		t.Fatalf("Update once the mirror can be written: ran %t, %v", ran, err)
	}
	if b, err := os.ReadFile(filepath.Join(run, testRecord)); string(b) != "v1 1 5\n" {
		t.Errorf("mirror %q, %v; want generation 5", b, err)
	}
}

// dropUnsynced leaves no tightening, not even one above localGen, for a
// later one to meet.
func TestDropUnsynced(t *testing.T) {
	db := testDB(t)
	l := &Ledger{DB: db, Record: testRecord, Now: time.Now}
	err := l.update(t.Context(), func(tx *ledgerTx) error {
		c := reconcile.Change{Block: testBlock, ToState: "Retired", Reason: "Retire"}
		if err := errors.Join(tx.SetGens(2, 1), tx.AddSync(2, c), tx.AddSync(3, c)); err != nil {
			return err
		}
		if err := tx.dropUnsynced(); err != nil {
			return err
		}
		local, acked, err := tx.Gens()
		gens, serr := tx.tx.Syncs(testRecord)
		if local != 1 || acked != 1 || len(gens) > 0 {
			t.Errorf("gens %d, %d, tightenings %v; want 1, 1 and none", local, acked, gens)
		}
		return errors.Join(err, serr)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// AddSync replaces the entry at its generation.
func TestAddSyncReplaces(t *testing.T) {
	l := &Ledger{DB: testDB(t), Record: testRecord, Now: time.Now}
	err := l.update(t.Context(), func(tx *ledgerTx) error {
		for _, to := range []string{"Retired", "Quarantined"} {
			if err := tx.AddSync(1, reconcile.Change{Block: testBlock, ToState: to, Reason: "Retire"}); err != nil {
				return err
			}
		}
		c, ok, err := tx.tx.Sync(testRecord, 1)
		if !ok || c.ToState != "Quarantined" {
			t.Errorf("tightening %+v, %v; want the second one", c, ok)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
