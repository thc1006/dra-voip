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
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// reconcileRound runs the reconcile table for n's record in a periodic
// round (design L444), without the start's comparison with /run (design
// L407). It acts only on rows no relaxation in flight leads to, so that
// it never races one: row 7 initializes the record after a transfer, row
// 5 completes an initialization, which only a round or the start runs,
// and rows 3, 9, 10 and 13 isolate the record's blocks as at start. A
// frozen record has its Available blocks published Frozen; a record the
// API server does not have is row 1.
func (n *Node) reconcileRound(ctx context.Context) error {
	gctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	eo, _, err := n.Reconcile.External.Get(gctx, n.Record)
	cancel()
	gone := apierrors.IsNotFound(err)
	if err != nil && !gone {
		return fmt.Errorf("%w: read record %s: %w", reconcile.ErrRetry, n.Record, err)
	}
	var e reconcile.External
	if !gone {
		if e, err = external(eo); err != nil {
			return err
		}
	}
	var l reconcile.Local
	var d reconcile.Decision
	err = n.Ledger.view(func(tx *ledgerTx) error {
		// The scan matters only without a local record.
		if l, err = n.local(tx, reconcile.ScanUnknown, e.WriteID); err != nil {
			return err
		}
		d = reconcile.Evaluate(l, e)
		return nil
	})
	if err != nil {
		return err
	}
	n.frozen.Store(frozen(d))
	n.notMine.Store(d.Row == 3)
	switch {
	case d.Row == 2:
		n.reportOwner(ctx, l, endpoint.ReenrollReport)
	case gone && l.HasRecord:
		n.reportOwner(ctx, l, endpoint.EnrollReport)
	}
	if gone {
		return nil
	}
	blocks, err := specBlocks(eo)
	if err != nil {
		return err
	}
	inits := slices.DeleteFunc(l.OpenIntents, func(in reconcile.Intent) bool { return !in.Init || in.Abandoned })
	switch {
	case d.Row == 5 && d.KeepInit:
		i := slices.IndexFunc(inits, func(in reconcile.Intent) bool { return in.TxnID == e.TxnID })
		return n.complete(ctx, inits[i])
	case d.Row == 7 && len(inits) > 0:
		// An earlier round's initialization did not take effect, or not yet.
		_, err := n.settleLeft(ctx, inits)
		return err
	case d.Row == 7:
		return n.transfer(ctx, eo, blocks)
	case isolation(d) != 0:
		return n.isolateRow(ctx, eo, blocks, d)
	}
	return nil
}

// frozen reports whether d freezes the record: rows 1, 2, 4 and 14
// (design L416, L417, L419, L429).
func frozen(d reconcile.Decision) bool {
	return slices.Contains([]int{1, 2, 4, 14}, d.Row)
}
