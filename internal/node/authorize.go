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

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

// claimSocket answers the requests on the socket of claim uid.
type claimSocket struct {
	n   *Node
	uid string
}

func (s claimSocket) AuthorizeStart(ctx context.Context, c authority.Caller) authority.Reply {
	r := s.n.authorize(ctx, s.uid, c)
	_ = s.n.Events.Record("authorize-result", map[string]string{"claim": s.uid, "result": r.Result, "epoch": r.Epoch, "detail": r.Detail})
	return r
}

func (s claimSocket) ConfirmStart(context.Context, authority.Caller, string) authority.Reply {
	return authority.Reply{Result: authority.Unavailable, Detail: "ConfirmStart is not served yet"}
}

func (s claimSocket) RetireEpoch(context.Context, authority.Caller, string) authority.Reply {
	return authority.Reply{Result: authority.Unavailable, Detail: "RetireEpoch is not served yet"}
}

// authorize is AuthorizeStart for claim uid (design L264 to L272): the
// caller is the relay of the Pod that holds the block, uid was never
// authorized or unprepared, and the block is Prepared. A relaxation then
// moves the block to Starting under a new epoch.
func (n *Node) authorize(ctx context.Context, uid string, c authority.Caller) authority.Reply {
	var b state.BlockRecord
	var block string
	var revoked, authorized bool
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		g, ok, err := tx.tx.Claim(state.Granted, uid)
		if err != nil || !ok {
			return err
		}
		block = g.Block
		if b, _, err = tx.tx.Block(n.Record, block); err != nil {
			return err
		}
		if _, revoked, err = tx.tx.Claim(state.Revoked, uid); err != nil || b.Epoch == (ids.EpochID{}) {
			return err
		}
		e, ok, err := tx.tx.Epoch(n.Record, b.Epoch)
		authorized = ok && e.ClaimUID == uid
		return err
	})
	if err != nil {
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	held := b.ClaimUID == uid
	var id proc.Identity
	if held {
		// Only a holder names the Pod whose relay may call.
		if id, err = n.Caller(c.Pidfd, c.PID, b.PodUID); err != nil {
			return authority.Reply{Result: authority.CallerRejected, Detail: err.Error()}
		}
	}
	switch {
	case authorized:
		return authority.Reply{Result: authority.AlreadyAuthorized}
	case revoked:
		return authority.Reply{Result: authority.Revoked}
	case !held || b.State != "Prepared":
		return authority.Reply{Result: authority.NotPrepared, Detail: "block " + block + " is " + b.State}
	}
	var epoch ids.EpochID
	rand.Read(epoch[:])
	body := reconcile.Body{Block: block, ToState: "Starting", ClaimUID: uid, PodUID: b.PodUID, Epoch: epoch,
		CallerPID: uint32(id.PID), CallerStart: id.StartTicks, CallerBootID: id.BootID}
	in, err := n.Reconcile.Relax(ctx, reconcile.AuthorizeStart, body, reconcile.GrantFiles{})
	if err == nil {
		err = n.commitAuthorize(ctx, in)
	}
	if err != nil {
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	return authority.Reply{Result: authority.OK, Epoch: epoch.String()}
}

// commitAuthorize commits authorization intent in, whose CAS took effect:
// the block is Starting under the intent's epoch, kept for good. A
// tightening of the block abandoned the intent meanwhile, so Commit fails.
func (n *Node) commitAuthorize(ctx context.Context, in reconcile.Intent) error {
	b := in.Body
	return n.commitBlockState(ctx, b.Block, func(tx *ledgerTx, _ state.BlockRecord) (string, error) {
		e := state.Epoch{Block: b.Block, ClaimUID: b.ClaimUID, CallerPID: b.CallerPID, CallerStart: b.CallerStart, BootID: b.CallerBootID}
		if err := tx.tx.AddEpoch(n.Record, b.Epoch, e); err != nil {
			return "", err
		}
		err := tx.tx.ChangeBlock(n.Record, b.Block, func(r *state.BlockRecord) error {
			r.Epoch = b.Epoch
			return nil
		})
		if err != nil {
			return "", err
		}
		return "Starting", n.Reconcile.Commit(tx, in.TxnID)
	})
}
