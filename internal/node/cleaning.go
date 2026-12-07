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
	"fmt"
	"maps"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// watch keeps the relay of epoch for WatchEpochs.
func (n *Node) watch(epoch ids.EpochID, id proc.Identity) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.relays == nil {
		n.relays = map[ids.EpochID]proc.Identity{}
	}
	n.relays[epoch] = id
}

// WatchEpochs retires the epoch of each relay that has ended (design
// L284 to L286).
func (n *Node) WatchEpochs(ctx context.Context) error {
	n.mu.Lock()
	relays := maps.Clone(n.relays)
	n.mu.Unlock()
	var errs []error
	for epoch, id := range relays {
		alive, err := n.Alive(id)
		if err == nil && !alive {
			err = n.relayEnded(ctx, epoch)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("relay of epoch %v: %w", epoch, err))
		}
	}
	return errors.Join(errs...)
}

// relayEnded records that the relay of epoch ended. A Starting block goes
// to Cleaning, and the claim's config directory goes once nothing holds
// the block for the claim, under the claim's per-UID lock.
func (n *Node) relayEnded(ctx context.Context, epoch ids.EpochID) error {
	var e state.Epoch
	err := n.Ledger.update(ctx, func(tx *ledgerTx) (err error) {
		e, _, err = tx.tx.Epoch(n.Record, epoch)
		return err
	})
	if err != nil {
		return err
	}
	ctx, release, err := locks.Acquire(ctx, locks.PerUID, n.uidLock(e.ClaimUID), locks.PerUIDWait)
	if err != nil {
		return err
	}
	defer release()
	held := false
	err = n.commitBlockState(ctx, e.Block, func(tx *ledgerTx, b state.BlockRecord) (string, error) {
		held = b.ClaimUID == e.ClaimUID
		err := tx.tx.ChangeEpoch(n.Record, epoch, func(e *state.Epoch) error {
			e.End = "exited"
			return nil
		})
		if err != nil || b.Epoch != epoch || b.State != "Starting" {
			return b.State, err
		}
		return "Cleaning", n.Reconcile.Tighten(tx, reconcile.Change{Block: e.Block, ToState: "Cleaning", ClaimUID: e.ClaimUID, Reason: "RelayEnded"})
	})
	if err != nil {
		return err
	}
	if !held {
		n.stopServing(e.ClaimUID)
		if err := files.RemoveConfigDir(n.Claims, e.ClaimUID); err != nil {
			return err
		}
	}
	n.mu.Lock()
	delete(n.relays, epoch)
	n.mu.Unlock()
	return nil
}
