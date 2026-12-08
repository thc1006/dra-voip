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
	"log/slog"
	"time"

	"golang.org/x/sys/unix"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// BlockQuarantines creates and reads BlockQuarantine objects:
// *kube.BlockQuarantines outside tests.
type BlockQuarantines interface {
	Create(ctx context.Context, bq *v1alpha1.BlockQuarantine) (*v1alpha1.BlockQuarantine, error)
	Get(ctx context.Context, name string) (*v1alpha1.BlockQuarantine, error)
}

// quarantine moves block from state from to Quarantined for reason, with
// a new quarantine event. It then kills the block's relay and creates the
// event's BlockQuarantine.
func (n *Node) quarantine(ctx context.Context, block, from, reason string) error {
	var event ids.EventID
	var epoch ids.EpochID
	var spec v1alpha1.BlockQuarantineSpec
	err := n.commitBlockState(ctx, block, func(tx *ledgerTx, b state.BlockRecord) (string, error) {
		if b.State != from {
			return b.State, nil
		}
		epoch = b.Epoch
		rand.Read(event[:])
		spec = v1alpha1.BlockQuarantineSpec{Node: n.NodeName, Block: block, EventID: event.String(), Reason: reason,
			BlockState: from, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		if b.Epoch != (ids.EpochID{}) {
			spec.Epochs = []string{b.Epoch.String()}
		}
		if err := tx.tx.AddEvent(n.Record, event, state.Event{Block: block}); err != nil {
			return "", err
		}
		return "Quarantined", n.Reconcile.Tighten(tx, reconcile.Change{Block: block, ToState: "Quarantined", ClaimUID: b.ClaimUID, Reason: reason})
	})
	if err != nil || spec.Block == "" {
		return err
	}
	return errors.Join(n.killRelay(epoch), n.blockQuarantine(ctx, event, spec))
}

// killRelay sends SIGKILL through a pidfd to the relay of epoch while it
// runs (design L295, L722).
func (n *Node) killRelay(epoch ids.EpochID) error {
	n.mu.Lock()
	id, ok := n.relays[epoch]
	n.mu.Unlock()
	if !ok {
		return nil
	}
	pidfd, err := proc.PidfdOpen(id.PID)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(pidfd) }()
	// The pidfd, opened first, names the process found alive.
	if alive, err := n.Alive(id); err != nil || !alive {
		return err
	}
	return proc.SendKill(pidfd)
}

// blockQuarantine creates the BlockQuarantine of event and records its
// name. An object of that name for another node, block or event moves it
// to the long name; a second collision only warns.
func (n *Node) blockQuarantine(ctx context.Context, event ids.EventID, spec v1alpha1.BlockQuarantineSpec) error {
	if n.BlockQuarantines == nil {
		return errors.New("no BlockQuarantine client")
	}
	locks.NoAPI(ctx)
	for _, long := range []bool{false, true} {
		name := v1alpha1.BlockQuarantineName(spec.Node, spec.Block, spec.EventID, long)
		_, err := n.BlockQuarantines.Create(ctx, &v1alpha1.BlockQuarantine{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec})
		if apierrors.IsAlreadyExists(err) {
			got, err := n.BlockQuarantines.Get(ctx, name)
			if err != nil {
				return err
			}
			if s := got.Spec; s.Node != spec.Node || s.Block != spec.Block || s.EventID != spec.EventID {
				continue
			}
		} else if err != nil {
			return err
		}
		return n.Ledger.update(ctx, func(tx *ledgerTx) error {
			return tx.tx.ChangeEvent(n.Record, event, func(e *state.Event) error {
				e.BlockQuarantine, e.Synced = name, true
				return nil
			})
		})
	}
	slog.Warn("BlockQuarantine names taken by other events", "block", spec.Block, "event", spec.EventID)
	return nil
}
