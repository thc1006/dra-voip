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

package reconcile

import (
	"errors"
	"testing"

	"github.com/thc1006/dra-voip/internal/ids"
)

var errDisk = errors.New("no space left on device")

// failingLedger fails one call of a transaction, the one after left others.
type failingLedger struct {
	*fakeLedger
	left   int
	failed bool
}

func (l *failingLedger) Update(f func(Tx) error) error {
	return l.fakeLedger.Update(func(tx Tx) error { return f(&failingTx{tx, l}) })
}

func (l *failingLedger) next() error {
	l.left--
	if l.left != -1 {
		return nil
	}
	l.failed = true
	return errDisk
}

type failingTx struct {
	Tx
	l *failingLedger
}

func (t *failingTx) Gens() (uint64, uint64, error) {
	local, acked, _ := t.Tx.Gens()
	return local, acked, t.l.next()
}

func (t *failingTx) SetGens(local, acked uint64) error {
	return errors.Join(t.Tx.SetGens(local, acked), t.l.next())
}

func (t *failingTx) Intents() ([]Intent, error) {
	in, _ := t.Tx.Intents()
	return in, t.l.next()
}

func (t *failingTx) WriteIntent(in Intent) error {
	return errors.Join(t.Tx.WriteIntent(in), t.l.next())
}
func (t *failingTx) ChangeIntent(in Intent) error {
	return errors.Join(t.Tx.ChangeIntent(in), t.l.next())
}
func (t *failingTx) DeleteIntent(txn ids.TxnID) error {
	return errors.Join(t.Tx.DeleteIntent(txn), t.l.next())
}
func (t *failingTx) Abandon(txn ids.TxnID) error { return errors.Join(t.Tx.Abandon(txn), t.l.next()) }

func (t *failingTx) NextWriteID() (ids.WriteID, error) {
	w, _ := t.Tx.NextWriteID()
	return w, t.l.next()
}

func (t *failingTx) AddAttempt(txn ids.TxnID, w ids.WriteID) error {
	return errors.Join(t.Tx.AddAttempt(txn, w), t.l.next())
}

func (t *failingTx) AddSync(gen uint64, c Change) error {
	return errors.Join(t.Tx.AddSync(gen, c), t.l.next())
}
func (t *failingTx) DeleteSync(gen uint64) error {
	return errors.Join(t.Tx.DeleteSync(gen), t.l.next())
}

func (t *failingTx) WriteIDSeen(w ids.WriteID) (bool, error) {
	seen, _ := t.Tx.WriteIDSeen(w)
	return seen, t.l.next()
}

func (t *failingTx) Holdings() (map[string]Holding, error) {
	held, _ := t.Tx.Holdings()
	return held, t.l.next()
}

// eachFailure runs f, which arms l with left = n, with each call of its
// transactions failing in turn, and last with none. f returns the error of
// the step under test, which is that of the call.
func eachFailure(t *testing.T, f func(n int, r *Reconciler, l *failingLedger, a *fakeAPI) error) {
	t.Helper()
	for n := 0; ; n++ {
		r, fl, a := withAPI()
		l := &failingLedger{fakeLedger: fl, left: -1}
		r.Ledger = l
		err := f(n, r, l, a)
		if !l.failed {
			if n == 0 || err != nil {
				t.Errorf("no failure at call %d: %v", n, err)
			}
			return
		}
		if !errors.Is(err, errDisk) {
			t.Errorf("call %d failed: %v, want %v", n, err, errDisk)
		}
	}
}

// A relaxation whose write to state.db fails sends no CAS, or keeps its
// intent open as one whose outcome is unknown.
func TestRelaxLedgerFails(t *testing.T) {
	eachFailure(t, func(n int, r *Reconciler, l *failingLedger, a *fakeAPI) error {
		l.left = n
		_, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
		open := 0
		for _, in := range l.record().intents {
			if !in.Abandoned {
				open++
			}
		}
		sent := isCAS(a.latest())
		if (open == 1) != sent || l.failed && errors.Is(err, ErrUnknown) != sent {
			t.Errorf("call %d: CAS sent %t, %d open intents, %v", n, sent, open, err)
		}
		return err
	})
}

// A retry, its commit and a heartbeat pass on the error of state.db.
func TestRetryLedgerFails(t *testing.T) {
	eachFailure(t, func(n int, r *Reconciler, l *failingLedger, a *fakeAPI) error {
		a.loseReply = isCAS
		in, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
		if !errors.Is(err, ErrUnknown) {
			t.Fatal(err)
		}
		a.loseReply = nil
		l.left = n
		if _, err := r.RetryCAS(t.Context(), in.TxnID); err != nil {
			return err
		}
		if err := l.Update(func(tx Tx) error { return r.Commit(tx, in.TxnID) }); err != nil {
			return err
		}
		return r.heartbeat(t.Context())
	})
}

// tighten stores a tightening of block b at generation 6.
func (l *failingLedger) tighten(t *testing.T, r *Reconciler) {
	t.Helper()
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
}

// A tightening is stored whole, its relaxation abandoned, or not at all.
func TestTightenLedgerFails(t *testing.T) {
	eachFailure(t, func(n int, r *Reconciler, l *failingLedger, _ *fakeAPI) error {
		l.rec.intents = []Intent{{TxnID: ids.TxnID{1}, Kind: Grant, TargetGen: 5, Body: Body{Block: "b"}}}
		l.left = n
		err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) })
		if rec := l.record(); (rec.local == 6) == l.failed || rec.intents[0].Abandoned == l.failed {
			t.Errorf("call %d failed %t: record %+v", n, l.failed, rec)
		}
		return err
	})
}

// After a sync whose write to state.db failed the next one ends it, also
// when the first had written the record.
func TestSyncLedgerFails(t *testing.T) {
	eachFailure(t, func(n int, r *Reconciler, l *failingLedger, a *fakeAPI) error {
		l.tighten(t, r)
		l.rec.intents = []Intent{{TxnID: ids.TxnID{1}, Kind: Grant, TargetGen: 5, Body: Body{Block: "c"}}}
		l.left = n
		err := r.SyncTightenings(t.Context())
		if acked := l.record().acked; (acked == 6) == l.failed {
			t.Errorf("call %d failed %t: ackedGen %d", n, l.failed, acked)
		}
		l.left = -1
		if err := r.SyncTightenings(t.Context()); err != nil || l.record().acked != 6 || a.latest().Status.Generation != 6 {
			t.Errorf("after call %d: ackedGen %d, generation %d, %v", n, l.record().acked, a.latest().Status.Generation, err)
		}
		return err
	})
}

// So does a sync that only finds an earlier one's write.
func TestCatchUpLedgerFails(t *testing.T) {
	eachFailure(t, func(n int, r *Reconciler, l *failingLedger, a *fakeAPI) error {
		l.tighten(t, r)
		a.loseReply = isCAS
		if err := r.SyncTightenings(t.Context()); err == nil {
			t.Fatal("no error for a lost answer")
		}
		a.loseReply = nil
		l.left = n
		err := r.SyncTightenings(t.Context())
		if acked := l.record().acked; (acked == 6) == l.failed {
			t.Errorf("call %d failed %t: ackedGen %d", n, l.failed, acked)
		}
		return err
	})
}
