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
	"errors"
	"time"

	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// countBlocks sets metrics.Blocks and metrics.QuarantinedBlocks to the
// blocks of n's record in state.db. An event written before events had
// reasons counts as Unknown.
func (n *Node) countBlocks() error {
	states := map[string]float64{}
	reasons := map[string]float64{}
	err := state.View(n.Ledger.DB, func(tx *state.LocalTx) error {
		blocks, err := tx.Blocks(n.Record)
		if err != nil {
			return err
		}
		events, err := tx.Events(n.Record)
		if err != nil {
			return err
		}
		last := map[string]state.Event{}
		for _, id := range events {
			e, _, err := tx.Event(n.Record, id)
			if err != nil {
				return err
			}
			if e.ObservedAt >= last[e.Block].ObservedAt {
				last[e.Block] = e
			}
		}
		for _, b := range blocks {
			states[b.State]++
			if b.State == "Quarantined" {
				reasons[cmp.Or(last[b.Name].Reason, "Unknown")]++
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, s := range state.BlockStates {
		metrics.Blocks.WithLabelValues(s).Set(states[s])
	}
	metrics.QuarantinedBlocks.Reset()
	for r, c := range reasons {
		metrics.QuarantinedBlocks.WithLabelValues(r).Set(c)
	}
	return nil
}

// observeStateTime observes the time b was in its state before it moved
// to next, if b entered that state in this boot.
func (n *Node) observeStateTime(b state.BlockRecord, next string) {
	if b.StateBootID == n.BootID {
		metrics.BlockStateSeconds.WithLabelValues(b.State, next).Observe(time.Duration(n.Boottime() - b.StateBoottime).Seconds())
	}
}

// observePrepare observes the time since start of a Prepare of one claim
// that returned err.
func observePrepare(start time.Time, err error) {
	result := "ok"
	switch {
	case errors.Is(err, reconcile.ErrRetry):
		result = "retry"
	case err != nil:
		result = "error"
	}
	metrics.PrepareSeconds.WithLabelValues(result).Observe(time.Since(start).Seconds())
}
