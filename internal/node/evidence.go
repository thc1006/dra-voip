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
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// evidenceRetry is how long an answer that does not hold stands before
// the node asks again (design L1138).
const evidenceRetry = 5 * time.Second

// evidenceAsk is a request for Kamailio's cleaning evidence of an epoch,
// made at CLOCK_BOOTTIME at, whether the answer to it held, and whether
// it was read into floor: the CLOCK_MONOTONIC before which the quiet
// window does not end, over the answers to this request and earlier ones.
type evidenceAsk struct {
	nonce ids.Nonce
	at    int64
	held  bool
	read  bool
	floor int64
}

// cleaningEvidence asks Kamailio's executor through re for the cleaning
// evidence of epoch, while its block is Cleaning and state.db has the
// token of its first registration, and judges the answer to the request
// (design L736 to L739). Only an answer to the request counts, and only
// with that token; one that does not hold is asked for again, and one that
// says it must not be used quarantines the block. So do Unregistered and
// Recreated, in Cleaning and in Cooling.
func (n *Node) cleaningEvidence(ctx context.Context, re *v1alpha1.RelayEpoch, epoch ids.EpochID) error {
	var e state.Epoch
	var b state.BlockRecord
	err := n.Ledger.view(func(tx *ledgerTx) (err error) {
		if e, _, err = tx.tx.Epoch(n.Record, epoch); err == nil {
			b, _, err = tx.tx.Block(n.Record, e.Block)
		}
		return err
	})
	if err != nil {
		return err
	}
	n.mu.Lock()
	cleaning := b.Epoch == epoch && b.State == "Cleaning"
	unregistered := b.Epoch == epoch && (b.State == "Cleaning" || b.State == "Cooling") && (e.RegisteredToken == state.Unregistered || e.Recreated)
	if !cleaning || e.RegisteredToken == "" || unregistered {
		delete(n.asks, epoch)
		delete(n.never, epoch)
		// The executor registers only a Registrable epoch.
		if k := re.Status.Kamailio; cleaning && re.Status.Node.Phase == "Ended" && !k.Registered && !k.Candidate {
			if n.never == nil {
				n.never = map[ids.EpochID]bool{}
			}
			n.never[epoch] = true
		}
		n.mu.Unlock()
		if unregistered {
			return n.quarantine(ctx, e.Block, b.State, "KamailioDistrusted")
		}
		return nil
	}
	ask, ok := n.asks[epoch]
	ev := re.Status.Kamailio.Evidence
	answered := ok && ev.Nonce == ask.nonce.String()
	held := ask.held
	if answered && !ask.read {
		// The time rule's wait left, R/0.9 from the receipt (design L742).
		// A wait past the Cleaning deadline gains nothing, and would overflow.
		r := min(ev.RemainingWaitMillis, CleaningDeadline.Milliseconds())
		ask.read = true
		ask.floor = max(ask.floor, n.Monotonic()+r*int64(time.Millisecond)*10/9)
	}
	if answered && !ask.held {
		ask.held = !ev.Untrusted && ev.FirstToken == e.RegisteredToken && ev.TokenStable && ev.OutOfCandidates &&
			ev.Profiles == 0 && ev.Unterminated == 0 && ev.RemainingWaitMillis == 0
	}
	if !ok || answered && !ask.held && time.Duration(n.Boottime()-ask.at) >= evidenceRetry {
		ask = evidenceAsk{at: n.Boottime(), floor: ask.floor}
		rand.Read(ask.nonce[:])
	}
	if n.asks == nil {
		n.asks = map[ids.EpochID]evidenceAsk{}
	}
	n.asks[epoch] = ask
	n.mu.Unlock()
	// Whatever its token, as the executor may not have one to give.
	if answered && ev.Untrusted {
		return n.quarantine(ctx, e.Block, "Cleaning", "KamailioDistrusted")
	}
	// The quiet window starts as close to the end of the time rule's wait
	// as the node sees it (design L742).
	if ask.held && !held && e.Confirmed {
		c, err := n.Media(ctx, e.Block)
		if err != nil {
			return fmt.Errorf("media counter of %s: %w", e.Block, err)
		}
		_, err = n.quiet(ctx, e.Block, epoch, c, ask.floor)
		return err
	}
	return nil
}

// cleared reports whether the block of ended epoch, e, needs no more
// evidence: the executor's held, or the epoch was not registered. One that
// was ready to register may have been, until its ended RelayEpoch says not.
func (n *Node) cleared(epoch ids.EpochID, e state.Epoch) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if e.RegisteredToken != "" {
		return n.asks[epoch].held
	}
	return !e.ReadyToRegister || n.never[epoch]
}

// evidence returns the request for the cleaning evidence of epoch, if any.
func (n *Node) evidence(epoch ids.EpochID) (evidenceAsk, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	ask, ok := n.asks[epoch]
	return ask, ok
}
