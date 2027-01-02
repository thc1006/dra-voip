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
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Pushes returns what is due to the relay of the claim's epoch as it
// connects, and records that it did.
func (s claimSocket) Pushes(c authority.Caller) []authority.Push {
	var epochs []ids.EpochID
	err := s.n.Ledger.view(func(tx *ledgerTx) (err error) {
		epochs, err = tx.tx.ClaimEpochs(s.n.Record, s.uid)
		return err
	})
	if err != nil || len(epochs) == 0 {
		return nil
	}
	e, ps, err := s.n.pushes(epochs[0])
	if err != nil || s.n.sameCaller(c, e).Result != authority.OK {
		return nil
	}
	_ = s.n.Events.Record("relay-connected", map[string]string{"claim": s.uid, "epoch": epochs[0].String()})
	return ps
}

// push sends the relay of epoch what is due to it now.
func (n *Node) push(epoch ids.EpochID) {
	e, ps, err := n.pushes(epoch)
	if err != nil {
		slog.Warn("no push to the relay", "epoch", epoch.String(), "err", err)
		return
	}
	n.mu.Lock()
	s := n.servers[e.ClaimUID]
	n.mu.Unlock()
	if s == nil {
		return
	}
	for _, p := range ps {
		s.Push(int(e.CallerPID), p)
	}
}

// pushes returns epoch and what is due to its relay (design L293): a
// DrainRequest while its RelayEpoch asks for a drain and its block is
// Starting or Serving under it, and Registered once Kamailio's token is
// recorded. A relay of v 1 takes no push.
func (n *Node) pushes(epoch ids.EpochID) (state.Epoch, []authority.Push, error) {
	var e state.Epoch
	var b state.BlockRecord
	err := n.Ledger.view(func(tx *ledgerTx) error {
		var ok bool
		var err error
		if e, ok, err = tx.tx.Epoch(n.Record, epoch); err != nil || !ok {
			return err
		}
		b, _, err = tx.tx.Block(n.Record, e.Block)
		return err
	})
	if err != nil || e.Proto < 2 {
		return e, nil, err
	}
	n.mu.Lock()
	d := n.drains[epoch]
	n.mu.Unlock()
	var ps []authority.Push
	if d.Requested && b.Epoch == epoch && (b.State == "Starting" || b.State == "Serving") {
		ps = append(ps, authority.Push{V: 2, Push: authority.PushDrainRequest, Epoch: epoch.String(), DeadlineMs: n.deadlineMs(d)})
	}
	if e.RegisteredToken != "" && e.RegisteredToken != state.Unregistered {
		ps = append(ps, authority.Push{V: 2, Push: authority.PushRegistered, Epoch: epoch.String()})
	}
	return e, ps, nil
}

// deadlineMs is what is left of d's deadline, 0 once passed; a drain
// without one has the most a push holds.
func (n *Node) deadlineMs(d v1alpha1.Drain) int64 {
	t, err := time.Parse(time.RFC3339, d.Deadline)
	if err != nil {
		return authority.MaxDeadlineMs
	}
	return max(t.Sub(n.Reconcile.Clock.Now()).Milliseconds(), 0)
}

// drainAsked keeps the drain that the RelayEpoch of epoch asks for, and
// pushes it to the relay when it changed. An ended epoch keeps none.
func (n *Node) drainAsked(epoch ids.EpochID, d v1alpha1.Drain) error {
	var e state.Epoch
	err := n.Ledger.view(func(tx *ledgerTx) (err error) {
		e, _, err = tx.tx.Epoch(n.Record, epoch)
		return err
	})
	if err != nil {
		return err
	}
	n.mu.Lock()
	changed := e.End == "" && n.drains[epoch] != d
	switch {
	case e.End != "":
		delete(n.drains, epoch)
	case changed && n.drains == nil:
		n.drains = map[ids.EpochID]v1alpha1.Drain{epoch: d}
	case changed:
		n.drains[epoch] = d
	}
	n.mu.Unlock()
	if changed {
		n.push(epoch)
	}
	return nil
}

// registered records Kamailio's token at the first registration of epoch
// that k reports, before the relay gets Registered (design L505), or that
// its set was a candidate without one, also if it was registered since. An
// epoch that was never ready to register was no candidate, whatever k says. A
// registration first read while the block is Cooling has no cleaning
// evidence, so it is recorded as Unregistered.
func (n *Node) registered(ctx context.Context, epoch ids.EpochID, k v1alpha1.RelayKamailioStatus) error {
	if !k.Candidate && (!k.Registered || k.Token == "") {
		return nil
	}
	var e state.Epoch
	err := n.Ledger.view(func(tx *ledgerTx) (err error) {
		e, _, err = tx.tx.Epoch(n.Record, epoch)
		return err
	})
	if err != nil || e.RegisteredToken != "" {
		return err
	}
	token := k.Token
	if k.Candidate && e.ReadyToRegister {
		token = state.Unregistered
	} else if !k.Registered || token == "" {
		return nil
	}
	err = n.Ledger.update(ctx, func(tx *ledgerTx) error {
		b, _, err := tx.tx.Block(n.Record, e.Block)
		if err != nil {
			return err
		}
		if b.State == "Cooling" {
			token = state.Unregistered
		}
		return tx.tx.ChangeEpoch(n.Record, epoch, func(e *state.Epoch) error {
			e.RegisteredToken = token
			return nil
		})
	})
	if err != nil {
		return err
	}
	n.push(epoch)
	return nil
}
