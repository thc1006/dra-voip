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

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// RetireBlocks moves each Available or Quarantined block that n's record
// retires to Retired (design L698, L715), once the record's initialization
// is committed: trying that again takes localGen back, which a tightening
// must not see. A block that the record does not list gets a
// BlockNotInRecord Event.
func (n *Node) RetireBlocks(ctx context.Context) error {
	eo, err := n.readRecord(ctx)
	if err != nil {
		return err
	}
	var blocks []state.NamedBlock
	var unlisted []string
	err = n.Ledger.view(func(tx *ledgerTx) error {
		_, acked, err := tx.Gens()
		if err != nil || acked == 0 {
			return err
		}
		all, err := tx.tx.Blocks(n.Record)
		for _, b := range all {
			if !slices.ContainsFunc(eo.Spec.Blocks, func(e v1alpha1.BlockEntry) bool { return e.Name == b.Name }) {
				unlisted = append(unlisted, b.Name)
			}
			if (b.State == "Available" || b.State == "Quarantined") && retires(eo, b.Name) {
				blocks = append(blocks, b)
			}
		}
		return err
	})
	for _, name := range unlisted {
		n.kubeEvents.Send(ctx, corev1.EventTypeWarning, "BlockNotInRecord", name, fmt.Sprintf(
			"record %s does not list block %s, which this node has; see After a restore of the API server's data in docs/operations.md", n.Record, name))
	}
	for _, b := range blocks {
		err = errors.Join(err, n.retire(ctx, b.Name, b.State, b.State != "Quarantined"))
	}
	return err
}

// retire tightens block from state from to Retired, unless an open
// relaxation keeps it, as a grant whose CAS went out first does. A holder
// also keeps a cleaned block. A Quarantined one retires once its relay has
// ended and no intent is open. clean is false when calls through the block
// may not have ended.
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
			r.State, r.RetiredFrom, r.RetiredClean = "Retired", from, clean
			return nil
		})
		if err != nil {
			return "", err
		}
		return "Retired", n.Reconcile.Tighten(tx, reconcile.Change{Block: block, ToState: "Retired", Reason: "Retire"})
	})
}
