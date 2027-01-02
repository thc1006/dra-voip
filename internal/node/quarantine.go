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
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/journal"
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
// event's BlockQuarantine. The relay is killed whatever the commit returns;
// after a failed one, relayEnded or RetryQuarantines stores the quarantine.
func (n *Node) quarantine(ctx context.Context, block, from, reason string) error {
	var event ids.EventID
	var epoch ids.EpochID
	err := n.commitBlockState(ctx, block, func(tx *ledgerTx, b state.BlockRecord) (string, error) {
		if b.State != from {
			return b.State, nil
		}
		epoch = b.Epoch
		var err error
		event, err = n.addQuarantine(tx, state.Event{Block: block, Reason: reason, BlockState: from, Epoch: b.Epoch}, b.ClaimUID)
		return "Quarantined", err
	})
	if err != nil {
		return errors.Join(err, n.killBlockRelay(block, from, reason, nil))
	}
	if event == (ids.EventID{}) {
		return nil
	}
	return errors.Join(n.killRelay(epoch), n.blockQuarantine(ctx, event))
}

// killConflicting keeps report, a second, different drain report of epoch,
// for relayEnded, then kills the relay while block is Draining or
// Quarantined under epoch.
func (n *Node) killConflicting(epoch ids.EpochID, block string, report state.DrainReport) error {
	n.mu.Lock()
	if n.conflicts == nil {
		n.conflicts = map[ids.EpochID]state.DrainReport{}
	}
	n.conflicts[epoch] = report
	n.mu.Unlock()
	return n.killBlockRelay(block, "Draining", "DrainReportConflict", &epoch)
}

// killBlockRelay kills the relay of block while the block is in state from
// or Quarantined, and under epoch unless that is nil. A block in state from
// has its first reason kept for the quarantine that is stored. One whose
// record does not read counts as in state from, under the epoch of its last
// relay.
func (n *Node) killBlockRelay(block, from, reason string, epoch *ids.EpochID) error {
	var b state.BlockRecord
	err := n.Ledger.view(func(tx *ledgerTx) (err error) {
		b, _, err = tx.tx.Block(n.Record, block)
		return err
	})
	n.mu.Lock()
	if err != nil {
		b = state.BlockRecord{State: from, Epoch: n.rtp[block].epoch}
	}
	if b.State != from && b.State != "Quarantined" || epoch != nil && b.Epoch != *epoch {
		n.mu.Unlock()
		return err
	}
	if b.State == from {
		n.keepUnstored(block, reason)
	}
	n.mu.Unlock()
	return errors.Join(err, n.killRelay(b.Epoch))
}

// keepUnstored keeps reason for block, whose quarantine was not stored,
// unless an earlier one is kept, also for the next start. n.mu is held.
func (n *Node) keepUnstored(block, reason string) {
	if n.unstored == nil {
		n.unstored = map[string]string{}
	}
	n.unstored[block] = cmp.Or(n.unstored[block], reason)
	n.noteUnstored()
}

// forgetUnstored forgets the reason kept for block, whose quarantine is
// stored.
func (n *Node) forgetUnstored(block string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.unstored[block] != "" {
		delete(n.unstored, block)
		n.noteUnstored()
	}
}

// noteUnstored writes the reasons kept to the run directory. n.mu is held.
func (n *Node) noteUnstored() {
	if n.Ledger.Mirror == "" {
		return
	}
	if err := state.NoteUnstored(runFile(n.Ledger.Mirror, state.UnstoredPath), n.BootID, n.unstored); err != nil {
		slog.Error("quarantines not stored were not noted for the next start", "err", err)
	}
}

// RetryQuarantines stores each quarantine whose commit failed, for its
// first reason, from the state its block is in by then. What was seen on
// the block may be gone, so nothing else would quarantine it. One of a
// block that state.db does not hold is left to AddBlocks.
func (n *Node) RetryQuarantines(ctx context.Context) error {
	n.mu.Lock()
	unstored := maps.Clone(n.unstored)
	n.mu.Unlock()
	var errs []error
	for block, reason := range unstored {
		errs = append(errs, n.retryQuarantine(ctx, block, reason))
	}
	return errors.Join(errs...)
}

// retryQuarantine is RetryQuarantines for block, whose reason is reason.
func (n *Node) retryQuarantine(ctx context.Context, block, reason string) error {
	var b state.BlockRecord
	var ok bool
	err := n.Ledger.view(func(tx *ledgerTx) (err error) { b, ok, err = tx.tx.Block(n.Record, block); return err })
	switch {
	case !ok:
	case b.State == "Quarantined" || b.State == "Retired":
		// Stored before, by a process that ended before it forgot reason.
		n.forgetUnstored(block)
	default:
		err = n.quarantine(ctx, block, b.State, reason)
	}
	if err != nil {
		return fmt.Errorf("quarantine of %s for %s: %w", block, reason, err)
	}
	return nil
}

// forceStop quarantines the block of epoch, Serving or Draining under it,
// once d forces the drain; quarantine then kills the relay (decision 13).
func (n *Node) forceStop(ctx context.Context, epoch ids.EpochID, d v1alpha1.Drain) error {
	if !d.Force {
		return nil
	}
	var e state.Epoch
	var b state.BlockRecord
	err := n.Ledger.view(func(tx *ledgerTx) (err error) {
		if e, _, err = tx.tx.Epoch(n.Record, epoch); err == nil {
			b, _, err = tx.tx.Block(n.Record, e.Block)
		}
		return err
	})
	if err != nil || b.Epoch != epoch || b.State != "Serving" && b.State != "Draining" {
		return err
	}
	return n.quarantine(ctx, e.Block, b.State, "ForcedStop")
}

// quarantineReasons returns the reasons stored of epoch's quarantines.
func (n *Node) quarantineReasons(tx *ledgerTx, epoch ids.EpochID) ([]string, error) {
	events, err := tx.tx.Events(n.Record)
	if err != nil {
		return nil, err
	}
	var reasons []string
	for _, id := range events {
		e, _, err := tx.tx.Event(n.Record, id)
		if err != nil {
			return nil, err
		}
		if e.Epoch == epoch {
			reasons = append(reasons, e.Reason)
		}
	}
	return reasons, nil
}

// addQuarantine records quarantine event e, observed now, in tx and
// tightens its block to Quarantined for claim uid. The first reason of a
// quarantine of the block that was not stored replaces e's.
func (n *Node) addQuarantine(tx *ledgerTx, e state.Event, uid string) (ids.EventID, error) {
	var event ids.EventID
	rand.Read(event[:])
	e.ObservedAt = time.Now().UnixNano()
	n.mu.Lock()
	e.Reason = cmp.Or(n.unstored[e.Block], e.Reason)
	n.mu.Unlock()
	if err := tx.tx.AddEvent(n.Record, event, e); err != nil {
		return event, err
	}
	return event, n.Reconcile.Tighten(tx, reconcile.Change{Block: e.Block, ToState: "Quarantined", ClaimUID: uid, Reason: e.Reason})
}

// SyncBlockQuarantines creates the BlockQuarantine of each quarantine
// event that has none yet, as after a failed Create, and again one that
// went away while its block is Quarantined (design L567).
func (n *Node) SyncBlockQuarantines(ctx context.Context) error {
	var events []ids.EventID
	err := n.Ledger.view(func(tx *ledgerTx) (err error) {
		events, err = tx.tx.Events(n.Record)
		return err
	})
	for _, event := range events {
		err = errors.Join(err, n.blockQuarantine(ctx, event))
	}
	return err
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

// blockQuarantine creates the BlockQuarantine of event from what state.db
// keeps of it, unless it did before, sends its Event and records its
// name. An object of that name for another node, block or event moves it
// to the long name; a second collision warns, and the next round tries
// again. An old event keeps no reason to create one with, so it is only
// reported, once. A recorded one is restored while the block is
// Quarantined.
func (n *Node) blockQuarantine(ctx context.Context, event ids.EventID) error {
	var e state.Event
	var b state.BlockRecord
	var relay state.Epoch
	err := n.Ledger.view(func(tx *ledgerTx) error {
		var ok bool
		var err error
		if e, ok, err = tx.tx.Event(n.Record, event); err == nil && !ok {
			err = fmt.Errorf("no event %v", event)
		}
		if err == nil {
			b, _, err = tx.tx.Block(n.Record, e.Block)
		}
		if err == nil && e.Epoch != (ids.EpochID{}) {
			relay, _, err = tx.tx.Epoch(n.Record, e.Epoch)
		}
		return err
	})
	if err != nil || e.Synced && (e.Old() || b.State != "Quarantined") {
		return err
	}
	if e.Old() {
		if !n.old[event] {
			slog.Warn("no BlockQuarantine for an event stored without its reason", "block", e.Block, "event", event.String())
			_ = n.Events.Record("blockquarantine-unknown", map[string]string{"block": e.Block, "event": event.String()})
		}
		if n.old == nil {
			n.old = map[ids.EventID]bool{}
		}
		n.old[event] = true
		return nil
	}
	spec := v1alpha1.BlockQuarantineSpec{Node: n.NodeName, Block: e.Block, EventID: event.String(), Reason: e.Reason,
		BlockState: e.BlockState, ObservedAt: time.Unix(0, e.ObservedAt).UTC().Format(time.RFC3339Nano)}
	if e.Epoch != (ids.EpochID{}) {
		spec.Epochs = []string{e.Epoch.String()}
	}
	locks.NoAPI(ctx)
	if e.Synced {
		return n.restoreBlockQuarantine(ctx, e.BlockQuarantine, spec, relay.ClaimUID)
	}
	spec.OpenCallIDs = n.openCalls(relay.ClaimUID)
	for _, long := range []bool{false, true} {
		name := v1alpha1.BlockQuarantineName(spec.Node, spec.Block, spec.EventID, long)
		cctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
		_, err := n.BlockQuarantines.Create(cctx, &v1alpha1.BlockQuarantine{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec})
		cancel()
		if apierrors.IsAlreadyExists(err) {
			gctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
			got, err := n.BlockQuarantines.Get(gctx, name)
			cancel()
			if err != nil {
				return err
			}
			if s := got.Spec; s.Node != spec.Node || s.Block != spec.Block || s.EventID != spec.EventID {
				continue
			}
		} else if err != nil {
			return err
		}
		n.kubeEvents.Send(ctx, corev1.EventTypeWarning, "BlockQuarantined", spec.EventID, fmt.Sprintf(
			"block %s went from %s to Quarantined (%s): event %s, BlockQuarantine %s", spec.Block, spec.BlockState, spec.Reason, spec.EventID, name))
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

// maxOpenCalls is the most open call-ids the BlockQuarantine CRD takes.
const maxOpenCalls = 256

// openCalls returns the call-ids that the journal of claim uid's relay
// leaves open, the first maxOpenCalls of them, also once CollectEpochs set
// the journal aside. A relay that ended before its RTPengine started, or
// none, has no journal.
func (n *Node) openCalls(uid string) []string {
	if uid == "" {
		return nil
	}
	calls, err := journal.OpenCalls(filepath.Join(n.Journal, uid, files.JournalName))
	if errors.Is(err, fs.ErrNotExist) {
		calls, err = journal.OpenCalls(filepath.Join(files.AsideJournalDir(n.Journal, uid), files.JournalName))
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("the relay's open calls may be incomplete", "claim", uid, "open", len(calls), "err", err)
	}
	if len(calls) > maxOpenCalls {
		slog.Warn("more open calls than a BlockQuarantine holds", "claim", uid, "open", len(calls))
		calls = calls[:maxOpenCalls]
	}
	return calls
}

// restoreBlockQuarantine creates the BlockQuarantine name again with spec
// once it went away, as to an etcd restore (design L567, L571). An object
// of that name with another spec stays and is reported; its open calls may
// differ, since the relay of claim uid may have run on.
func (n *Node) restoreBlockQuarantine(ctx context.Context, name string, spec v1alpha1.BlockQuarantineSpec, uid string) error {
	gctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	got, err := n.BlockQuarantines.Get(gctx, name)
	cancel()
	if err == nil {
		spec.OpenCallIDs = got.Spec.OpenCallIDs
		if !equality.Semantic.DeepEqual(got.Spec, spec) {
			slog.Warn("recorded BlockQuarantine name holds another spec", "name", name, "event", spec.EventID, "other", got.Spec.EventID)
		}
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	spec.OpenCallIDs = n.openCalls(uid)
	cctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	defer cancel()
	if _, err := n.BlockQuarantines.Create(cctx, &v1alpha1.BlockQuarantine{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec}); err != nil {
		return err
	}
	slog.Warn("BlockQuarantine created again", "name", name, "block", spec.Block, "event", spec.EventID)
	return nil
}
