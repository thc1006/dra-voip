//go:build linux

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
	"log/slog"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// transfer is row 7 (design L426), the first start after a transfer to
// this machine: the local record, if any, is archived, never trusted, and
// a new one of the owner's incarnation holds every owner's retired Claim
// UIDs and each block, Quarantined, which only retire takes on (design
// 7.7). Then the initialization's relaxation. writeIDs go on from the
// archived record's sequence. WatchEpochs ends the archived epochs.
func (n *Node) transfer(ctx context.Context, eo *v1alpha1.EndpointOwnership) error {
	blocks, err := n.toIsolate(eo)
	if err != nil {
		return errors.Join(err, n.killHolders(ctx, eo, blocks))
	}
	given, _ := allBlocks(eo) // toIsolate had no error
	inc := eo.Spec.Owners[len(eo.Spec.Owners)-1].Incarnation
	err = n.Ledger.update(ctx, func(tx *ledgerTx) error {
		if err := n.addOwnersRetired(tx, eo); err != nil {
			return err
		}
		g, ok, err := tx.gen()
		switch {
		case err != nil:
			return err
		case ok && g.Incarnation == uint64(inc):
			// An earlier round or start made it; its failed initializations
			// took generations that were never written.
			return tx.dropUnsynced()
		case ok:
			if err := tx.tx.ArchiveRecord(n.Record); err != nil {
				return err
			}
		}
		next := max(g.NextSeq, 1)
		if err := tx.tx.CreateRecord(n.Record, state.Gen{Incarnation: uint64(inc), FirstSeq: next, NextSeq: next}); err != nil {
			return err
		}
		// The new record also has the blocks that no entry of eo gives, for
		// this and any later isolation.
		for _, b := range blocks {
			if !slices.Contains(given, b) {
				if err := tx.tx.AddBlock(n.Record, n.fromStatus(eo, b)); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil {
		err = n.watchArchived()
	}
	if err != nil {
		n.Ledger.refused.Store(true) // the isolation below waits too
		return errors.Join(err, n.killHolders(ctx, eo, blocks))
	}
	err = n.isolate(ctx, eo, blocks, 7)
	// A holder that could not be read is only warned about (design L438):
	// every holder that could be read was killed.
	if err != nil && onlyUnread(err) {
		slog.Warn("isolated, but not every holder of the blocks' ports could be read", "record", n.Record, "row", 7, "err", err)
		err = nil
	}
	if err != nil {
		return err
	}
	in, err := n.Reconcile.Relax(ctx, reconcile.Init7, reconcile.Body{}, nil)
	if err != nil {
		return err
	}
	return n.commitInit(ctx, in.TxnID)
}

// addOwnersRetired stores each owner's retired Claim UIDs, for Prepare to
// refuse.
func (n *Node) addOwnersRetired(tx *ledgerTx, eo *v1alpha1.EndpointOwnership) error {
	for _, o := range eo.Spec.Owners {
		for _, uid := range o.RetiredClaimUIDs {
			e := state.ClaimEntry{Record: n.Record, Time: time.Now().UnixNano(), Source: state.SourceOwners}
			if _, err := tx.tx.AddClaim(state.Retired, uid, e); err != nil {
				return err
			}
		}
	}
	return nil
}

// watchArchived watches the last relay of each block in the record's
// archives, for WatchEpochs to end, after the transfer and at each start.
// Nothing changes for one that an earlier process ended so.
func (n *Node) watchArchived() error {
	err := n.Ledger.view(func(tx *ledgerTx) (err error) { n.left, err = tx.tx.ArchivedEpochs(n.Record); return err })
	for epoch, e := range n.left {
		id := proc.Identity{PID: int(e.CallerPID), StartTicks: e.CallerStart, BootID: e.BootID}
		// A relay of an earlier boot has ended.
		if e.BootID == n.BootID {
			var nserr error
			id, nserr = n.withPIDNamespace(id)
			err = errors.Join(err, nserr)
		}
		n.watch(e.Block, epoch, id)
	}
	return err
}
