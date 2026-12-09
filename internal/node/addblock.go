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
	"slices"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// AddBlocks makes each unretired block of n's record that state.db does
// not hold Available through the relaxation that adds a block (design
// L361, L695), in the order of spec.blocks. A block that collides with
// an earlier one not added waits for it (design L233).
func (n *Node) AddBlocks(ctx context.Context) error {
	gctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	eo, _, err := n.Reconcile.External.Get(gctx, n.Record)
	cancel()
	if err != nil {
		return fmt.Errorf("%w: read record %s: %w", reconcile.ErrRetry, n.Record, err)
	}
	blocks, err := specBlocks(eo)
	if err != nil {
		return err
	}
	var added []endpoint.Block
	err = n.Ledger.update(ctx, func(tx *ledgerTx) error {
		for _, b := range blocks {
			_, ok, err := tx.tx.Block(n.Record, endpoint.DeviceName(b))
			if err != nil {
				return err
			}
			if !ok {
				added = append(added, b)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	var held []endpoint.Placed
	var errs []error
	for _, b := range added {
		p := endpoint.Placed{Name: endpoint.DeviceName(b), Block: b}
		if cs := endpoint.Collisions(held, nil, p); len(cs) > 0 {
			err = fmt.Errorf("block %s waits: %v", p.Name, cs)
		} else {
			err = n.addBlock(ctx, b)
		}
		if err != nil {
			held = append(held, p)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// addBlock is the relaxation that adds block b, once b collides with no
// block of state.db and a complete scan finds no socket on its ports.
// Its CAS goes out only while the record, read again under the external
// lock, lists b unretired.
func (n *Node) addBlock(ctx context.Context, b endpoint.Block) error {
	name := endpoint.DeviceName(b)
	if err := n.Ledger.update(ctx, func(tx *ledgerTx) error { return n.fits(tx.tx, b) }); err != nil {
		return err
	}
	if err := n.noSockets(ctx, b); err != nil {
		return err
	}
	in, err := n.Reconcile.Relax(ctx, reconcile.AddBlock, reconcile.Body{Block: name, ToState: "Available"}, func(base *v1alpha1.EndpointOwnership) error {
		i := slices.IndexFunc(base.Spec.Blocks, func(e v1alpha1.BlockEntry) bool { return e.Name == name })
		if i < 0 || base.Spec.Blocks[i].Retired {
			return fmt.Errorf("record %s no longer lists block %s unretired", n.Record, name)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return n.commitAdd(ctx, in, b)
}

// fits fails when block b collides with a block of n's record in
// state.db, retired or not (design L233): only a clean retirement frees
// ports, and never a gateIngress.
func (n *Node) fits(tx *state.LocalTx, b endpoint.Block) error {
	all, err := tx.Blocks(n.Record)
	if err != nil {
		return err
	}
	var placed []endpoint.Placed
	for _, r := range all {
		blk, err := n.blockOf(tx, r.Name)
		if err != nil {
			return err
		}
		placed = append(placed, endpoint.Placed{Name: r.Name, Block: blk, Retired: r.State == "Retired", Clean: &r.RetiredClean})
	}
	name := endpoint.DeviceName(b)
	if cs := endpoint.Collisions(placed, nil, endpoint.Placed{Name: name, Block: b}); len(cs) > 0 {
		return fmt.Errorf("block %s collides: %v", name, cs)
	}
	return nil
}

// commitAdd commits relaxation in, whose CAS took effect: block b is
// stored Available. A SIGTERM now still commits it (decision 8, T_post).
func (n *Node) commitAdd(ctx context.Context, in reconcile.Intent, b endpoint.Block) error {
	err := n.Ledger.update(context.WithoutCancel(ctx), func(tx *ledgerTx) error {
		if err := tx.tx.AddBlock(n.Record, n.available(b)); err != nil {
			return err
		}
		return n.Reconcile.Commit(tx, in.TxnID)
	})
	if err != nil {
		return err
	}
	_ = n.Events.Record("block-state", map[string]string{"block": in.Body.Block, "from": "", "to": "Available"})
	return nil
}
