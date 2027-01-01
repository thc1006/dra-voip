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
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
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
	inc := eo.Spec.Owners[len(eo.Spec.Owners)-1].Incarnation
	left := map[ids.EpochID]state.Epoch{}
	err = n.Ledger.update(ctx, func(tx *ledgerTx) error {
		g, ok, err := tx.gen()
		switch {
		case err != nil:
			return err
		case ok && g.Incarnation == uint64(inc):
			// An earlier start made it; its failed initializations took
			// generations that were never written.
			return tx.dropUnsynced()
		case ok:
			old, err := tx.tx.Blocks(n.Record)
			if err != nil {
				return err
			}
			for _, b := range old {
				if e, ok, err := tx.tx.Epoch(n.Record, b.Epoch); err != nil {
					return err
				} else if ok {
					left[b.Epoch] = e
				}
			}
			if err := tx.tx.ArchiveRecord(n.Record); err != nil {
				return err
			}
		}
		next := max(g.NextSeq, 1)
		if err := tx.tx.CreateRecord(n.Record, state.Gen{Incarnation: uint64(inc), FirstSeq: next, NextSeq: next}); err != nil {
			return err
		}
		// The new record also has the blocks that eo does not list, for this
		// and any later isolation.
		for _, b := range blocks {
			if !listed(eo, endpoint.DeviceName(b)) {
				if err := tx.tx.AddBlock(n.Record, n.available(b)); err != nil {
					return err
				}
			}
		}
		for _, o := range eo.Spec.Owners {
			for _, uid := range o.RetiredClaimUIDs {
				e := state.ClaimEntry{Record: n.Record, Time: time.Now().UnixNano(), Source: state.SourceOwners}
				if _, err := tx.tx.AddClaim(state.Retired, uid, e); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return errors.Join(err, n.killHolders(ctx, eo, blocks))
	}
	if n.left == nil {
		n.left = map[ids.EpochID]state.Epoch{}
	}
	for epoch, e := range left {
		n.left[epoch] = e
		n.watch(e.Block, epoch, proc.Identity{PID: int(e.CallerPID), StartTicks: e.CallerStart, BootID: e.BootID})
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
