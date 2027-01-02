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
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// watch keeps the relay of epoch, block's last, for WatchEpochs.
func (n *Node) watch(block string, epoch ids.EpochID, id proc.Identity) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.relays == nil {
		n.relays = map[ids.EpochID]proc.Identity{}
	}
	n.relays[epoch] = id
	n.newRTP(block, epoch)
}

// WatchEpochs retires the epoch of each relay that has ended (design
// L284 to L286), and kills one that runs while its block is Quarantined, as
// an earlier process may have ended before it did, or after a transfer
// archived its record.
func (n *Node) WatchEpochs(ctx context.Context) error {
	n.mu.Lock()
	relays := maps.Clone(n.relays)
	n.mu.Unlock()
	quarantined := map[ids.EpochID]bool{}
	err := n.Ledger.view(func(tx *ledgerTx) error {
		blocks, err := tx.tx.Blocks(n.Record)
		for _, b := range blocks {
			quarantined[b.Epoch] = b.State == "Quarantined"
		}
		return err
	})
	errs := []error{err}
	var left []ids.EpochID
	for epoch, id := range relays {
		alive, err := n.Alive(id)
		_, archived := n.left[epoch]
		switch {
		case err != nil:
		case alive && (archived || quarantined[epoch]):
			err = n.killRelay(epoch)
		case alive:
		case archived:
			left = append(left, epoch)
		default:
			err = n.relayEnded(ctx, epoch)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("relay of epoch %v: %w", epoch, err))
		}
	}
	// Each of these may wait TAPI, so the first timeout leaves the rest to
	// the next round.
	for _, epoch := range left {
		if err := n.leftEnded(ctx, epoch, n.left[epoch]); err != nil {
			errs = append(errs, fmt.Errorf("archived relay of epoch %v: %w", epoch, err))
			if errors.Is(err, context.DeadlineExceeded) {
				break
			}
		}
	}
	n.dropRTP()
	return errors.Join(errs...)
}

// relayEnded records that the relay of epoch ended, and how (decision 2).
// A Starting block goes to Cleaning, or to Quarantined after a boot
// change (design L720). A Draining block whose drain report is written,
// and names the seal its journal ends with, goes to Cleaning, also after
// a boot change; a Serving or Draining block without one goes to
// Quarantined (L707, L708). One that a forced drain
// quarantined ends as ForcedStop, report or not. A quarantine of the block
// that was not stored is stored first, for its reason. The claim's config
// directory and stored files go once nothing holds the block for the
// claim, under the claim's per-UID lock.
func (n *Node) relayEnded(ctx context.Context, epoch ids.EpochID) error {
	var e state.Epoch
	var b state.BlockRecord
	var reasons []string // of the quarantines of the block, stored or not
	unstored := ""
	err := n.Ledger.update(ctx, func(tx *ledgerTx) (err error) {
		if e, _, err = tx.tx.Epoch(n.Record, epoch); err != nil {
			return err
		}
		if b, _, err = tx.tx.Block(n.Record, e.Block); err != nil || b.Epoch != epoch {
			return err
		}
		// Read with the state: an isolation stores and drops it.
		n.mu.Lock()
		unstored = n.unstored[e.Block]
		n.mu.Unlock()
		if b.State == "Quarantined" {
			reasons, err = n.quarantineReasons(tx, epoch)
		}
		reasons = append(reasons, unstored)
		return err
	})
	if err != nil {
		return err
	}
	n.mu.Lock()
	conflict := n.conflicts[epoch]
	n.mu.Unlock()
	// A report written before the end makes it planned, whatever the exit
	// code (design L287), unless another report or the journal contradicted it.
	// After a restart only a quarantine tells of the other report.
	contradicted := (conflict.Seq != 0 || slices.Contains(reasons, "DrainReportConflict")) && e.DrainConflict.Seq == 0
	planned := e.DrainReport.Seq != 0 && e.DrainConflict.Seq == 0 && !contradicted
	if planned {
		if err := n.checkSeal(epoch, e); err != nil {
			slog.Warn("the relay's journal contradicts its drain report", "epoch", epoch.String(), "err", err)
			planned, contradicted = false, true
		}
	}
	// The journal's last sequence number is archived with the end (design
	// L288); a relay of protocol 1 keeps no journal.
	var seq uint64
	if e.Proto >= 2 {
		seq = n.journalSeq(e.ClaimUID)
	}
	end := "UnplannedEnd"
	switch {
	case slices.Contains(reasons, "ForcedStop"):
		end = "ForcedStop"
	case planned:
		end = "PlannedEnd"
	case contradicted:
		end = "DrainReportConflict"
	case !e.Confirmed:
		end = "RelayEnded"
	case e.BootID != n.BootID:
		end = "BootChange"
	}
	// Until the end is recorded below, a restart watches the epoch again.
	served := b.State == "Serving" || b.State == "Draining"
	if b.Epoch == epoch && (served && !planned || unstored != "" && b.State != "Quarantined" && b.State != "Retired") {
		if err := n.quarantine(ctx, e.Block, b.State, end); err != nil {
			return err
		}
	}
	uctx, release, err := locks.Acquire(ctx, locks.PerUID, n.uidLock(e.ClaimUID), locks.PerUIDWait)
	if err != nil {
		return err
	}
	held := false
	var event ids.EventID
	err = n.commitBlockState(uctx, e.Block, func(tx *ledgerTx, b state.BlockRecord) (string, error) {
		held = b.ClaimUID == e.ClaimUID
		err := tx.tx.ChangeEpoch(n.Record, epoch, func(e *state.Epoch) error {
			// One recorded before stays.
			e.End, e.JournalSeq = cmp.Or(e.End, end), seq
			e.DrainConflict = cmp.Or(e.DrainConflict, conflict)
			return nil
		})
		if err == nil && !held {
			// Unprepare kept them while the relay ran.
			_, err = tx.tx.DeleteGrantFiles(n.Record, e.ClaimUID)
		}
		switch {
		case err != nil || b.Epoch != epoch:
			return b.State, err
		case planned && b.State == "Draining":
			return "Cleaning", n.Reconcile.Tighten(tx, reconcile.Change{Block: e.Block, ToState: "Cleaning", ClaimUID: e.ClaimUID, Reason: "PlannedEnd"})
		case b.State != "Starting":
			return b.State, nil
		case e.BootID != n.BootID:
			// A disk snapshot can fall between its Authorize and Confirm.
			event, err = n.addQuarantine(tx, state.Event{Block: e.Block, Reason: "StartingAcrossBoot", BlockState: b.State, Epoch: epoch}, e.ClaimUID)
			return "Quarantined", err
		}
		return "Cleaning", n.Reconcile.Tighten(tx, reconcile.Change{Block: e.Block, ToState: "Cleaning", ClaimUID: e.ClaimUID, Reason: "RelayEnded"})
	})
	if err == nil && !held {
		n.stopServing(e.ClaimUID)
		err = files.RemoveConfigDir(n.Claims, e.ClaimUID)
	}
	release()
	if err != nil {
		return err
	}
	n.mu.Lock()
	n.unwatch(epoch, e.Block)
	if unstored != "" {
		delete(n.unstored, e.Block)
		n.noteUnstored()
	}
	n.mu.Unlock()
	if event == (ids.EventID{}) {
		return nil
	}
	// No relay of an earlier boot is left to kill. A failed Create does not
	// end the start: SyncBlockQuarantines tries it again.
	if err := n.blockQuarantine(ctx, event); err != nil {
		return fmt.Errorf("%w: %w", reconcile.ErrRetry, err)
	}
	return nil
}

// unwatch forgets epoch, whose relay on block ended. n.mu is held.
func (n *Node) unwatch(epoch ids.EpochID, block string) {
	delete(n.relays, epoch)
	delete(n.drains, epoch)
	delete(n.conflicts, epoch)
	delete(n.stats, epoch)
	if r := n.rtp[block]; r.epoch == epoch {
		r.ended = n.Boottime()
		n.rtp[block] = r
	}
}

// leftEnded is relayEnded for epoch e of a record that a transfer archived.
// The claim's config directory goes unless the claim is used in the new
// record, and the epoch's RelayEpoch is Ended, for TransferInit unless e's
// end is recorded.
func (n *Node) leftEnded(ctx context.Context, epoch ids.EpochID, e state.Epoch) error {
	uctx, release, err := locks.Acquire(ctx, locks.PerUID, n.uidLock(e.ClaimUID), locks.PerUIDWait)
	if err != nil {
		return err
	}
	free := false
	err = n.Ledger.update(uctx, func(tx *ledgerTx) (err error) { free, err = tx.tx.DeleteGrantFiles(n.Record, e.ClaimUID); return err })
	if err == nil && free {
		n.stopServing(e.ClaimUID)
		err = files.RemoveConfigDir(n.Claims, e.ClaimUID)
	}
	release()
	if err != nil {
		return err
	}
	locks.NoAPI(ctx)
	for _, name := range n.relayEpochNames(e, epoch) {
		if err := n.endRelayEpoch(ctx, name, epoch, cmp.Or(e.End, "TransferInit")); err != nil {
			return err
		}
	}
	delete(n.left, epoch)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.unwatch(epoch, e.Block)
	return nil
}

// endRelayEpoch writes the phase Ended for reason to RelayEpoch name, if it
// is epoch's and not Ended yet.
func (n *Node) endRelayEpoch(ctx context.Context, name string, epoch ids.EpochID, reason string) error {
	ctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	defer cancel()
	re, err := n.RelayEpochs.Get(ctx, name)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil || re.Spec.Epoch != epoch.String() || re.Status.Node.Phase == "Ended" {
		return err
	}
	from := re.Status.Node.Phase
	re.Status.Node.Phase, re.Status.Node.EndReason = "Ended", reason
	if _, err := n.RelayEpochs.UpdateStatus(ctx, re); err != nil {
		return err
	}
	_ = n.Events.Record("epoch-status", map[string]string{"relayEpoch": name, "epoch": epoch.String(), "from": from, "to": "Ended"})
	return nil
}

// journalSeq returns the last sequence number of the journal of claim
// uid's relay, of the records that read in order; 0 when none does.
func (n *Node) journalSeq(uid string) uint64 {
	seq, err := journal.LastSeq(filepath.Join(n.Journal, uid, files.JournalName))
	if err != nil {
		slog.Warn("the relay's journal is not read to its end", "claim", uid, "records", seq, "err", err)
	}
	return seq
}

// checkSeal checks that the journal of epoch e, whose relay has ended,
// ends with the seal its drain report names (design L288).
func (n *Node) checkSeal(epoch ids.EpochID, e state.Epoch) error {
	seal, err := journal.Sealed(filepath.Join(n.Journal, e.ClaimUID, files.JournalName))
	if err != nil {
		return err
	}
	if digest := hex.EncodeToString(seal.Digest[:]); seal.ID != epoch.String() || seal.Seq != e.DrainReport.Seq || digest != e.DrainReport.Digest {
		return fmt.Errorf("seal of epoch %s, %d, %s; report %d, %s", seal.ID, seal.Seq, digest, e.DrainReport.Seq, e.DrainReport.Digest)
	}
	return nil
}

// CleaningDeadline bounds Cleaning in one boot (design L711); a later boot
// starts it again.
const CleaningDeadline = 120 * time.Second

// QuietWindow is the length of the quiet window (design L754).
const QuietWindow = 10 * time.Second

// waitLeft returns how much of b's quiet window or Cooling is left at boot
// and mono, CLOCK_BOOTTIME and CLOCK_MONOTONIC, and whether b is in one of
// this boot. Before its quiet window a Cleaning block waits for an answer or
// a socket, for which the node looks each evidenceRetry until the deadline.
// A Cooling block with a holder waits for that one's Unprepare.
func (n *Node) waitLeft(b state.BlockRecord, boot, mono int64) (time.Duration, bool) {
	switch {
	case b.State == "Cleaning" && b.QuietBootID == n.BootID:
		return max(QuietWindow-time.Duration(boot-b.QuietBoottime), time.Duration(b.QuietFloor-mono)), true
	case b.State == "Cleaning" && b.StateBootID == n.BootID && time.Duration(boot-b.StateBoottime) <= CleaningDeadline:
		return evidenceRetry, true
	case b.State == "Cooling" && b.StateBootID == n.BootID && b.ClaimUID == "":
		return CoolingTime - time.Duration(boot-b.StateBoottime), true
	}
	return 0, false
}

// nextWait returns how long until the first wait of a block ends, of those
// that had not ended when the last round began, at boot and mono.
// That round tried the others, and the periodic rounds try them again. It
// only times a round: Clean and FinishCooling check all the evidence again.
func (n *Node) nextWait(boot, mono int64) (next time.Duration, ok bool) {
	var blocks []state.NamedBlock
	err := n.Ledger.view(func(tx *ledgerTx) (err error) { blocks, err = tx.tx.Blocks(n.Record); return err })
	if err != nil {
		return 0, false
	}
	for _, b := range blocks {
		if left, waits := n.waitLeft(b.BlockRecord, boot, mono); !waits || left <= 0 {
			continue
		}
		left, _ := n.waitLeft(b.BlockRecord, n.Boottime(), n.Monotonic())
		if !ok || left < next {
			next, ok = left, true
		}
	}
	return next, ok
}

// Clean moves each Cleaning block on: to Quarantined past its deadline,
// or to Cooling once its relay's epoch has ended, no socket holds its
// ports and, for a confirmed epoch, a quiet window has passed, with the
// inbound packets of its media range as the base.
func (n *Node) Clean(ctx context.Context) error {
	var ready, late []string
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		all, err := tx.tx.Blocks(n.Record)
		if err != nil {
			return err
		}
		for _, b := range all {
			if b.State != "Cleaning" {
				continue
			}
			if b.StateBootID != n.BootID {
				b.StateBootID, b.StateBoottime = n.BootID, n.Boottime()
				if err := tx.tx.ChangeBlock(n.Record, b.Name, func(r *state.BlockRecord) error {
					r.StateBootID, r.StateBoottime = b.StateBootID, b.StateBoottime
					return nil
				}); err != nil {
					return err
				}
			}
			switch {
			case time.Duration(n.Boottime()-b.StateBoottime) > CleaningDeadline:
				late = append(late, b.Name)
			case b.Epoch == (ids.EpochID{}):
				ready = append(ready, b.Name)
			default:
				e, _, err := tx.tx.Epoch(n.Record, b.Epoch)
				if err != nil {
					return err
				}
				if e.End != "" && n.cleared(b.Epoch, e) {
					ready = append(ready, b.Name)
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, block := range late {
		errs = append(errs, n.quarantine(ctx, block, "Cleaning", "CleaningDeadline"))
	}
	for _, block := range ready {
		errs = append(errs, n.cool(ctx, block))
	}
	return errors.Join(errs...)
}

// cool moves Cleaning block to Cooling once no socket holds its ports,
// and for a confirmed epoch once its media counter read the same for
// QuietWindow and the time rule's wait has passed. A live socket there,
// or another count of the counter in the window (design L711), is
// conflicting evidence, except a socket on the gateIngress of a block
// never authorized, whose relay may stop after Unprepare (L773): that
// one is waited for.
func (n *Node) cool(ctx context.Context, block string) error {
	var b endpoint.Block
	var confirmed ids.EpochID // the block's epoch, if confirmed
	authorized := false
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		r, _, err := tx.tx.Block(n.Record, block)
		if err != nil {
			return err
		}
		authorized = r.Epoch != (ids.EpochID{})
		if authorized {
			e, _, err := tx.tx.Epoch(n.Record, r.Epoch)
			if err != nil {
				return err
			}
			if e.Confirmed {
				confirmed = r.Epoch
			}
		}
		b, err = n.blockOf(tx.tx, block)
		return err
	})
	if err != nil {
		return err
	}
	media, gate, backend, err := n.scans(ctx, b)
	if err != nil {
		return err
	}
	switch {
	case len(media.Live) > 0 || len(backend.Live) > 0 || authorized && len(gate.Live) > 0:
		return n.quarantine(ctx, block, "Cleaning", "CleaningEvidenceConflict")
	case !media.Complete || !gate.Complete || !backend.Complete || len(gate.Live) > 0:
		return nil
	}
	c, err := n.Media(ctx, block)
	if err != nil {
		return fmt.Errorf("media counter of %s: %w", block, err)
	}
	if confirmed != (ids.EpochID{}) {
		ask, _ := n.evidence(confirmed)
		passed, err := n.quiet(ctx, block, confirmed, c, ask.floor)
		if err != nil || !passed {
			return err
		}
	}
	var epoch ids.EpochID
	err = n.commitBlockState(ctx, block, func(tx *ledgerTx, r state.BlockRecord) (string, error) {
		if r.State != "Cleaning" {
			return r.State, nil
		}
		epoch = r.Epoch
		return "Cooling", tx.tx.ChangeBlock(n.Record, block, func(r *state.BlockRecord) error {
			r.CoolingBase, r.CoolingCounter, r.CoolingTable = c.Packets, c.Handle, c.Table
			r.QuietBootID, r.QuietBoottime = "", 0
			return nil
		})
	})
	// The nonce matches the move with the executor's read.
	if ask, ok := n.evidence(epoch); err == nil && ok {
		_ = n.Events.Record("cleaning-evidence", map[string]string{"block": block, "epoch": epoch.String(), "nonce": ask.nonce.String()})
	}
	return err
}

// errQuietMoved marks another read of the media counter in a quiet window.
var errQuietMoved = errors.New("media counter moved in the quiet window")

// quiet starts the quiet window of Cleaning block, of confirmed epoch, at
// read c, unless one started in this boot, and returns whether it has
// passed, which also needs CLOCK_MONOTONIC at floor. Another count in the
// window quarantines the block (design L711); a counter or table made
// again, with a new handle, starts it again, as does a new boot. The
// window is kept in the block's record, so that a restart keeps it.
func (n *Node) quiet(ctx context.Context, block string, epoch ids.EpochID, c MediaCount, floor int64) (bool, error) {
	passed := false
	restart := ""                  // why a window started again
	var started *state.BlockRecord // the block of a window that started
	var base uint64                // the base of a read that moved
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		return tx.tx.ChangeBlock(n.Record, block, func(r *state.BlockRecord) error {
			switch {
			case r.State != "Cleaning" || r.Epoch != epoch:
				return nil
			case r.QuietBootID != n.BootID || r.CoolingCounter != c.Handle || r.CoolingTable != c.Table:
				switch r.QuietBootID {
				case "": // the first window
				case n.BootID:
					restart = "counter"
				default:
					restart = "boot"
				}
				if r.QuietBootID != n.BootID {
					r.QuietFloor = 0 // CLOCK_MONOTONIC starts again with the boot
				}
				r.QuietBootID, r.QuietBoottime = n.BootID, n.Boottime()
				r.CoolingBase, r.CoolingCounter, r.CoolingTable = c.Packets, c.Handle, c.Table
				started = r
			case r.CoolingBase != c.Packets:
				base = r.CoolingBase
				return errQuietMoved
			}
			r.QuietFloor = max(r.QuietFloor, floor)
			passed = time.Duration(n.Boottime()-r.QuietBoottime) >= QuietWindow && n.Monotonic() >= r.QuietFloor
			return nil
		})
	})
	if errors.Is(err, errQuietMoved) {
		_ = n.Events.Record("quiet-moved", map[string]any{"block": block, "epoch": epoch.String(), "base": base, "read": c.Packets})
		return false, n.quarantine(ctx, block, "Cleaning", "CleaningEvidenceConflict")
	}
	if err == nil && started != nil {
		_ = n.Events.Record("quiet-window", map[string]any{"block": block, "epoch": epoch.String(), "start": started.QuietBoottime,
			"floor": started.QuietFloor, "base": started.CoolingBase, "handle": started.CoolingCounter, "table": started.CoolingTable,
			"restart": cmp.Or(restart, "first")})
	}
	if err == nil && restart != "" {
		metrics.QuietWindowRestarts.WithLabelValues(restart).Inc()
	}
	return passed, err
}

// CoolingTime is how long a block cools before it is offered again.
const CoolingTime = 30 * time.Second

// FinishCooling offers again, through a relaxation, each block without
// a holder that cooled for CoolingTime in this boot with no inbound
// media packets since its base. Packets since, a counter below the base
// or under another handle, Unregistered or Recreated put the block in
// Quarantined instead (design L712, L713, L715, L755). A block cooling
// since an earlier boot starts cooling again. A relaxation to Available confirmed
// after its answer was lost, of a cooled or an added block, is completed
// first; no other begins while it is open.
func (n *Node) FinishCooling(ctx context.Context) error {
	var cooled []state.NamedBlock
	var confirmed *reconcile.Intent
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		open, err := tx.Intents()
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(open, func(in reconcile.Intent) bool {
			return !in.Abandoned && in.State == reconcile.Confirmed && in.Body.ToState == "Available"
		}); i >= 0 {
			confirmed = &open[i]
			return nil
		}
		all, err := tx.tx.Blocks(n.Record)
		if err != nil {
			return err
		}
		for _, b := range all {
			switch {
			case b.State != "Cooling":
			case b.StateBootID != n.BootID:
				// Cooling starts again in a new boot, from a base of 0: the
				// counters are this boot's (design L721). Their handles
				// stay 0 while the table is not there yet.
				c, rerr := n.Media(ctx, b.Name)
				if rerr != nil {
					c = MediaCount{}
				}
				err := tx.tx.ChangeBlock(n.Record, b.Name, func(r *state.BlockRecord) error {
					r.StateBootID, r.StateBoottime, r.CoolingBase = n.BootID, n.Boottime(), 0
					r.CoolingCounter, r.CoolingTable = c.Handle, c.Table
					return nil
				})
				if err != nil {
					return err
				}
			case b.ClaimUID == "" && time.Duration(n.Boottime()-b.StateBoottime) >= CoolingTime:
				cooled = append(cooled, b)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if confirmed != nil {
		return n.complete(ctx, *confirmed)
	}
	var errs []error
	for _, b := range cooled {
		errs = append(errs, n.offer(ctx, b))
	}
	return errors.Join(errs...)
}

// errCounterMoved marks a media counter that moved from its base.
var errCounterMoved = errors.New("media counter moved")

// errRetires marks a cooled block its record retires.
var errRetires = errors.New("retired by its record")

// errRelayEpochGone marks an epoch whose RelayEpoch does not exist.
var errRelayEpochGone = errors.New("its RelayEpoch does not exist")

// quarantineUnregistered quarantines Cooling block b if its epoch is
// Unregistered or Recreated, and reports whether it did. For any other
// epoch that was ready to register and has no token, it first reads the
// RelayEpoch, and fails if it cannot. A registration found only then has no
// cleaning evidence and counts too. Any other epoch without a token was never
// a candidate, marked or not: voip-controller names only Registrable ones.
func (n *Node) quarantineUnregistered(ctx context.Context, name string, b state.BlockRecord) (bool, error) {
	var e state.Epoch
	err := n.Ledger.view(func(tx *ledgerTx) (err error) { e, _, err = tx.tx.Epoch(n.Record, b.Epoch); return err })
	if err != nil {
		return false, err
	}
	unregistered := e.RegisteredToken == state.Unregistered || e.Recreated
	if !unregistered && e.RegisteredToken == "" && e.ReadyToRegister {
		k, err := n.readKamailio(ctx, b.Epoch, e)
		// state.db takes a mark here, but no token.
		if err == nil && k.Candidate {
			err = n.registered(ctx, b.Epoch, k)
		}
		if err != nil {
			return false, fmt.Errorf("cooled block %s: %w", name, err)
		}
		unregistered = k.Candidate || k.Registered
	}
	if !unregistered {
		return false, nil
	}
	return true, n.quarantine(ctx, name, "Cooling", "KamailioDistrusted")
}

// readKamailio reads what Kamailio's executor wrote to the RelayEpoch of
// ended epoch e, within TAPI. A phase there that is not Ended is behind
// state.db.
func (n *Node) readKamailio(ctx context.Context, epoch ids.EpochID, e state.Epoch) (v1alpha1.RelayKamailioStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	defer cancel()
	for _, name := range n.relayEpochNames(e, epoch) {
		re, err := n.RelayEpochs.Get(ctx, name)
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return v1alpha1.RelayKamailioStatus{}, fmt.Errorf("%w: RelayEpoch %s: %w", reconcile.ErrRetry, name, err)
		case re.Spec.Epoch != epoch.String():
		case re.Status.Node.Phase != "Ended":
			return v1alpha1.RelayKamailioStatus{}, fmt.Errorf("%w: RelayEpoch %s is %s", reconcile.ErrRetry, name, re.Status.Node.Phase)
		default:
			return re.Status.Kamailio, nil
		}
	}
	return v1alpha1.RelayKamailioStatus{}, errRelayEpochGone
}

// offer moves cooled block b to Available, to Quarantined when it is
// Unregistered or Recreated or its counter moved, or to Retired when the base read
// under the external lock retires it (design L699). It stays Cooling while
// its RelayEpoch cannot be read. The last read of the counter before the
// CAS is under the external lock, recorded in a cooling-read event.
func (n *Node) offer(ctx context.Context, b state.NamedBlock) error {
	done, err := n.quarantineUnregistered(ctx, b.Name, b.BlockRecord)
	if errors.Is(err, errRelayEpochGone) {
		// Only a retirement takes it out of Cooling, and not as a clean one.
		eo, rerr := n.readRecord(ctx)
		if rerr == nil && retires(eo, b.Name) {
			return n.retire(ctx, b.Name, "Cooling", false)
		}
		return errors.Join(err, rerr)
	}
	if err != nil || done {
		return err
	}
	reason, err := n.moved(ctx, b)
	if err != nil {
		return err
	}
	if reason != "" {
		return n.quarantine(ctx, b.Name, "Cooling", reason)
	}
	var read time.Time
	in, err := n.Reconcile.Relax(ctx, reconcile.CoolingToAvailable, reconcile.Body{Block: b.Name, ToState: "Available"}, func(base *v1alpha1.EndpointOwnership) (err error) {
		if reason, err = n.moved(ctx, b); err != nil {
			return err
		}
		read = time.Now()
		// Its time and the cas event's bound the window to the CAS.
		_ = n.Events.Record("cooling-read", map[string]string{"block": b.Name, "moved": reason})
		if reason != "" {
			return errCounterMoved
		}
		if retires(base, b.Name) {
			return errRetires
		}
		return nil
	})
	if errors.Is(err, errCounterMoved) {
		return n.quarantine(ctx, b.Name, "Cooling", reason)
	}
	if errors.Is(err, errRetires) {
		return n.retire(ctx, b.Name, "Cooling", true)
	}
	if err != nil {
		return err
	}
	metrics.CoolingReadToCASSeconds.Observe(time.Since(read).Seconds())
	return n.commitOffer(ctx, in)
}

// commitOffer commits relaxation in, whose CAS took effect: its cooled
// block is Available, without an epoch or a counter base. A SIGTERM now
// still commits it (decision 8, T_post). If the block is not Cooling or has
// a holder, it stays as it is and the intent is abandoned.
func (n *Node) commitOffer(ctx context.Context, in reconcile.Intent) error {
	block := in.Body.Block
	var refused error
	err := n.commitBlockState(context.WithoutCancel(ctx), block, func(tx *ledgerTx, b state.BlockRecord) (string, error) {
		if b.State != "Cooling" || b.ClaimUID != "" {
			refused = fmt.Errorf("block %s is %s, held by %q: not offered", block, b.State, b.ClaimUID)
			return b.State, tx.Abandon(in.TxnID)
		}
		err := tx.tx.ChangeBlock(n.Record, block, func(r *state.BlockRecord) error {
			r.Epoch, r.CoolingBase, r.CoolingCounter, r.CoolingTable = ids.EpochID{}, 0, 0, 0
			return nil
		})
		if err != nil {
			return "", err
		}
		return "Available", n.Reconcile.Commit(tx, in.TxnID)
	})
	return cmp.Or(err, refused)
}

// moved reads the media counter of cooling block b and returns why b
// goes to Quarantined, or "" while the counter is at its base. A table or
// counter made again since a base that was read has a new handle.
func (n *Node) moved(ctx context.Context, b state.NamedBlock) (string, error) {
	c, err := n.Media(ctx, b.Name)
	switch {
	case err != nil:
		return "", fmt.Errorf("media counter of %s: %w", b.Name, err)
	case b.CoolingTable != 0 && (c.Table != b.CoolingTable || c.Handle != b.CoolingCounter):
		// The block keeps the base's handles; the log has the new ones.
		_ = n.Events.Record("counter-reset", map[string]any{"block": b.Name, "table": c.Table, "counter": c.Handle})
		return "CounterReset", nil
	case c.Packets > b.CoolingBase:
		return "CoolingInbound", nil
	case c.Packets < b.CoolingBase:
		return "CounterReset", nil
	}
	return "", nil
}
