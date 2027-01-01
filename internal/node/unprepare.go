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
	"log/slog"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/dynamic-resource-allocation/kubeletplugin"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// UnprepareResourceClaims releases each claim on its own: a claim that
// fails has the error in its result, and kubelet calls again.
func (n *Node) UnprepareResourceClaims(ctx context.Context, claims []kubeletplugin.NamespacedObject) (map[types.UID]error, error) {
	uids := make([]types.UID, len(claims))
	for i, c := range claims {
		uids[i] = c.UID
	}
	_ = n.Events.Record("unprepare", map[string]any{"claims": uids})
	out := make(map[types.UID]error, len(claims))
	for _, c := range claims {
		err := n.unprepare(ctx, string(c.UID))
		n.taint(ctx)
		result := map[string]any{"claim": c.UID}
		if err != nil {
			result["error"] = err.Error()
		}
		_ = n.Events.Record("unprepare-result", result)
		out[c.UID] = err
	}
	return out, nil
}

// unprepare releases uid (design L298 to L303), only in state.db and the
// node's own files, under uid's per-UID lock. The revocation comes first
// and stays when a later step fails, so the claim keeps its block until
// kubelet calls again.
func (n *Node) unprepare(ctx context.Context, uid string) error {
	if files.ValidUID(uid) != nil {
		// Never granted, so no files; no path is made from it.
		return n.revoke(ctx, uid)
	}
	ctx, release, err := locks.Acquire(ctx, locks.PerUID, n.uidLock(uid), locks.PerUIDWait)
	if err != nil {
		return fmt.Errorf("%w: per-UID lock of %s: %w", reconcile.ErrRetry, uid, err)
	}
	defer release()
	if err := n.revoke(ctx, uid); err != nil {
		return err
	}
	return n.dropGrant(ctx, uid, state.SourceUnprepare)
}

// dropGrant removes the files of uid, which source revoked, and clears
// its hold, under uid's per-UID lock.
func (n *Node) dropGrant(ctx context.Context, uid, source string) error {
	if err := fault.Point(fault.UnprepareAfterRevoke); err != nil {
		return err
	}
	if err := files.RemoveFile(n.CDI, files.CDIFileName(uid)); err != nil {
		return fmt.Errorf("%w: %w", reconcile.ErrRetry, err)
	}
	if err := fault.Point(fault.UnprepareAfterCDIDelete); err != nil {
		return err
	}
	block, relay, err := n.relayAlive(uid)
	if err != nil {
		return err
	}
	// A relay that was authorized and has not ended keeps its socket and
	// may still report; its config directory goes once it ends.
	if !relay {
		n.stopServing(uid)
		if err := files.RemoveConfigDir(n.Claims, uid); err != nil {
			return fmt.Errorf("%w: %w", reconcile.ErrRetry, err)
		}
	}
	if err := fault.Point(fault.UnprepareAfterConfigDelete); err != nil {
		return err
	}
	if block == "" {
		return nil
	}
	return n.release(ctx, uid, block, source)
}

// revoke records that uid was unprepared. A UID state.db cannot key is
// only logged.
func (n *Node) revoke(ctx context.Context, uid string) error {
	if _, err := state.UIDKey(uid); err != nil {
		slog.Warn("Unprepare of a claim UID that cannot be recorded", "uid", uid, "err", err)
		return nil
	}
	if err := fault.Point(fault.UnprepareRevokeWrite); err != nil {
		return err
	}
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error { return n.revokeIn(tx, uid, state.SourceUnprepare) })
	if err != nil {
		return fmt.Errorf("%w: revocation of %s: %w", reconcile.ErrRetry, uid, err)
	}
	return nil
}

// revokeIn records in tx that source revoked uid, with the block of its
// grant, committed or open, and abandons uid's open grant, with its stored
// files, and AuthorizeStart intents.
func (n *Node) revokeIn(tx *ledgerTx, uid, source string) error {
	g, _, err := tx.tx.Claim(state.Granted, uid)
	if err != nil {
		return err
	}
	open, err := tx.Intents()
	if err != nil {
		return err
	}
	for _, in := range open {
		if (in.Kind == reconcile.Grant || in.Kind == reconcile.AuthorizeStart) && in.Body.ClaimUID == uid && !in.Abandoned {
			if err := tx.Abandon(in.TxnID); err != nil {
				return err
			}
			if _, err := tx.tx.DeleteGrantFiles(n.Record, uid); err != nil {
				return err
			}
			g.Record, g.Block = n.Record, in.Body.Block
		}
	}
	e := state.ClaimEntry{Record: g.Record, Block: g.Block, Time: n.Ledger.Now().UnixNano(), Source: source}
	_, err = tx.tx.AddClaim(state.Revoked, uid, e)
	return err
}

// relayAlive returns the block uid holds, if any, and whether a relay
// authorized for uid has not ended, which outlives the hold.
func (n *Node) relayAlive(uid string) (block string, alive bool, err error) {
	err = n.Ledger.view(func(tx *ledgerTx) error {
		g, ok, err := tx.tx.Claim(state.Granted, uid)
		if err != nil || !ok {
			return err
		}
		b, _, err := tx.tx.Block(n.Record, g.Block)
		if err != nil {
			return err
		}
		if b.ClaimUID == uid {
			block = g.Block
		}
		if b.Epoch == (ids.EpochID{}) {
			return nil
		}
		e, ok, err := tx.tx.Epoch(n.Record, b.Epoch)
		alive = ok && e.ClaimUID == uid && e.End == ""
		return err
	})
	return block, alive, err
}

// release clears uid's hold on block and removes its stored files once
// nothing uses them. A Prepared block that was never authorized goes to
// Cleaning, for reason; any other state moves on when its relay ends.
func (n *Node) release(ctx context.Context, uid, block, reason string) error {
	err := n.commitBlockState(ctx, block, func(tx *ledgerTx, b state.BlockRecord) (string, error) {
		if b.ClaimUID != uid {
			return b.State, nil
		}
		err := tx.tx.ChangeBlock(n.Record, block, func(b *state.BlockRecord) error {
			b.ClaimUID, b.PodUID = "", ""
			return nil
		})
		if err != nil {
			return "", err
		}
		if _, err := tx.tx.DeleteGrantFiles(n.Record, uid); err != nil {
			return "", err
		}
		if b.State != "Prepared" || b.Epoch != (ids.EpochID{}) {
			return b.State, nil
		}
		return "Cleaning", n.Reconcile.Tighten(tx, reconcile.Change{Block: block, ToState: "Cleaning", ClaimUID: uid, Reason: reason})
	})
	if err != nil {
		return fmt.Errorf("%w: release of %s: %w", reconcile.ErrRetry, uid, err)
	}
	return nil
}

// PodGoneTime is how long the lists of claims, every podsGoneEvery or a
// little more, show a held block's Pod gone before the node reports it: 2
// to 3 minutes after the claim stops naming the Pod.
const (
	PodGoneTime   = 2 * time.Minute
	podsGoneEvery = PodGoneTime / 4
)

// podGone is a held block whose claim no longer names its Pod: since when,
// in CLOCK_BOOTTIME, and whether it was reported.
type podGone struct {
	since    int64
	reported bool
}

// reportPodsGone logs and records, once per claim and process, a block
// that stays held for PodGoneTime after its ResourceClaim is gone or no
// longer reserved for the block's Pod: kubelet has not called Unprepare.
// The node cannot read Pods; the claims of its namespaces name their Pods.
// The baseline build has no claims and releases such a block itself.
func (n *Node) reportPodsGone(ctx context.Context, kube kubernetes.Interface) error {
	if endpoint.BuildAuthority != endpoint.AuthorityDRA {
		return nil
	}
	now := n.Boottime()
	if n.listed != 0 && time.Duration(now-n.listed) < podsGoneEvery {
		return nil
	}
	var held []state.NamedBlock
	err := n.Ledger.view(func(tx *ledgerTx) error {
		all, err := tx.tx.Blocks(n.Record)
		for _, b := range all {
			if b.ClaimUID != "" {
				held = append(held, b)
			}
		}
		return err
	})
	if err != nil {
		return err
	}
	if len(held) == 0 {
		n.gone, n.listed = nil, 0
		return nil
	}
	n.listed = now
	reserved := map[string]bool{} // claim UID/Pod UID
	for _, ns := range n.Namespaces {
		lctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
		l, err := kube.ResourceV1().ResourceClaims(ns).List(lctx, metav1.ListOptions{})
		cancel()
		if err != nil {
			return err
		}
		for _, c := range l.Items {
			for _, r := range c.Status.ReservedFor {
				if r.APIGroup == "" && r.Resource == "pods" {
					reserved[string(c.UID)+"/"+string(r.UID)] = true
				}
			}
		}
	}
	gone := map[string]podGone{}
	for _, b := range held {
		if reserved[b.ClaimUID+"/"+b.PodUID] {
			continue
		}
		g, ok := n.gone[b.ClaimUID]
		if !ok {
			g.since = now
		}
		if d := time.Duration(now - g.since); d >= PodGoneTime && !g.reported {
			slog.Warn("block held for a Pod its claim no longer names", "block", b.Name, "claim", b.ClaimUID, "pod", b.PodUID, "for", d)
			_ = n.Events.Record("pod-gone", map[string]string{"block": b.Name, "claim": b.ClaimUID, "pod": b.PodUID})
			g.reported = true
		}
		gone[b.ClaimUID] = g
	}
	n.gone = gone
	return nil
}
