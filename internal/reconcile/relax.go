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
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/utils/clock"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Time budget of a relaxation.
const (
	R     = 20 * time.Second        // with the CAS, from before the external lock
	TAPI  = 1500 * time.Millisecond // one API request; the most a CAS waits
	Ww    = 3 * time.Second         // the witness, a target
	TPost = time.Second             // files and commit after the CAS, a target
)

// ErrUnknown marks a CAS sent without an answer; its intent stays.
var ErrUnknown = errors.New("CAS outcome unknown")

// Config is what a Reconciler works on: one record and this boot.
type Config struct {
	Name          string // of the EndpointOwnership
	MachineUUID   string
	Incarnation   int64 // of the last owner; row 7's CAS moves it on, under the external lock
	BootNonce     ids.Nonce
	WitnessSource string
	External      ExternalStore
	Ledger        Ledger
	Clock         clock.WithTickerAndDelayedExecution // the real clock if nil
	Log           *slog.Logger                        // slog.Default() if nil
	Events        *events.Recorder                    // discards if nil
	// Quarantine moves block from state from to Quarantined for reason.
	Quarantine func(ctx context.Context, block, from, reason string) error
	// AbandonEnded abandons AuthorizeStart intent in if its caller has
	// ended, and reports whether it did.
	AbandonEnded func(ctx context.Context, in Intent) (bool, error)
}

// Reconciler runs the relaxations of one record.
type Reconciler struct {
	Config
	ext *locks.Lock // the external lock
}

// New returns a Reconciler for c.
func New(c Config) *Reconciler {
	if c.Clock == nil {
		c.Clock = clock.RealClock{}
	}
	c.Log = cmp.Or(c.Log, slog.Default())
	if c.Events == nil {
		c.Events = events.New(io.Discard, "", 0, func() (int64, int64) { return 0, 0 })
	}
	return &Reconciler{Config: c, ext: locks.NewLock()}
}

// lock takes the external lock for holder. Its release records how long
// the lock was waited for and held.
func (r *Reconciler) lock(ctx context.Context, holder string) (context.Context, func(), error) {
	start := r.Clock.Now()
	ctx, unlock, err := locks.Acquire(ctx, locks.External, r.ext, 0)
	if err != nil {
		return ctx, nil, err
	}
	got := r.Clock.Now()
	return ctx, func() {
		unlock()
		_ = r.Events.Record("external-lock", map[string]any{"holder": holder, "waitNs": got.Sub(start), "heldNs": r.Clock.Since(got)})
	}, nil
}

// Relax runs a relaxation up to its CAS. ctx only decides whether it may
// start: the API calls have their own context, bounded by R, and the CAS
// also by TAPI. check, if not nil, gets the base read under the external
// lock, and an error from it stops the relaxation. A Confirmed intent is
// then committed by the caller with Commit. On error the intent is
// abandoned, or stays Sent after an ErrUnknown.
func (r *Reconciler) Relax(ctx context.Context, kind RelaxKind, body Body, check func(*v1alpha1.EndpointOwnership) error) (Intent, error) {
	if err := ctx.Err(); err != nil {
		return Intent{}, err
	}
	if dl, ok := ctx.Deadline(); ok {
		if left := dl.Sub(r.Clock.Now()); left < R+TPost {
			return Intent{}, fmt.Errorf("%w: %v left, a relaxation needs %v", ErrRetry, left, R+TPost)
		}
	}
	rctx, cancel := r.within(context.WithoutCancel(ctx), R)
	defer cancel()
	// The wait for the lock ends early, but the context Acquire returns,
	// which carries the lock's rank, lasts until R.
	lctx, lcancel := context.WithCancel(rctx)
	defer lcancel()
	t := r.Clock.AfterFunc(R-8*TAPI-Ww, lcancel)
	rctx, unlock, err := r.lock(lctx, kind.String())
	if err == nil && !t.Stop() {
		unlock()
		err = locks.ErrLockTimeout
	}
	if err != nil {
		return Intent{}, fmt.Errorf("%w: the external lock is busy", ErrRetry)
	}
	defer unlock()
	if err := r.sync(rctx); err != nil {
		return Intent{}, err
	}
	in, base, err := r.toBase(rctx, kind, body)
	if err == nil && check != nil {
		err = check(base)
	}
	if err == nil && rctx.Err() != nil {
		err = fmt.Errorf("%w: R passed before the CAS", ErrRetry)
	}
	if err != nil {
		if in.TxnID != (ids.TxnID{}) {
			err = errors.Join(err, r.abandon(in.TxnID))
		}
		return in, err
	}
	return r.cas(rctx, in, base)
}

// cas is step 4. Its writeID is on disk before it goes out. It does not
// go out once ctx is done, and waits for its answer until then or TAPI.
func (r *Reconciler) cas(ctx context.Context, in Intent, base *v1alpha1.EndpointOwnership) (Intent, error) {
	var w ids.WriteID
	attempts := 0
	in.State = Sent
	err := r.Ledger.Update(func(tx Tx) error {
		// A tightening may have abandoned it since the base read.
		stored, ok, err := openIntent(tx, in.TxnID)
		if !ok {
			return cmp.Or(err, fmt.Errorf("%w: intent %v was abandoned", ErrRetry, in.TxnID))
		}
		attempts = len(stored.Attempts) + 1
		if w, err = tx.NextWriteID(); err != nil {
			return err
		}
		if err := tx.AddAttempt(in.TxnID, w); err != nil {
			return err
		}
		return tx.ChangeIntent(in)
	})
	if err == nil && ctx.Err() != nil {
		err = fmt.Errorf("%w: R passed before the CAS", ErrRetry)
	}
	if err != nil {
		return in, errors.Join(err, r.abandon(in.TxnID))
	}
	in.Attempts = append(in.Attempts, w)
	if in.Kind == Init7 {
		r.Incarnation = base.Spec.Owners[len(base.Spec.Owners)-1].Incarnation
	}
	eo := base.DeepCopy()
	st := &eo.Status
	st.Generation, st.TxnID, st.WriteID = int64(in.TargetGen), in.TxnID.String(), w.String()
	st.WriterIncarnation, st.BootNonce = r.Incarnation, r.BootNonce.String()
	cctx, cancel := r.within(ctx, TAPI)
	defer cancel()
	sent := r.Clock.Now()
	_, err = r.External.UpdateStatus(cctx, eo, in.BaseRV)
	_ = r.Events.Record("cas", map[string]any{"kind": in.Kind.String(), "txn": in.TxnID.String(),
		"tookNs": r.Clock.Since(sent), "ok": err == nil, "conflict": apierrors.IsConflict(err)})
	// The base is gone, so this CAS can never take effect; after a retry,
	// an earlier attempt may have taken it.
	if apierrors.IsConflict(err) && attempts == 1 {
		return in, errors.Join(fmt.Errorf("%w: CAS: %w", ErrRetry, err), r.abandon(in.TxnID))
	}
	if err != nil {
		return in, fmt.Errorf("%w: %w: %w", ErrRetry, ErrUnknown, err)
	}
	in, err = r.confirm(in)
	if err != nil {
		return in, err
	}
	switch in.Kind {
	case Grant:
		err = fault.Point(fault.PrepareAfterCAS)
	case AuthorizeStart:
		err = fault.Point(fault.AuthorizeAfterCAS)
	}
	return in, err
}

// confirm stores that the CAS of in took effect.
func (r *Reconciler) confirm(in Intent) (Intent, error) {
	in.State = Confirmed
	err := r.Ledger.Update(func(tx Tx) error {
		if _, ok, err := openIntent(tx, in.TxnID); !ok {
			// Row 11 of the reconcile table settles a CAS that took effect.
			return cmp.Or(err, fmt.Errorf("%w: intent %v was abandoned after its CAS took effect", ErrTable, in.TxnID))
		}
		return tx.ChangeIntent(in)
	})
	if err != nil && !errors.Is(err, ErrTable) {
		err = fmt.Errorf("%w: %w: confirmed CAS not stored: %w", ErrRetry, ErrUnknown, err)
	}
	return in, err
}

// Commit is step 5, in the caller's transaction: ackedGen moves to TargetGen.
func (r *Reconciler) Commit(tx Tx, txn ids.TxnID) error {
	in, ok, err := openIntent(tx, txn)
	if err != nil {
		return err
	}
	if !ok || in.State != Confirmed {
		return fmt.Errorf("intent %v is not confirmed and open", txn)
	}
	local, acked, err := tx.Gens()
	if err != nil {
		return err
	}
	if err := tx.SetGens(local, max(acked, in.TargetGen)); err != nil {
		return err
	}
	return tx.DeleteIntent(txn)
}

func (r *Reconciler) abandon(txn ids.TxnID) error {
	return r.Ledger.Update(func(tx Tx) error { return tx.Abandon(txn) })
}

// within returns a context that r's clock cancels after d.
func (r *Reconciler) within(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	t := r.Clock.AfterFunc(d, cancel)
	return ctx, func() {
		t.Stop()
		cancel()
	}
}

// begin writes the intent of a relaxation, step 1, under a new txnID and
// the next generation. It refuses while a tightening waits for its sync
// or another intent is open.
func (r *Reconciler) begin(kind RelaxKind, body Body) (Intent, error) {
	in := Intent{Kind: kind, Init: kind == Init6 || kind == Init7, Body: body}
	rand.Read(in.TxnID[:])
	err := r.Ledger.Update(func(tx Tx) error {
		open, err := tx.Intents()
		if err != nil {
			return err
		}
		// An open intent leaves the generation unsynced too.
		if i := slices.IndexFunc(open, func(in Intent) bool { return !in.Abandoned }); i >= 0 {
			o := open[i]
			what := fmt.Sprintf("%v of block %q", o.Kind, o.Body.Block)
			switch {
			case o.Init:
				what = "an initialization"
			case o.Kind == AddBlock || o.Kind == CoolingToAvailable:
				// The ledger may keep the two as one kind.
				what = fmt.Sprintf("%v or %v of block %q", AddBlock, CoolingToAvailable, o.Body.Block)
			case o.Body.ClaimUID != "":
				what += fmt.Sprintf(" for claim %q", o.Body.ClaimUID)
			}
			return fmt.Errorf("%w: intent %v is open: %s", ErrRetry, o.TxnID, what)
		}
		local, acked, err := tx.Gens()
		if err != nil {
			return err
		}
		if local != acked {
			return fmt.Errorf("%w: generation %d is not synced", ErrRetry, local)
		}
		in.TargetGen = local + 1
		if err := tx.SetGens(in.TargetGen, acked); err != nil {
			return err
		}
		return tx.WriteIntent(in)
	})
	if err != nil {
		return Intent{}, err
	}
	switch kind {
	case Grant:
		err = fault.Point(fault.PrepareAfterIntent)
	case AuthorizeStart:
		err = fault.Point(fault.AuthorizeAfterIntent)
	}
	return in, err
}

// checkBase returns an ErrTable error unless eo, as read for a status
// write, allows this relaxation. Initializations compare only their own
// condition: generation 0, or a writerIncarnation below the owner's.
func (r *Reconciler) checkBase(tx Tx, kind RelaxKind, eo *v1alpha1.EndpointOwnership) error {
	st := eo.Status
	switch kind {
	case Init6:
		if st.Generation != 0 {
			return fmt.Errorf("%w: generation %d, not 0", ErrTable, st.Generation)
		}
		return nil
	case Init7:
		if len(eo.Spec.Owners) == 0 || st.WriterIncarnation >= eo.Spec.Owners[len(eo.Spec.Owners)-1].Incarnation {
			return fmt.Errorf("%w: no owner, or written by incarnation %d already", ErrTable, st.WriterIncarnation)
		}
		return nil
	}
	return r.checkWritten(tx, eo)
}

// checkWritten is checkBase for a record already written: it must be this
// machine's and boot's, written at the owner's incarnation and at
// ackedGen, last by this node, and without unacked conflicts.
func (r *Reconciler) checkWritten(tx Tx, eo *v1alpha1.EndpointOwnership) error {
	if err := r.CheckOwner(eo); err != nil {
		return err
	}
	st, o := eo.Status, eo.Spec.Owners[len(eo.Spec.Owners)-1]
	_, acked, err := tx.Gens()
	if err != nil {
		return err
	}
	w, werr := ids.ParseWriteID(st.WriteID)
	seen, err := tx.WriteIDSeen(w)
	switch {
	case err != nil:
		return err
	case o.Incarnation != r.Incarnation:
		return fmt.Errorf("%w: owner %s incarnation %d", ErrTable, o.MachineUUID, o.Incarnation)
	case st.BootNonce != r.BootNonce.String():
		return fmt.Errorf("%w: bootNonce %q is not this boot's", ErrTable, st.BootNonce)
	case st.Generation < 0 || uint64(st.Generation) != acked:
		return fmt.Errorf("%w: generation %d, ackedGen %d", ErrTable, st.Generation, acked)
	case werr != nil || !seen:
		return fmt.Errorf("%w: writeID %q is not this node's", ErrTable, st.WriteID)
	}
	return nil
}

// CheckOwner returns an ErrTable error unless eo is this machine's, was
// written at the owner's incarnation and has no unacked conflict.
func (r *Reconciler) CheckOwner(eo *v1alpha1.EndpointOwnership) error {
	if len(eo.Spec.Owners) == 0 {
		return fmt.Errorf("%w: no owner", ErrTable)
	}
	st, o := eo.Status, eo.Spec.Owners[len(eo.Spec.Owners)-1]
	switch {
	case o.MachineUUID != r.MachineUUID:
		return fmt.Errorf("%w: owner %s incarnation %d", ErrTable, o.MachineUUID, o.Incarnation)
	case st.WriterIncarnation != o.Incarnation:
		return fmt.Errorf("%w: written by incarnation %d, not %d", ErrTable, st.WriterIncarnation, o.Incarnation)
	case int64(len(st.Conflicts)) > eo.Spec.ConflictAck:
		return fmt.Errorf("%w: unacked conflicts", ErrTable)
	}
	return nil
}

// openIntent returns the intent of txn; ok is false once it is gone or
// abandoned.
func openIntent(tx Tx, txn ids.TxnID) (in Intent, ok bool, err error) {
	open, err := tx.Intents()
	if err != nil {
		return Intent{}, false, err
	}
	i := slices.IndexFunc(open, func(in Intent) bool { return in.TxnID == txn })
	if i < 0 || open[i].Abandoned {
		return Intent{}, false, nil
	}
	return open[i], true, nil
}
