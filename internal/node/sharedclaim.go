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
	"log/slog"
	"slices"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/state"
)

// sharable are the states a second consumer of a held claim quarantines (design L709).
var sharable = []string{"Prepared", "Starting", "Serving", "Draining", "Cleaning", "Cooling"}

// quarantineShared quarantines the block c holds once c is reserved for
// more than one consumer. The kubelet prepares a claim once per node, so
// a second Pod gets the block's devices without a Prepare (design L251).
func (n *Node) quarantineShared(ctx context.Context, c *resourceapi.ResourceClaim) error {
	if len(c.Status.ReservedFor) < 2 {
		return nil
	}
	uid := string(c.UID)
	var b state.BlockRecord
	var block string
	err := n.Ledger.view(func(tx *ledgerTx) error {
		g, ok, err := tx.tx.Claim(state.Granted, uid)
		if err != nil || !ok {
			return err
		}
		block = g.Block
		b, _, err = tx.tx.Block(n.Record, block)
		return err
	})
	if err != nil || b.ClaimUID != uid || !slices.Contains(sharable, b.State) {
		return err
	}
	slog.Warn("claim reserved for more than one consumer", "block", block, "claim", uid, "consumers", len(c.Status.ReservedFor))
	return n.quarantine(ctx, block, b.State, "SharedClaim")
}
