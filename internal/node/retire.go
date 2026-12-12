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
	"slices"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// RetireBlocks moves each Available block that n's record retires to
// Retired (design L698).
func (n *Node) RetireBlocks(ctx context.Context) error {
	eo, err := n.readRecord(ctx)
	if err != nil {
		return err
	}
	var names []string
	err = n.Ledger.view(func(tx *ledgerTx) error {
		all, err := tx.tx.Blocks(n.Record)
		for _, b := range all {
			if b.State == "Available" && retires(eo, b.Name) {
				names = append(names, b.Name)
			}
		}
		return err
	})
	for _, name := range names {
		err = errors.Join(err, n.retire(ctx, name, "Available"))
	}
	return err
}

// retire tightens block from state from to Retired, clean, unless it has
// a holder or an open relaxation: a grant whose CAS went out first keeps
// the block.
func (n *Node) retire(ctx context.Context, block, from string) error {
	return n.commitBlockState(ctx, block, func(tx *ledgerTx, b state.BlockRecord) (string, error) {
		open, err := tx.Intents()
		if err != nil {
			return "", err
		}
		if b.State != from || b.ClaimUID != "" || slices.ContainsFunc(open, func(in reconcile.Intent) bool {
			return !in.Abandoned && in.Body.Block == block
		}) {
			return b.State, nil
		}
		err = tx.tx.ChangeBlock(n.Record, block, func(r *state.BlockRecord) error {
			r.State, r.RetiredFrom, r.RetiredClean = "Retired", from, true
			return nil
		})
		if err != nil {
			return "", err
		}
		return "Retired", n.Reconcile.Tighten(tx, reconcile.Change{Block: block, ToState: "Retired", Reason: "Retire"})
	})
}
