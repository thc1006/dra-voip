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

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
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

// addStats adds to the gate metrics what epoch's totals s have above the
// largest its relay reported: a report from a connection the relay gave up
// may come after a later one. A report after relayEnded dropped the epoch
// counts nothing.
func (n *Node) addStats(epoch ids.EpochID, s authority.Stats) {
	n.mu.Lock()
	if _, ok := n.relays[epoch]; !ok {
		n.mu.Unlock()
		return
	}
	last := n.stats[epoch]
	if n.stats == nil {
		n.stats = map[ids.EpochID]authority.Stats{}
	}
	grew := authority.Stats{
		Unknown: raise(&last.Unknown, s.Unknown),
		Writes:  raise(&last.Writes, s.Writes), WriteNs: raise(&last.WriteNs, s.WriteNs),
		Syncs: raise(&last.Syncs, s.Syncs), SyncNs: raise(&last.SyncNs, s.SyncNs),
	}
	n.stats[epoch] = last
	n.mu.Unlock()
	metrics.GateUnknown.Add(float64(grew.Unknown))
	metrics.JournalWriteSeconds.Add(grew.Writes, float64(grew.WriteNs)/1e9, grew.Syncs, float64(grew.SyncNs)/1e9)
}

// blockRTP is the RTP totals of a block's relay, the largest it reported.
type blockRTP struct {
	epoch ids.EpochID
	total authority.RTPStats
	ended int64 // boottime, 0 while the relay runs
}

// rtpKeep leaves Prometheus time to read the last report of a relay that ended.
const rtpKeep = 5 * time.Minute

// newRTP starts block's RTP totals again for the relay of epoch. Totals of
// that epoch stay, as when a start watches its relays a second time. n.mu
// is held.
func (n *Node) newRTP(block string, epoch ids.EpochID) {
	if n.rtp[block].epoch == epoch {
		return
	}
	if n.rtp == nil {
		n.rtp = map[string]blockRTP{}
	}
	n.rtp[block] = blockRTP{epoch: epoch}
	metrics.RTP.Delete(block)
}

// setRTP raises block's RTP metrics to the totals s of epoch, zeros
// included, unless that relay has ended or is no longer the block's.
func (n *Node) setRTP(block string, epoch ids.EpochID, s authority.RTPStats) {
	n.mu.Lock()
	defer n.mu.Unlock()
	r, ok := n.rtp[block]
	if !ok || r.epoch != epoch || r.ended != 0 {
		return
	}
	t := &r.total
	raise(&t.Packets, s.Packets)
	raise(&t.Lost, s.Lost)
	raise(&t.JitterMs, s.JitterMs)
	raise(&t.JitterReports, s.JitterReports)
	n.rtp[block] = r
	metrics.RTP.Set(block, t.Packets, t.Lost, t.JitterMs, t.JitterReports)
}

// dropRTP removes the RTP metrics of the blocks whose relay ended rtpKeep ago.
func (n *Node) dropRTP() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for block, r := range n.rtp {
		if r.ended != 0 && n.Boottime()-r.ended >= int64(rtpKeep) {
			delete(n.rtp, block)
			metrics.RTP.Delete(block)
		}
	}
}

// raise sets last to now if that is larger, and returns how far it rose.
func raise(last *uint64, now uint64) uint64 {
	rise := max(now, *last) - *last
	*last += rise
	return rise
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
