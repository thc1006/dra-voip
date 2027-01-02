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

// Package node prepares claims and starts relays for dra-voip-node.
package node

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// Ledger is reconcile's view of one record in state.db.
type Ledger struct {
	DB     *bolt.DB
	Record string
	Now    func() time.Time
	// GrantFiles makes a grant's files from its block in the intent's tx.
	GrantFiles func(tx *state.LocalTx, b reconcile.Body) (state.GrantFiles, error)
	// StartCheck checks an AuthorizeStart again as its intent is written.
	StartCheck func(tx *state.LocalTx, b reconcile.Body) error
	// Mirror is the tmpfs directory of the record's generation mirror,
	// /run/dra-voip outside tests; none is written if it is empty.
	Mirror string
	// Stop is called, under the local lock, with a commit whose outcome
	// is unknown, or an error about a value that does not open. No write
	// follows it (design L403).
	Stop    func(error)
	stopped error // under the local lock
	behind  bool  // the mirror is older than state.db, under the local lock
	// After a commit that did not happen, no transaction runs before
	// frozen; backoff doubles with each such commit. Under the local lock.
	frozen  time.Time
	backoff time.Duration
	// A transaction was not run or not committed, or an isolation failed,
	// since reconcileRound cleared it.
	refused atomic.Bool
}

// maxBackoff bounds the freeze after a commit that did not happen.
var maxBackoff = 30 * time.Second

// localLock is the local lock of decision 21: a node has one state.db.
var localLock = locks.NewLock()

// update runs f in one state.db transaction under the local lock, taken
// through ctx, so that a test sees a lock taken out of order.
func (l *Ledger) update(ctx context.Context, f func(*ledgerTx) error) error {
	_, release, err := locks.Acquire(ctx, locks.Local, localLock, 0)
	if err != nil {
		l.refused.Store(true)
		return err
	}
	defer release()
	if l.stopped != nil {
		return l.stopped
	}
	if l.Now().Before(l.frozen) {
		l.refused.Store(true)
		return fmt.Errorf("%w: record %s: state.db writes wait until %v after a failed commit", reconcile.ErrRetry, l.Record, l.frozen)
	}
	// No state changes until the mirror is written (design L406).
	if l.behind {
		var g state.Gen
		if err := state.View(l.DB, func(tx *state.LocalTx) (err error) { g, err = tx.Gen(l.Record); return err }); err != nil {
			l.stopIfDamaged(err)
			return err
		}
		if err := l.writeMirror(g); err != nil {
			l.refused.Store(true)
			return fmt.Errorf("%w: record %s: generation mirror: %w", reconcile.ErrRetry, l.Record, err)
		}
	}
	var g state.Gen
	err = state.Update(l.DB, func(tx *state.LocalTx) (err error) {
		t := &ledgerTx{l, tx}
		if err = f(t); err == nil {
			g, _, err = t.gen()
		}
		return err
	})
	switch ce, ok := errors.AsType[*state.CommitError](err); {
	case ok && ce.Unknown:
		l.stopped = ce
		l.Stop(ce)
	case l.stopIfDamaged(err):
	case ok:
		// It did not happen: freeze, then try again (design L403).
		l.backoff = min(max(2*l.backoff, time.Second), maxBackoff)
		l.frozen = l.Now().Add(l.backoff)
		l.refused.Store(true)
		err = fmt.Errorf("%w: %w", reconcile.ErrRetry, err)
	case err == nil:
		l.backoff = 0
	}
	// After the commit and under the local lock (design L406), once a
	// generation was written out: until then a failed initialization
	// lowers localGen again, and a record isolated without its state has
	// none.
	if err == nil && l.Mirror != "" && g.AckedGen > 0 {
		_ = l.writeMirror(g)
	}
	return err
}

// stopIfDamaged stops the ledger at err about a value that does not open:
// the next start verifies state.db, and archives a corrupt one.
func (l *Ledger) stopIfDamaged(err error) bool {
	damaged := state.Damaged(l.DB, err)
	if damaged {
		l.stopped = err
		l.Stop(err)
	}
	return damaged
}

// CorruptError ends a node at Err, a value of the state database at Path
// that is corrupt by itself.
type CorruptError struct {
	Path string
	Err  *state.ValueError
}

func (e *CorruptError) Error() string {
	return fmt.Sprintf("%s: %v; the next start verifies it", e.Path, e.Err)
}

// writeMirror writes g to the record's generation mirror. Until a write
// succeeds, the ledger makes no state change.
func (l *Ledger) writeMirror(g state.Gen) error {
	err := state.WriteMirror(l.Mirror, l.Record, g)
	l.behind = err != nil
	if err != nil {
		slog.Error("generation mirror not written; state changes wait for it", "record", l.Record, "err", err)
	}
	return err
}

// Update runs f in one state.db transaction.
func (l *Ledger) Update(f func(reconcile.Tx) error) error {
	return l.update(context.Background(), func(tx *ledgerTx) error { return f(tx) })
}

type ledgerTx struct {
	l  *Ledger
	tx *state.LocalTx
}

// state keeps fewer kinds than reconcile; reading back, only Grant and
// AuthorizeStart need to be exact.
var kinds = map[reconcile.RelaxKind]string{
	reconcile.Grant: state.IntentGrant, reconcile.AuthorizeStart: state.IntentAuthorize,
	reconcile.Init6: state.IntentInit, reconcile.Init7: state.IntentInit,
	reconcile.AddBlock: state.IntentRelax, reconcile.CoolingToAvailable: state.IntentRelax,
}

var kindsBack = map[string]reconcile.RelaxKind{
	state.IntentGrant: reconcile.Grant, state.IntentAuthorize: reconcile.AuthorizeStart,
	state.IntentInit: reconcile.Init6, state.IntentRelax: reconcile.AddBlock,
}

var intentStates = []string{state.IntentWritten, state.IntentSent, state.IntentConfirmed}

// gen is the record's gen, and whether there is one. A gen that does not
// read is an error.
func (t *ledgerTx) gen() (state.Gen, bool, error) {
	g, err := t.tx.Gen(t.l.Record)
	if ve, ok := errors.AsType[*state.ValueError](err); ok {
		return g, false, ve
	}
	return g, err == nil, nil
}

func (t *ledgerTx) Gens() (uint64, uint64, error) {
	g, err := t.tx.Gen(t.l.Record)
	return g.LocalGen, g.AckedGen, err
}

func (t *ledgerTx) SetGens(local, acked uint64) error {
	return t.tx.ChangeGen(t.l.Record, func(g *state.Gen) error {
		g.LocalGen, g.AckedGen = local, acked
		return nil
	})
}

func (t *ledgerTx) Intents() ([]reconcile.Intent, error) {
	all, err := t.tx.Intents(t.l.Record)
	if err != nil {
		return nil, err
	}
	var out []reconcile.Intent
	for _, in := range all {
		abandoned, err := t.tx.Abandoned(t.l.Record, in.TxnID)
		if err != nil {
			return nil, err
		}
		attempts, err := t.tx.Attempts(t.l.Record, in.TxnID)
		if err != nil {
			return nil, err
		}
		b := in.Body
		out = append(out, reconcile.Intent{
			TxnID: in.TxnID, Kind: kindsBack[in.Kind], Init: in.Kind == state.IntentInit,
			Attempts: attempts, Abandoned: abandoned, TargetGen: in.TargetGen,
			Body: reconcile.Body{Block: b.Block, ToState: b.ToState, ClaimUID: b.ClaimUID, PodUID: b.PodUID,
				Epoch: b.Epoch, CallerPID: b.CallerPID, CallerStart: b.CallerStart, CallerBootID: b.CallerBootID, Proto: b.Proto},
			BaseRV: in.BaseRV, Witness: in.Witness,
			State: reconcile.IntentState(slices.Index(intentStates, in.State)),
		})
	}
	return out, nil
}

// set copies what reconcile changes in an intent; the kind, attempt count
// and files stay the store's.
func set(dst *state.Intent, in reconcile.Intent) {
	b := in.Body
	dst.TargetGen, dst.BaseRV, dst.Witness, dst.State = in.TargetGen, in.BaseRV, in.Witness, intentStates[in.State]
	dst.Body = state.IntentBody{Block: b.Block, ToState: b.ToState, ClaimUID: b.ClaimUID, PodUID: b.PodUID,
		Epoch: b.Epoch, CallerPID: b.CallerPID, CallerStart: b.CallerStart, CallerBootID: b.CallerBootID, Proto: b.Proto}
}

// WriteIntent stores a grant with the files of GrantFiles, and an
// AuthorizeStart once StartCheck passes.
func (t *ledgerTx) WriteIntent(in reconcile.Intent) error {
	s := state.Intent{Kind: kinds[in.Kind]}
	set(&s, in)
	if in.Kind == reconcile.AuthorizeStart {
		if err := t.l.StartCheck(t.tx, in.Body); err != nil {
			return err
		}
	}
	if in.Kind != reconcile.Grant {
		return t.tx.WriteIntent(t.l.Record, in.TxnID, s)
	}
	files, err := t.l.GrantFiles(t.tx, in.Body)
	if err != nil {
		return fmt.Errorf("files of grant %v: %w", in.TxnID, err)
	}
	// Stored files of the claim's abandoned grants go first.
	if _, err := t.tx.DeleteGrantFiles(t.l.Record, in.Body.ClaimUID); err != nil {
		return err
	}
	return t.tx.WriteGrantIntent(t.l.Record, in.TxnID, s, files)
}

func (t *ledgerTx) ChangeIntent(in reconcile.Intent) error {
	return t.tx.ChangeIntent(t.l.Record, in.TxnID, func(s *state.Intent) error {
		set(s, in)
		return nil
	})
}

func (t *ledgerTx) DeleteIntent(txn ids.TxnID) error { return t.tx.DeleteIntent(t.l.Record, txn) }

// Abandon abandons txn, and deletes the stored files of a grant unless its
// claim is still in use.
func (t *ledgerTx) Abandon(txn ids.TxnID) error {
	if err := t.tx.Abandon(t.l.Record, txn, t.l.Now().UnixNano()); err != nil {
		return err
	}
	in, _, err := t.tx.Intent(t.l.Record, txn)
	if err == nil && in.Kind == state.IntentGrant {
		_, err = t.tx.DeleteGrantFiles(t.l.Record, in.Body.ClaimUID)
	}
	return err
}

// NextWriteID takes the record's next sequence number with 8 random bytes.
func (t *ledgerTx) NextWriteID() (ids.WriteID, error) {
	g, err := t.tx.Gen(t.l.Record)
	if err != nil {
		return ids.WriteID{}, err
	}
	var w ids.WriteID
	binary.BigEndian.PutUint64(w[:8], g.NextSeq)
	rand.Read(w[8:])
	return w, t.tx.AppendWriteID(t.l.Record, w)
}

func (t *ledgerTx) AddAttempt(txn ids.TxnID, w ids.WriteID) error {
	_, err := t.tx.AddAttempt(t.l.Record, txn, w)
	return err
}

func (t *ledgerTx) WriteIDSeen(w ids.WriteID) (bool, error) { return t.tx.InHistory(t.l.Record, w) }

// Holdings reads each block with the claim of its latest epoch, which is
// empty for a block never authorized.
func (t *ledgerTx) Holdings() (map[string]reconcile.Holding, error) {
	blocks, err := t.tx.Blocks(t.l.Record)
	if err != nil {
		return nil, err
	}
	out := map[string]reconcile.Holding{}
	for _, b := range blocks {
		e, _, err := t.tx.Epoch(t.l.Record, b.Epoch)
		if err != nil {
			return nil, err
		}
		out[b.Name] = reconcile.Holding{State: b.State, Epoch: b.Epoch, ClaimUID: e.ClaimUID, RetiredClean: b.RetiredClean}
	}
	return out, nil
}

// AddSync stores c at gen, in place of an entry that state.db holds there.
func (t *ledgerTx) AddSync(gen uint64, c reconcile.Change) error {
	if err := t.DeleteSync(gen); err != nil {
		return err
	}
	return t.tx.AddSync(t.l.Record, gen, state.Change{Block: c.Block, ToState: c.ToState, ClaimUID: c.ClaimUID, Reason: c.Reason})
}

func (t *ledgerTx) DeleteSync(gen uint64) error { return t.tx.DeleteSync(t.l.Record, gen) }

// dropUnsynced takes localGen back to ackedGen and deletes every
// tightening left to sync, before an initialization is tried again.
func (t *ledgerTx) dropUnsynced() error {
	gens, err := t.tx.Syncs(t.l.Record)
	if err != nil {
		return err
	}
	for _, g := range gens {
		if err := t.DeleteSync(g); err != nil {
			return err
		}
	}
	_, acked, err := t.Gens()
	if err != nil {
		return err
	}
	return t.SetGens(acked, acked)
}
