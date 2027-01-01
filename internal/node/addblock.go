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
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// errCollides says that a block collides with another one of its record,
// with the node's metrics listener or with the host's port sysctls.
var errCollides = errors.New("collides")

// AddBlocks makes each unretired block of n's record that state.db does
// not hold Available through the relaxation that adds a block (design
// L361, L695), in the order of spec.blocks. A block that collides with
// an earlier one not added waits for it (design L233). With
// AddressPartitions, so does a block whose ports no range in effect gives
// to the record. A block held back for either gets a BlockNotPublished
// Event, as does one that publishable refuses, Available or not added. A
// read that fails there gives an error and no Event. A block retired before
// it was added goes straight to Retired, clean, unless the record has had
// another owner, which may have had the block, or an unretired block would
// collide with it even then.
func (n *Node) AddBlocks(ctx context.Context) error {
	eo, err := n.readRecord(ctx)
	if err != nil || eo.Spec.Retired {
		return err
	}
	blocks, err := specBlocks(eo)
	if err != nil {
		return err
	}
	// After the record, never before.
	if err := n.readPartitions(ctx, eo); err != nil {
		return err
	}
	var added, idle, retired []endpoint.Block
	err = n.Ledger.update(ctx, func(tx *ledgerTx) error {
		for _, b := range unreportedRetired(eo) {
			p := endpoint.Placed{Name: endpoint.DeviceName(b), Block: b, Retired: true, Clean: new(true)}
			if slices.ContainsFunc(blocks, func(o endpoint.Block) bool {
				return len(endpoint.Collisions([]endpoint.Placed{p}, nil, endpoint.Placed{Name: endpoint.DeviceName(o), Block: o})) > 0
			}) {
				continue
			}
			_, ok, err := tx.tx.Block(n.Record, p.Name)
			if err != nil {
				return err
			}
			if !ok {
				retired = append(retired, b)
			}
		}
		for _, b := range blocks {
			rec, ok, err := tx.tx.Block(n.Record, endpoint.DeviceName(b))
			switch {
			case err != nil:
				return err
			case !ok:
				added = append(added, b)
			case rec.State == "Available":
				idle = append(idle, b)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, b := range idle {
		err := n.publishable(b)
		if keptOut(err) {
			n.reportNotPublished(ctx, endpoint.DeviceName(b), err)
			continue
		}
		errs = append(errs, err)
	}
	var held []endpoint.Placed
	for _, b := range retired {
		if err := n.relaxNew(ctx, b, true); err != nil {
			errs = append(errs, fmt.Errorf("retire block %s, not added before: %w", endpoint.DeviceName(b), err))
		}
	}
	for _, b := range added {
		p := endpoint.Placed{Name: endpoint.DeviceName(b), Block: b}
		if cs := endpoint.Collisions(held, nil, p); len(cs) > 0 {
			err = fmt.Errorf("block %s waits, as it %w: %v", p.Name, errCollides, cs)
		} else if err = n.publishable(b); err == nil {
			err = n.addBlock(ctx, b)
		}
		if keptOut(err) {
			n.reportNotPublished(ctx, p.Name, err)
		}
		if err != nil {
			held = append(held, p)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// keptOut reports whether err keeps its block unpublished. A read that
// failed does not: an Available block is Frozen then.
func keptOut(err error) bool { return errors.Is(err, errCollides) || errors.Is(err, errNoRange) }

// publishable fails with errCollides when n's metrics listener takes a port
// of b, or a port sysctl of the host keeps one from the relays, and else as
// inRange does.
func (n *Node) publishable(b endpoint.Block) error {
	name := endpoint.DeviceName(b)
	if cs := endpoint.Collisions(nil, n.Metrics, endpoint.Placed{Name: name, Block: b}); len(cs) > 0 {
		return fmt.Errorf("block %s %w: %v", name, errCollides, cs)
	}
	limits, err := n.PortLimits()
	if err != nil {
		return fmt.Errorf("block %s: port sysctls: %w", name, err)
	}
	if cs := endpoint.PortCollisions(name, b, limits); len(cs) > 0 {
		return fmt.Errorf("block %s %w: %v", name, errCollides, cs)
	}
	return n.inRange(b)
}

// readRecord reads n's record.
func (n *Node) readRecord(ctx context.Context) (*v1alpha1.EndpointOwnership, error) {
	gctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	eo, _, err := n.Reconcile.External.Get(gctx, n.Record)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("%w: read record %s: %w", reconcile.ErrRetry, n.Record, err)
	}
	return eo, nil
}

// unreportedRetired are the blocks that eo, with its first owner still,
// retires one by one and its status does not list. One that does not parse is
// left out.
func unreportedRetired(eo *v1alpha1.EndpointOwnership) []endpoint.Block {
	var out []endpoint.Block
	if len(eo.Spec.Owners) != 1 {
		return nil
	}
	for _, e := range eo.Spec.Blocks {
		b, err := endpoint.ParseBlockEntry(eo.Spec, e)
		if e.Retired && err == nil && !slices.ContainsFunc(eo.Status.RetiredBlocks, func(r v1alpha1.RetiredBlock) bool { return r.Name == e.Name }) {
			out = append(out, b)
		}
	}
	return out
}

// addBlock is the relaxation that adds block b, once b collides with no
// block of state.db.
func (n *Node) addBlock(ctx context.Context, b endpoint.Block) error {
	if err := n.Ledger.update(ctx, func(tx *ledgerTx) error { return n.fits(tx.tx, b) }); err != nil {
		return err
	}
	return n.relaxNew(ctx, b, false)
}

// relaxNew stores block b, which state.db does not hold, Available, or
// Retired clean if retired, through a relaxation, once a complete scan
// finds no socket on b's ports. Its CAS goes out only while the record,
// read again under the external lock, lists b so. A block that an earlier
// round did not get to store Quarantined is stored so instead.
func (n *Node) relaxNew(ctx context.Context, b endpoint.Block, retired bool) error {
	name, as := endpoint.DeviceName(b), "unretired"
	if retired {
		as = "retired"
	}
	n.mu.Lock()
	unstored := n.unstored[name]
	n.mu.Unlock()
	if unstored != "" {
		return n.storeQuarantined(ctx, b, unstored)
	}
	if err := n.noSockets(ctx, b); err != nil {
		return err
	}
	in, err := n.Reconcile.Relax(ctx, reconcile.AddBlock, reconcile.Body{Block: name, ToState: "Available"}, func(base *v1alpha1.EndpointOwnership) error {
		i := slices.IndexFunc(base.Spec.Blocks, func(e v1alpha1.BlockEntry) bool { return e.Name == name })
		if i < 0 || retires(base, name) != retired {
			return fmt.Errorf("record %s no longer lists block %s %s", n.Record, name, as)
		}
		return nil
	})
	if u, ok := errors.AsType[*reconcile.UnstoredQuarantine](err); ok {
		err = errors.Join(err, n.storeQuarantined(ctx, b, u.Reason))
	}
	if err != nil {
		return err
	}
	rec := n.available(b)
	if retired {
		rec = n.retired(b, true)
	}
	return n.commitAdd(ctx, in, rec)
}

// storeQuarantined stores block b, which its relaxation did not add,
// Quarantined for reason, from the Available it was to become, with its
// BlockQuarantine (design L484). A SIGTERM now still stores it, as a
// later witness could relax it. After a failed commit the next round does.
func (n *Node) storeQuarantined(ctx context.Context, b endpoint.Block, reason string) error {
	name := endpoint.DeviceName(b)
	var event ids.EventID
	err := n.Ledger.update(context.WithoutCancel(ctx), func(tx *ledgerTx) error {
		if _, ok, err := tx.tx.Block(n.Record, name); err != nil || ok {
			return err
		}
		rec := n.available(b)
		rec.State = "Quarantined"
		if err := tx.tx.AddBlock(n.Record, rec); err != nil {
			return err
		}
		var err error
		event, err = n.addQuarantine(tx, state.Event{Block: name, Reason: reason, BlockState: "Available"}, "")
		return err
	})
	if err != nil {
		n.mu.Lock()
		n.keepUnstored(name, reason)
		n.mu.Unlock()
		return err
	}
	if event == (ids.EventID{}) {
		return nil
	}
	n.forgetUnstored(name)
	_ = n.Events.Record("block-state", map[string]string{"block": name, "from": "", "to": "Quarantined"})
	return n.blockQuarantine(ctx, event)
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
		return fmt.Errorf("block %s %w: %v", name, errCollides, cs)
	}
	return nil
}

// commitAdd commits relaxation in, whose CAS took effect, and stores its
// block as rec. A SIGTERM now still commits it (decision 8, T_post).
func (n *Node) commitAdd(ctx context.Context, in reconcile.Intent, rec state.BlockRecord) error {
	err := n.Ledger.update(context.WithoutCancel(ctx), func(tx *ledgerTx) error {
		if err := tx.tx.AddBlock(n.Record, rec); err != nil {
			return err
		}
		return n.Reconcile.Commit(tx, in.TxnID)
	})
	if err != nil {
		return err
	}
	_ = n.Events.Record("block-state", map[string]string{"block": in.Body.Block, "from": "", "to": rec.State})
	return nil
}

// completeAdd commits relaxation in, which adds a block and took effect,
// with the block as n's record lists it (row 5): Available, or Retired
// once the record retires it, clean while the record still shows in's CAS.
// A block the record does not list is not stored.
func (n *Node) completeAdd(ctx context.Context, in reconcile.Intent) error {
	eo, err := n.readRecord(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(eo.Spec.Blocks, func(e v1alpha1.BlockEntry) bool { return e.Name == in.Body.Block })
	if i < 0 {
		return n.Ledger.update(context.WithoutCancel(ctx), func(tx *ledgerTx) error { return n.Reconcile.Commit(tx, in.TxnID) })
	}
	b, err := endpoint.ParseBlockEntry(eo.Spec, eo.Spec.Blocks[i])
	if err != nil {
		return err
	}
	if !retires(eo, in.Body.Block) {
		return n.commitAdd(ctx, in, n.available(b))
	}
	e, err := external(eo)
	if err != nil {
		return err
	}
	var d reconcile.Decision
	if err := n.Ledger.view(func(tx *ledgerTx) (err error) { _, d, err = n.evaluate(tx, e); return err }); err != nil {
		return err
	}
	return n.commitAdd(ctx, in, n.retired(b, cmp.Or(d.Then, d.Row) == 5))
}
