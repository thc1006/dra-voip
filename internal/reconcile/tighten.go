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
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Tighten records c in the caller's local transaction under a new
// localGen, for SyncTightenings to write out. Open relaxations of the
// same block are abandoned first; an initialization names no block.
func (r *Reconciler) Tighten(tx Tx, c Change) error {
	if c.Block == "" {
		return errors.New("a tightening names its block")
	}
	open, err := tx.Intents()
	if err != nil {
		return err
	}
	for _, in := range open {
		if !in.Abandoned && in.Body.Block == c.Block {
			if err := tx.Abandon(in.TxnID); err != nil {
				return err
			}
		}
	}
	local, acked, err := tx.Gens()
	if err != nil {
		return err
	}
	if err := tx.SetGens(local+1, acked); err != nil {
		return err
	}
	return tx.AddSync(local+1, c)
}

// SyncTightenings writes out the tightenings not synced yet, under the
// external lock. It first sends again the CAS of each intent whose answer
// was lost, other than a grant's, which its claim's next Prepare settles:
// until then the sync and every relaxation wait. An AuthorizeStart whose
// caller has ended is abandoned instead, and so is an intent never sent,
// whose relaxation failed and could not abandon it.
func (r *Reconciler) SyncTightenings(ctx context.Context) error {
	ctx, unlock, err := r.lock(ctx, "SyncTightenings")
	if err != nil {
		return err
	}
	defer unlock()
	var sent []Intent
	err = r.Ledger.Update(func(tx Tx) error {
		open, err := tx.Intents()
		if err != nil {
			return err
		}
		for _, in := range open {
			switch {
			case in.Abandoned:
			case in.State == Written:
				// Under the lock, no relaxation is left to send it.
				if err := tx.Abandon(in.TxnID); err != nil {
					return err
				}
			case in.State == Sent && in.Kind != Grant:
				sent = append(sent, in)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, in := range sent {
		if in.Kind == AuthorizeStart {
			ended, err := r.AbandonEnded(ctx, in)
			if err != nil || ended {
				errs = append(errs, err)
				continue
			}
		}
		_, err := r.retry(ctx, in.TxnID)
		errs = append(errs, err)
	}
	return errors.Join(append(errs, r.sync(ctx))...)
}

// sync writes localGen with a new writeID, and adds the Retired blocks to
// status.retiredBlocks (design L324), unless localGen is synced already or
// an intent is open: the base of a CAS in flight or confirmed must stay.
func (r *Reconciler) sync(ctx context.Context) error {
	var gen, acked uint64
	open := false
	err := r.Ledger.Update(func(tx Tx) error {
		var err error
		if gen, acked, err = tx.Gens(); err != nil {
			return err
		}
		intents, err := tx.Intents()
		open = slices.ContainsFunc(intents, func(in Intent) bool { return !in.Abandoned })
		return err
	})
	if err != nil || gen == acked || open {
		return err
	}
	sctx, cancel := r.within(ctx, 2*TAPI)
	defer cancel()
	eo, _, err := r.External.Get(sctx, r.Name)
	if err != nil {
		return fmt.Errorf("%w: sync: %w", ErrRetry, err)
	}
	var w ids.WriteID
	var held map[string]Holding
	caughtUp := false
	err = r.Ledger.Update(func(tx Tx) error {
		// Row 12: an earlier sync by the last owner took effect but its
		// answer was lost.
		o := eo.Spec.Owners
		initialized := len(o) > 0 && eo.Status.WriterIncarnation == o[len(o)-1].Incarnation
		if ext := eo.Status.Generation; initialized && ext > 0 && uint64(ext) > acked && uint64(ext) <= gen {
			wid, werr := ids.ParseWriteID(eo.Status.WriteID)
			seen, err := tx.WriteIDSeen(wid)
			if err != nil {
				return err
			}
			if werr == nil && seen {
				if err := advance(tx, uint64(ext)); err != nil {
					return err
				}
				caughtUp = uint64(ext) == gen
			}
		}
		if caughtUp {
			return nil
		}
		if err := r.checkWritten(tx, eo); err != nil {
			return err
		}
		if held, err = tx.Holdings(); err != nil {
			return err
		}
		w, err = tx.NextWriteID()
		return err
	})
	if err != nil || caughtUp {
		return err
	}
	rv := eo.ResourceVersion
	eo.Status.Generation, eo.Status.WriteID = int64(gen), w.String()
	eo.Status.RetiredBlocks = AppendRetired(eo, held)
	if _, err := r.External.UpdateStatus(sctx, eo, rv); err != nil {
		return fmt.Errorf("%w: sync: %w", ErrRetry, err)
	}
	// Before ackedGen moves, so that a crash here leaves the sync unseen.
	if err := fault.Point(fault.SyncAfterCAS); err != nil {
		return err
	}
	return r.Ledger.Update(func(tx Tx) error { return advance(tx, gen) })
}

// AppendRetired returns eo's status.retiredBlocks with each Retired block
// of held added that it does not name yet and that eo's spec retires, as
// the CRD requires.
func AppendRetired(eo *v1alpha1.EndpointOwnership, held map[string]Holding) []v1alpha1.RetiredBlock {
	rs := eo.Status.RetiredBlocks
	for _, name := range slices.Sorted(maps.Keys(held)) {
		h := held[name]
		if h.State == "Retired" && !slices.ContainsFunc(rs, func(r v1alpha1.RetiredBlock) bool { return r.Name == name }) &&
			slices.ContainsFunc(eo.Spec.Blocks, func(b v1alpha1.BlockEntry) bool { return b.Name == name && (b.Retired || eo.Spec.Retired) }) {
			rs = append(rs, v1alpha1.RetiredBlock{Name: name, Clean: h.RetiredClean})
		}
	}
	return rs
}

// advance moves ackedGen up to gen and drops the changes synced with it.
func advance(tx Tx, gen uint64) error {
	local, acked, err := tx.Gens()
	if err != nil {
		return err
	}
	for g := acked + 1; g <= gen; g++ {
		if err := tx.DeleteSync(g); err != nil {
			return err
		}
	}
	return tx.SetGens(local, max(acked, gen))
}
