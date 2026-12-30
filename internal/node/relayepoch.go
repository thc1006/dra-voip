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
	"log/slog"
	"maps"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// RelayEpochs creates, reads and deletes RelayEpoch objects and writes
// their status: *kube.RelayEpochs outside tests.
type RelayEpochs interface {
	Create(ctx context.Context, re *v1alpha1.RelayEpoch) (*v1alpha1.RelayEpoch, error)
	Get(ctx context.Context, name string) (*v1alpha1.RelayEpoch, error)
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.RelayEpochList, error)
	Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error
	UpdateStatus(ctx context.Context, re *v1alpha1.RelayEpoch) (*v1alpha1.RelayEpoch, error)
}

// relayEpoch creates the RelayEpoch of a committed epoch unless it did
// before, and records its name. pod is the Pod UID the start was authorized
// for; a claim that does not hold the block is refused. An object of that
// name for another node, block or epoch moves it to the long name; a second
// collision only warns.
func (n *Node) relayEpoch(ctx context.Context, epoch ids.EpochID, pod string) error {
	var spec v1alpha1.RelayEpochSpec
	var created bool
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		e, ok, err := tx.tx.Epoch(n.Record, epoch)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no epoch %v", epoch)
		}
		b, _, err := tx.tx.Block(n.Record, e.Block)
		if err != nil {
			return err
		}
		if b.ClaimUID != e.ClaimUID {
			return refusal{authority.Reply{Result: authority.Revoked, Detail: "the claim was unprepared"}}
		}
		created = e.RelayEpoch != ""
		spec, err = n.relayEpochSpec(tx.tx, epoch, e, pod)
		return err
	})
	if err != nil || created {
		return err
	}
	locks.NoAPI(ctx)
	for _, long := range []bool{false, true} {
		name := v1alpha1.RelayEpochName(spec.Node, spec.Block, spec.Epoch, long)
		_, err := n.RelayEpochs.Create(ctx, &v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec})
		if apierrors.IsAlreadyExists(err) {
			got, err := n.RelayEpochs.Get(ctx, name)
			if err != nil {
				return err
			}
			// The same node, block and epoch is this epoch's own (design
			// L571), whatever was filled in or asked for since.
			if s := got.Spec; s.Node != spec.Node || s.Block != spec.Block || s.Epoch != spec.Epoch {
				continue
			}
		} else if err != nil {
			return err
		}
		return n.Ledger.update(ctx, func(tx *ledgerTx) error {
			return tx.tx.ChangeEpoch(n.Record, epoch, func(e *state.Epoch) error {
				e.RelayEpoch = name
				return nil
			})
		})
	}
	slog.Warn("RelayEpoch names taken by other epochs", "block", spec.Block, "epoch", spec.Epoch)
	return nil
}

// relayEpochSpec is the spec of the RelayEpoch of epoch e, of Pod pod.
func (n *Node) relayEpochSpec(tx *state.LocalTx, epoch ids.EpochID, e state.Epoch, pod string) (v1alpha1.RelayEpochSpec, error) {
	g, err := tx.Gen(n.Record)
	if err != nil {
		return v1alpha1.RelayEpochSpec{}, err
	}
	blk, err := n.blockOf(tx, e.Block)
	return v1alpha1.RelayEpochSpec{Node: n.NodeName, Block: e.Block, ClaimUID: e.ClaimUID, PodUID: pod,
		Epoch: epoch.String(), SetID: blk.KamailioSetID, Incarnation: int64(g.Incarnation)}, err
}

// SyncRelayEpochs creates again, under the name state.db records, each
// RelayEpoch of a block's current claim that went away, as to an etcd
// restore (design L567, L571). An object of that name with another spec
// stays and is reported. Those of earlier claims are CollectEpochs's to
// delete, and a released claim's keep no Pod UID to create one with.
func (n *Node) SyncRelayEpochs(ctx context.Context) error {
	recorded := map[string]v1alpha1.RelayEpochSpec{}
	epochIDs := map[string]ids.EpochID{}
	err := n.Ledger.view(func(tx *ledgerTx) error {
		blocks, err := tx.tx.Blocks(n.Record)
		if err != nil {
			return err
		}
		for _, b := range blocks {
			if b.ClaimUID == "" {
				continue
			}
			epochs, err := tx.tx.ClaimEpochs(n.Record, b.ClaimUID)
			if err != nil {
				return err
			}
			for _, epoch := range epochs {
				e, _, err := tx.tx.Epoch(n.Record, epoch)
				if err == nil && e.RelayEpoch != "" {
					recorded[e.RelayEpoch], err = n.relayEpochSpec(tx.tx, epoch, e, b.PodUID)
					epochIDs[e.RelayEpoch] = epoch
				}
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	locks.NoAPI(ctx)
	var errs []error
	for name, spec := range recorded {
		gctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
		got, err := n.RelayEpochs.Get(gctx, name)
		cancel()
		switch {
		case err == nil:
			s := got.Spec
			s.Drain = spec.Drain // the controller's
			if s != spec {
				slog.Warn("recorded RelayEpoch name holds another spec", "name", name, "epoch", spec.Epoch, "other", s.Epoch)
			}
		case apierrors.IsNotFound(err):
			errs = append(errs, n.recreate(ctx, name, epochIDs[name], spec))
		default:
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// phases are status.node's phases in the order they are written.
var phases = []string{"Starting", "Serving", "Registrable", "Draining", "DrainComplete", "Quarantined", "Ended"}

// recreate creates RelayEpoch name of epoch again. One of a relay ready to
// register may have had a mark the node did not read: before the relay's
// end, state.db says first that it is created again. Without a token none
// is created once the relay reported its drain or ended, and the block is
// not offered.
func (n *Node) recreate(ctx context.Context, name string, epoch ids.EpochID, spec v1alpha1.RelayEpochSpec) error {
	gone := false
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		e, _, err := tx.tx.Epoch(n.Record, epoch)
		if err != nil || !e.ReadyToRegister {
			return err
		}
		gone = e.RegisteredToken == "" && (e.End != "" || e.DrainReport.Seq != 0)
		if gone || e.End != "" || e.Recreated {
			return nil
		}
		return tx.tx.ChangeEpoch(n.Record, epoch, func(e *state.Epoch) error { e.Recreated = true; return nil })
	})
	if err != nil || gone {
		return err
	}
	locks.NoAPI(ctx)
	ctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	defer cancel()
	_, err = n.RelayEpochs.Create(ctx, &v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec})
	if err == nil {
		slog.Warn("RelayEpoch created again", "name", name, "block", spec.Block, "epoch", spec.Epoch)
	}
	return err
}

// SyncEpochStatus writes to each RelayEpoch of a block's last claim the
// phase state.db gives its epoch, when that is later than the object's
// (design L569). It never moves a phase back. A drain the object asks for
// goes to the relay, and so does Kamailio's first registration; a forced
// one stops it. A Cleaning block's epoch gets its evidence request.
func (n *Node) SyncEpochStatus(ctx context.Context) error {
	due := map[string]ids.EpochID{}
	err := n.Ledger.view(func(tx *ledgerTx) error {
		blocks, err := tx.tx.Blocks(n.Record)
		if err != nil {
			return err
		}
		for _, b := range blocks {
			last, ok, err := tx.tx.Epoch(n.Record, b.Epoch)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			epochs, err := tx.tx.ClaimEpochs(n.Record, last.ClaimUID)
			if err != nil {
				return err
			}
			for _, epoch := range epochs {
				e, _, err := tx.tx.Epoch(n.Record, epoch)
				if err != nil {
					return err
				}
				for _, name := range n.relayEpochNames(e, epoch) {
					due[name] = epoch
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	maps.DeleteFunc(n.lateStatus, func(name string, _ statusWrite) bool { _, ok := due[name]; return !ok })
	locks.NoAPI(ctx)
	var errs []error
	for name, epoch := range due {
		gctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
		re, err := n.RelayEpochs.Get(gctx, name)
		cancel()
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			errs = append(errs, err)
		case re.Spec.Epoch == epoch.String():
			errs = append(errs, n.drainAsked(epoch, re.Spec.Drain), n.forceStop(ctx, epoch, re.Spec.Drain),
				n.registered(ctx, epoch, re.Status.Kamailio), n.cleaningEvidence(ctx, re, epoch), n.syncEpochStatus(ctx, re, epoch))
		}
	}
	return errors.Join(errs...)
}

// relayEpochNames returns the name recorded for the RelayEpoch of epoch e,
// or both names it may have.
func (n *Node) relayEpochNames(e state.Epoch, epoch ids.EpochID) []string {
	if e.RelayEpoch != "" {
		return []string{e.RelayEpoch}
	}
	return []string{v1alpha1.RelayEpochName(n.NodeName, e.Block, epoch.String(), false), v1alpha1.RelayEpochName(n.NodeName, e.Block, epoch.String(), true)}
}

// statusWrite is a move of a RelayEpoch's phase.
type statusWrite struct{ from, to string }

// syncEpochStatus writes the phase of epoch, and its request for cleaning
// evidence, to re at the resourceVersion read. A write that returned an
// error and yet took effect is recorded once re shows it.
func (n *Node) syncEpochStatus(ctx context.Context, re *v1alpha1.RelayEpoch, epoch ids.EpochID) error {
	record := func(w statusWrite) {
		delete(n.lateStatus, re.Name)
		_ = n.Events.Record("epoch-status", map[string]string{"relayEpoch": re.Name, "epoch": epoch.String(), "from": w.from, "to": w.to})
	}
	if w, ok := n.lateStatus[re.Name]; ok && w.to == re.Status.Node.Phase {
		record(w)
	}
	// Read after the object, so that a revocation before the read counts.
	var phase, reason string
	err := n.Ledger.view(func(tx *ledgerTx) (err error) {
		phase, reason, err = n.phase(tx, epoch)
		return err
	})
	if err != nil {
		return err
	}
	ask, asked := n.evidence(epoch)
	moved := slices.Index(phases, phase) > slices.Index(phases, re.Status.Node.Phase)
	if !moved && (!asked || re.Status.Node.EvidenceRequest == ask.nonce.String()) {
		return nil
	}
	w := statusWrite{re.Status.Node.Phase, phase}
	if moved {
		re.Status.Node.Phase, re.Status.Node.EndReason = phase, reason
	}
	if asked {
		re.Status.Node.EvidenceRequest = ask.nonce.String()
	}
	ctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	defer cancel()
	if _, err = n.RelayEpochs.UpdateStatus(ctx, re); !moved {
		return err
	}
	if err != nil {
		if n.lateStatus == nil {
			n.lateStatus = map[string]statusWrite{}
		}
		n.lateStatus[re.Name] = w
		return err
	}
	record(w)
	return nil
}

// phase returns the phase of epoch, and its end reason once ended, from
// what state.db records (decision 2).
func (n *Node) phase(tx *ledgerTx, epoch ids.EpochID) (string, string, error) {
	e, _, err := tx.tx.Epoch(n.Record, epoch)
	if err != nil {
		return "", "", err
	}
	b, _, err := tx.tx.Block(n.Record, e.Block)
	if err != nil {
		return "", "", err
	}
	_, revoked, err := tx.tx.Claim(state.Revoked, e.ClaimUID)
	switch {
	case err != nil:
		return "", "", err
	case e.End != "":
		return "Ended", e.End, nil
	case b.Epoch == epoch && b.State == "Quarantined":
		return "Quarantined", "", nil
	case e.DrainReport.Seq != 0:
		return "DrainComplete", "", nil
	case e.Draining.Source != "":
		return "Draining", "", nil
	case e.ReadyToRegister && !revoked && b.ClaimUID == e.ClaimUID:
		return "Registrable", "", nil
	case e.Confirmed:
		return "Serving", "", nil
	}
	return "Starting", "", nil
}
