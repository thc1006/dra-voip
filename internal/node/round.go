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
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// reconcileRound runs the reconcile table for n's record in a periodic
// round (design L444), without the start's comparison with /run (design
// L407). It acts only on rows no relaxation in flight leads to, so that
// it never races one: row 7 initializes the record after a transfer, row
// 5, also below row 4, completes an initialization, which only a round or
// the start runs, rows 3, 9, 10 and 13 isolate the record's blocks as at
// start, and row 2 adds a conflict. A frozen record has its Available
// blocks published Frozen; a record the API server does not have is row 1,
// as is that of a retired address, on which only row 5 acts.
func (n *Node) reconcileRound(ctx context.Context) error {
	// An isolation that was refused is tried again below if still due.
	refused := n.Ledger.refused.Swap(false)
	eo, e, l, d, err := n.judge(ctx)
	if err != nil {
		if refused {
			n.Ledger.refused.Store(true)
		}
		return err
	}
	gone := eo == nil
	switch {
	case d.Row == 2:
		return n.refuseOlder(ctx, eo, l)
	case gone && l.HasRecord:
		n.reportOwner(ctx, l, endpoint.EnrollReport)
	}
	if gone {
		return nil
	}
	inits := slices.DeleteFunc(l.OpenIntents, func(in reconcile.Intent) bool { return !in.Init || in.Abandoned })
	switch {
	case d.KeepInit:
		i := slices.IndexFunc(inits, func(in reconcile.Intent) bool { return in.TxnID == e.TxnID })
		return n.complete(ctx, inits[i])
	case d.Row == 7 && len(inits) > 0:
		// An earlier round's initialization did not take effect, or not yet.
		_, err := n.settleLeft(ctx, inits)
		return err
	case d.Row == 7:
		return n.transfer(ctx, eo)
	case isolation(d) != 0:
		return n.isolateRow(ctx, eo, d)
	}
	return nil
}

// judge reads n's record and runs the reconcile table on it and
// state.db, and keeps whether the record is another machine's for the
// publication. A record the API server does not have is nil. Available
// blocks are published Frozen unless the table ran and neither freezes
// the record nor isolates its blocks, and one that the record does not
// offer is noted for it.
func (n *Node) judge(ctx context.Context) (eo *v1alpha1.EndpointOwnership, e reconcile.External, l reconcile.Local, d reconcile.Decision, err error) {
	n.mu.Lock()
	freezes := n.freezes
	n.mu.Unlock()
	defer func() {
		if err != nil || frozen(d) || isolation(d) != 0 {
			n.freeze()
		} else {
			n.unfreeze(freezes)
		}
	}()
	gctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	eo, _, err = n.Reconcile.External.Get(gctx, n.Record)
	cancel()
	gone := apierrors.IsNotFound(err)
	if err != nil && !gone {
		return nil, e, l, d, fmt.Errorf("%w: read record %s: %w", reconcile.ErrRetry, n.Record, err)
	}
	if gone {
		eo = nil
	} else if e, err = external(eo); err != nil {
		return nil, e, l, d, err
	}
	err = n.Ledger.view(func(tx *ledgerTx) (err error) {
		if l, d, err = n.evaluate(tx, e); err != nil || gone {
			return err
		}
		blocks, err := tx.tx.Blocks(n.Record)
		// A Retired block is not published, and a note of it at each
		// check could keep RetireBlocks from dropping the others.
		blocks = slices.DeleteFunc(blocks, func(b state.NamedBlock) bool { return b.State == "Retired" })
		n.withhold(notOffered(eo, blocks)...)
		return err
	})
	if err != nil {
		return nil, e, l, d, err
	}
	n.notMine.Store(d.Row == 3)
	return eo, e, l, d, nil
}

// freeze has Available blocks published Frozen until a judge that starts
// later finds the record settled.
func (n *Node) freeze() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.freezes++
	n.frozen.Store(true)
}

// unfreeze ends the freeze, unless freeze ran since it had run freezes
// times.
func (n *Node) unfreeze(freezes int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.freezes == freezes {
		n.frozen.Store(false)
	}
}

// evaluate runs the reconcile table on state.db in tx and record e.
func (n *Node) evaluate(tx *ledgerTx, e reconcile.External) (l reconcile.Local, d reconcile.Decision, err error) {
	// The scan matters only without a local record.
	if l, err = n.local(tx, reconcile.ScanUnknown, e.WriteID); err != nil {
		return l, d, err
	}
	return l, reconcile.Evaluate(l, e), nil
}

// isolateStale isolates the record's blocks on rows 3, 9, 10 and 13, as
// a round does, and reports whether it did. Row 7's transfer is left to
// the round, and until then it is an error to retry.
func (n *Node) isolateStale(ctx context.Context) (bool, error) {
	eo, _, _, d, err := n.judge(ctx)
	if err != nil {
		return false, err
	}
	if eo == nil {
		return false, fmt.Errorf("%w: record %s not found", reconcile.ErrRetry, n.Record)
	}
	switch isolation(d) {
	case 0:
		return false, nil
	case 7:
		return false, fmt.Errorf("%w: record %s: not initialized after its transfer", reconcile.ErrRetry, n.Record)
	}
	return true, n.isolateRow(ctx, eo, d)
}

// frozen reports whether d freezes the record: rows 1, 2 and 4, and 8 and
// 14 until their write-back (design L416, L417, L419, L423, L429).
func frozen(d reconcile.Decision) bool {
	return d.Row == 1 || slices.Contains([]int{2, 4, 8, 14}, cmp.Or(d.Then, d.Row))
}
