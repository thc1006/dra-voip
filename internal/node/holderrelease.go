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

	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// clearable are the states clear-holder clears a holder in (design L790).
var clearable = []string{"Prepared", "Cleaning", "Cooling"}

// holdRefusal says why clear-holder must not clear uid from block, or ""
// when uid holds block in a clearable state.
func (n *Node) holdRefusal(tx *ledgerTx, block, uid string) (string, error) {
	b, ok, err := tx.tx.Block(n.Record, block)
	switch {
	case err != nil:
		return "", err
	case !ok:
		return fmt.Sprintf("block %s is not on this node", block), nil
	case b.ClaimUID != uid:
		return fmt.Sprintf("claim %s does not hold block %s", uid, block), nil
	case !slices.Contains(clearable, b.State):
		return fmt.Sprintf("block %s is %s, not Prepared, Cleaning or Cooling", block, b.State), nil
	}
	return "", nil
}

// clearHolder revokes uid and clears its hold on block in Unprepare's
// order, under uid's per-UID lock. The revocation checks the hold in the
// same transaction, so a block that moved on since is refused, with why.
func (n *Node) clearHolder(ctx context.Context, block, uid string) (string, error) {
	ctx, release, err := locks.Acquire(ctx, locks.PerUID, n.uidLock(uid), locks.PerUIDWait)
	if err != nil {
		return "", fmt.Errorf("%w: per-UID lock of %s: %w", reconcile.ErrRetry, uid, err)
	}
	defer release()
	var refusal string
	err = n.Ledger.update(ctx, func(tx *ledgerTx) (err error) {
		if refusal, err = n.holdRefusal(tx, block, uid); err != nil || refusal != "" {
			return err
		}
		return n.revokeIn(tx, uid, state.SourceClearHolder)
	})
	if err != nil {
		return "", fmt.Errorf("%w: revocation of %s: %w", reconcile.ErrRetry, uid, err)
	}
	if refusal != "" {
		return refusal, nil
	}
	return "", n.dropGrant(ctx, uid, state.SourceClearHolder)
}
