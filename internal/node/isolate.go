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
	"crypto/rand"
	"errors"
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// isolated is the BlockQuarantine reason of each row that isolates.
var isolated = map[int]string{9: "LocalStateUntrusted", 10: "DuplicateIdentity", 13: "LocalStateStale"}

// isolate is rows 9, 10 and 13 of the reconcile table at start (design
// L428 to L432): the local state is not to be trusted, so each block of
// blocks moves to Quarantined in state.db only, nothing synced, with a
// BlockQuarantine each. A record or block state.db does not hold is
// added, Quarantined.
func (n *Node) isolate(ctx context.Context, incarnation int64, blocks []endpoint.Block, row int) error {
	var events []ids.EventID
	var moved []state.Event
	var from []string
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		events, moved, from = nil, nil, nil
		if _, err := tx.tx.Gen(n.Record); err != nil {
			if err := tx.tx.CreateRecord(n.Record, state.Gen{Incarnation: uint64(incarnation), FirstSeq: 1, NextSeq: 1}); err != nil {
				return err
			}
		}
		for _, blk := range blocks {
			name := endpoint.DeviceName(blk)
			b, ok, err := tx.tx.Block(n.Record, name)
			before := b.State
			switch {
			case err != nil:
				return err
			case !ok:
				// Recorded as Quarantined already: state.db lost its state.
				b = n.available(blk)
				b.State, b.StateBootID, b.StateBoottime = "Quarantined", n.BootID, n.Boottime()
				err = tx.tx.AddBlock(n.Record, b)
			case b.State != "Quarantined":
				err = tx.tx.ChangeBlock(n.Record, name, func(b *state.BlockRecord) error {
					b.State, b.StateBootID, b.StateBoottime = "Quarantined", n.BootID, n.Boottime()
					return nil
				})
			default:
				continue
			}
			var event ids.EventID
			rand.Read(event[:])
			e := state.Event{Block: name, Reason: isolated[row], BlockState: b.State, Epoch: b.Epoch, ObservedAt: time.Now().UnixNano()}
			if err == nil {
				err = tx.tx.AddEvent(n.Record, event, e)
			}
			if err != nil {
				return err
			}
			events, moved, from = append(events, event), append(moved, e), append(from, before)
		}
		return nil
	})
	if err != nil {
		return err
	}
	var errs []error
	for i, e := range moved {
		_ = n.Events.Record("block-state", map[string]string{"block": e.Block, "from": from[i], "to": "Quarantined"})
		errs = append(errs, n.blockQuarantine(ctx, events[i]))
	}
	return errors.Join(errs...)
}
