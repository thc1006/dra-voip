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
	"errors"
	"fmt"
	"os"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
)

var removeJournalDirs = files.RemoveJournalDirs

// CollectEpochs deletes this node's RelayEpochs of a block's earlier
// claims, and then their journals, once the block is granted again (design
// L460). It also removes the journals that an earlier round set aside.
func (n *Node) CollectEpochs(ctx context.Context) error {
	return errors.Join(n.collectDue(ctx), n.removeSetAside(ctx))
}

// collectDue deletes the RelayEpochs and sets the journals aside, with one
// list per grant. It leaves them to a later round once a write to state.db
// was refused, as that may have been an isolation.
func (n *Node) collectDue(ctx context.Context) error {
	if n.Ledger.refused.Load() {
		return nil
	}
	var due []state.NamedBlock
	err := n.Ledger.view(func(tx *ledgerTx) error {
		all, err := tx.tx.Blocks(n.Record)
		for _, b := range all {
			if b.ClaimUID != "" && n.swept[b.Name] != b.ClaimUID {
				due = append(due, b)
			}
		}
		return err
	})
	if err != nil || len(due) == 0 {
		return err
	}
	lctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	list, err := n.RelayEpochs.List(lctx, metav1.ListOptions{})
	cancel()
	if err != nil {
		return err
	}
	if n.swept == nil {
		n.swept = map[string]string{}
	}
	var errs []error
	for _, b := range due {
		failed := len(errs)
		for _, re := range list.Items {
			if s := re.Spec; s.Node != n.NodeName || s.Block != b.Name || s.ClaimUID == b.ClaimUID {
				continue
			}
			dctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
			err := n.RelayEpochs.Delete(dctx, re.Name, metav1.DeleteOptions{Preconditions: metav1.NewUIDPreconditions(string(re.UID))})
			cancel()
			if err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, err)
			}
		}
		if len(errs) == failed {
			errs = append(errs, n.setAsideJournals(ctx, b))
		}
		if errors.Join(errs[failed:]...) == nil {
			n.swept[b.Name] = b.ClaimUID
		}
	}
	return errors.Join(errs...)
}

// setAsideJournals sets aside the journal directories of block b's earlier
// claims. That of a claim whose relay has not ended, or that state.db never
// granted, stays. So do all those of a block that is Quarantined, or
// Retired from Quarantined.
func (n *Node) setAsideJournals(ctx context.Context, b state.NamedBlock) error {
	dirs, err := os.ReadDir(n.Journal)
	if err != nil {
		return err
	}
	// The renames are in the transaction, so that a quarantine of b is
	// stored before them or after them. The directories are emptied later,
	// without the local lock.
	return n.Ledger.update(ctx, func(tx *ledgerTx) error {
		// b may have been quarantined since it was listed.
		if keep, err := n.keepJournals(tx, b.Name); err != nil || keep {
			return err
		}
		var errs []error
		for _, d := range dirs {
			uid := d.Name()
			if files.ValidUID(uid) != nil || uid == b.ClaimUID {
				continue
			}
			g, _, err := tx.tx.Claim(state.Granted, uid)
			if err != nil {
				return err
			}
			if g.Record != n.Record || g.Block != b.Name {
				continue
			}
			end, err := n.allEnded(tx.tx, uid)
			if err != nil {
				return err
			}
			if end {
				errs = append(errs, files.SetAsideJournalDir(n.Journal, uid))
			}
		}
		return errors.Join(errs...)
	})
}

// keepJournals reports whether the journals of block stay, as it is
// Quarantined, also if that is not stored yet, or Retired from Quarantined.
// After a refused write to state.db, which may have been an isolation, it
// returns ErrRetry.
func (n *Node) keepJournals(tx *ledgerTx, block string) (bool, error) {
	if n.Ledger.refused.Load() {
		return true, fmt.Errorf("%w: journals of block %s stay after a refused write to state.db", reconcile.ErrRetry, block)
	}
	r, ok, err := tx.tx.Block(n.Record, block)
	n.mu.Lock()
	unstored := n.unstored[block]
	n.mu.Unlock()
	return !ok || unstored != "" || r.State == "Quarantined" || r.RetiredFrom == "Quarantined", err
}

// removeSetAside removes the journals set aside, now or by an earlier round,
// but for those that keepJournals keeps by now, or whose claim state.db does
// not have.
func (n *Node) removeSetAside(ctx context.Context) error {
	uids, err := files.JournalsSetAside(n.Journal)
	if err != nil {
		return err
	}
	var due []string
	find := func(tx *ledgerTx) error {
		due = nil
		for _, uid := range uids {
			g, _, err := tx.tx.Claim(state.Granted, uid)
			if err != nil {
				return err
			}
			if g.Record != n.Record {
				continue
			}
			keep, err := n.keepJournals(tx, g.Block)
			if err != nil {
				return err
			}
			if !keep {
				due = append(due, uid)
			}
		}
		return nil
	}
	// An update fails for a while after a failed commit, which may be that
	// of an isolation. The view spares a commit per round for those kept.
	if err := n.Ledger.view(find); err != nil || len(due) == 0 {
		return err
	}
	if err := n.Ledger.update(ctx, find); err != nil {
		return err
	}
	return removeJournalDirs(n.Journal, due)
}

// allEnded reports whether each epoch of claim uid has ended.
func (n *Node) allEnded(tx *state.LocalTx, uid string) (bool, error) {
	epochs, err := tx.ClaimEpochs(n.Record, uid)
	for _, id := range epochs {
		e, _, err := tx.Epoch(n.Record, id)
		if err != nil || e.End == "" {
			return false, err
		}
	}
	return err == nil, err
}
