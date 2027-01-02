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

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// RetireBlocks moves the Available and Quarantined blocks that n's record
// retires to Retired (design L698, L715), once the record's initialization
// is committed: trying that again takes localGen back, which a tightening
// must not see. An Available block retires clean, and only on rows 8, 12 and
// 14 of the reconcile table. On the rows that isolate, also below row 4, it
// retires not clean, as does a Cooling one, and on any other row it waits.
// On a row that isolates each block is marked Untrusted too, so that one
// still held does not retire clean later. An Untrusted one that the record
// no longer retires is Quarantined once it is Available or Cooling, held or
// not. A block that the record does not list gets a BlockNotInRecord Event.
// It is published Frozen while it is Available, as is one still to retire.
func (n *Node) RetireBlocks(ctx context.Context) error {
	noted := n.withheld.Load()
	eo, err := n.readRecord(ctx)
	if err != nil {
		return err
	}
	e, err := external(eo)
	if err != nil {
		return err
	}
	var blocks, back []state.NamedBlock
	var withheld []string
	var clean, isolates, mark, compared bool
	err = n.Ledger.view(func(tx *ledgerTx) error {
		_, acked, err := tx.Gens()
		if err != nil || acked == 0 {
			return err
		}
		_, d, err := n.evaluate(tx, e)
		if err != nil {
			return err
		}
		states := []string{"Quarantined"}
		switch row := cmp.Or(d.Then, d.Row); {
		case slices.Contains([]int{8, 12, 14}, row):
			clean = true
			states = append(states, "Available")
		case untrusted(d):
			isolates = true
			states = append(states, "Available", "Cooling")
		}
		all, err := tx.tx.Blocks(n.Record)
		withheld = notOffered(eo, all)
		for _, b := range all {
			if !retires(eo, b.Name) {
				if b.Untrusted && (b.State == "Available" || b.State == "Cooling") {
					back = append(back, b)
				}
				continue
			}
			if slices.Contains(states, b.State) {
				blocks = append(blocks, b)
			}
			mark = mark || isolates && unmarked(b)
		}
		mark = mark || isolates && len(notStored(eo, all)) > 0
		compared = err == nil
		return err
	})
	// Blocks noted since the read stay noted.
	if compared && !n.withheld.CompareAndSwap(noted, &withheld) {
		n.withhold(withheld...)
	}
	for _, name := range withheld {
		if listed(eo, name) {
			continue
		}
		n.kubeEvents.Send(ctx, corev1.EventTypeWarning, "BlockNotInRecord", name, fmt.Sprintf(
			"record %s does not list block %s, which this node has; see After a restore of the API server's data in docs/operations.md", n.Record, name))
	}
	if mark {
		err = errors.Join(err, n.Ledger.update(ctx, func(tx *ledgerTx) error { return n.markUntrusted(tx, eo) }))
	}
	for _, b := range blocks {
		err = errors.Join(err, n.retire(ctx, b.Name, b.State, clean && b.State == "Available"))
	}
	for _, b := range back {
		err = errors.Join(err, n.quarantine(ctx, b.Name, b.State, isolated[9]))
	}
	return err
}

// notOffered are the names of the stored blocks that eo does not offer.
func notOffered(eo *v1alpha1.EndpointOwnership, stored []state.NamedBlock) []string {
	var out []string
	for _, b := range stored {
		if !offers(eo, b.Name) {
			out = append(out, b.Name)
		}
	}
	return out
}

// withhold has blocks, which the record does not offer, published Frozen
// until a RetireBlocks that reads the record later finds them offered. It
// stores a new list even if the last one has them, so that a RetireBlocks
// that read the record before does not drop them.
func (n *Node) withhold(blocks ...string) {
	for len(blocks) > 0 {
		last := n.withheld.Load()
		all := slices.Clone(blocks)
		if last != nil {
			all = append(all, *last...)
		}
		slices.Sort(all)
		all = slices.Compact(all)
		if n.withheld.CompareAndSwap(last, &all) {
			return
		}
	}
}

// untrusted reports whether d has a row that isolates, also as the row the
// record of a retired address goes on to.
func untrusted(d reconcile.Decision) bool {
	return isolation(reconcile.Decision{Row: cmp.Or(d.Then, d.Row), Under4: d.Under4}) != 0
}

func unmarked(b state.NamedBlock) bool { return !b.Untrusted && b.State != "Retired" }

// markUntrusted marks each block that eo retires Untrusted. Once the
// record is initialized, one that state.db does not hold yet is stored
// Available and Untrusted, and its open relaxation is abandoned. If eo's
// status lists it, it is stored Retired instead.
func (n *Node) markUntrusted(tx *ledgerTx, eo *v1alpha1.EndpointOwnership) error {
	blocks, err := tx.tx.Blocks(n.Record)
	for _, b := range blocks {
		if unmarked(b) && retires(eo, b.Name) {
			err = errors.Join(err, tx.tx.ChangeBlock(n.Record, b.Name, func(r *state.BlockRecord) error { r.Untrusted = true; return nil }))
		}
	}
	g, _, gerr := tx.gen()
	if err = errors.Join(err, gerr); err != nil || g.AckedGen == 0 {
		return err
	}
	open, err := tx.Intents()
	for _, b := range notStored(eo, blocks) {
		for _, in := range open {
			if !in.Abandoned && in.Body.Block == endpoint.DeviceName(b) {
				err = errors.Join(err, tx.Abandon(in.TxnID))
			}
		}
		r := n.fromStatus(eo, b)
		r.Untrusted = r.State == "Available"
		err = errors.Join(err, tx.tx.AddBlock(n.Record, r))
	}
	return err
}

// fromStatus is b as a new block record: Retired if eo's status lists it,
// else Available.
func (n *Node) fromStatus(eo *v1alpha1.EndpointOwnership, b endpoint.Block) state.BlockRecord {
	name := endpoint.DeviceName(b)
	for _, r := range eo.Status.RetiredBlocks {
		if r.Name == name {
			return n.retired(b, r.Clean)
		}
	}
	return n.available(b)
}

// notStored are the blocks of eo that it retires and that are not in stored.
// One that does not parse is left out.
func notStored(eo *v1alpha1.EndpointOwnership, stored []state.NamedBlock) []endpoint.Block {
	var out []endpoint.Block
	for _, e := range eo.Spec.Blocks {
		b, err := endpoint.ParseBlockEntry(eo.Spec, e)
		if err == nil && retires(eo, e.Name) &&
			!slices.ContainsFunc(stored, func(s state.NamedBlock) bool { return s.Name == e.Name }) {
			out = append(out, b)
		}
	}
	return out
}

// retire tightens block from state from to Retired, unless an open
// relaxation keeps it, as a grant whose CAS went out first does. A holder
// also keeps a cleaned block. A Quarantined one retires once its relay has
// ended and no intent is open. clean is false when calls through the block
// may not have ended, or state.db is not trusted; an Untrusted block never
// retires clean.
func (n *Node) retire(ctx context.Context, block, from string, clean bool) error {
	return n.commitBlockState(ctx, block, func(tx *ledgerTx, b state.BlockRecord) (string, error) {
		open, err := tx.Intents()
		if err != nil {
			return "", err
		}
		kept := b.ClaimUID != ""
		if from == "Quarantined" {
			e, ok, err := tx.tx.Epoch(n.Record, b.Epoch)
			if err != nil {
				return "", err
			}
			kept = ok && e.End == ""
		}
		if b.State != from || kept || slices.ContainsFunc(open, func(in reconcile.Intent) bool {
			return !in.Abandoned && in.Body.Block == block
		}) {
			return b.State, nil
		}
		err = tx.tx.ChangeBlock(n.Record, block, func(r *state.BlockRecord) error {
			r.State, r.RetiredFrom, r.RetiredClean = "Retired", from, clean && !r.Untrusted
			return nil
		})
		if err != nil {
			return "", err
		}
		return "Retired", n.Reconcile.Tighten(tx, reconcile.Change{Block: block, ToState: "Retired", Reason: "Retire"})
	})
}
