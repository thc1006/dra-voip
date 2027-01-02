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
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// isolated is the BlockQuarantine reason of each row that isolates; row
// 7 does so as it initializes.
var isolated = map[int]string{3: "ForeignMachine", 7: "TransferInit", 9: "LocalStateUntrusted", 10: "DuplicateIdentity", 13: "LocalStateStale"}

// unreadError is a walk for the holders to kill that could not read
// every process. It is ErrRetry.
type unreadError struct{ err error }

func (e *unreadError) Error() string   { return "not every process could be read: " + e.err.Error() }
func (e *unreadError) Unwrap() []error { return []error{reconcile.ErrRetry, e.err} }

// onlyUnread reports whether err is made of unreadErrors alone.
func onlyUnread(err error) bool {
	if _, ok := err.(*unreadError); ok {
		return true
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return false
	}
	for _, e := range joined.Unwrap() {
		if !onlyUnread(e) {
			return false
		}
	}
	return true
}

// isolate is rows 3, 9, 10 and 13 of the reconcile table (design L418,
// L428 to L432), and part of row 7: the local state is not to be trusted,
// so each block of blocks moves to Quarantined in state.db only, nothing
// synced, with a BlockQuarantine each, and each relay on them is killed,
// whatever the commit returns. A quarantine of the block that was not
// stored is stored with it, as an event of its own. A record or block
// state.db does not hold is added, Quarantined. A Retired block keeps its
// state, and one that only eo's status lists is added so.
func (n *Node) isolate(ctx context.Context, eo *v1alpha1.EndpointOwnership, blocks []endpoint.Block, row int) error {
	var events []ids.EventID
	var moved []string // the blocks, whose records were from
	var from []state.BlockRecord
	var at int64
	err := n.Ledger.update(ctx, func(tx *ledgerTx) error {
		events, moved, from = nil, nil, nil
		at = n.Boottime()
		if err := n.ensure(tx, eo); err != nil {
			return err
		}
		open, err := tx.Intents()
		if err != nil {
			return err
		}
		for _, blk := range blocks {
			name := endpoint.DeviceName(blk)
			// A relaxation of the block not committed yet is abandoned
			// first (design L377); an earlier boot's AuthorizeStart keeps
			// its epoch, as at start (design L380).
			for _, in := range open {
				if in.Abandoned || in.Body.Block != name {
					continue
				}
				if in.Kind == reconcile.AuthorizeStart && in.Body.CallerBootID != n.BootID {
					if err := n.addEpoch(tx, in.Body); err != nil {
						return err
					}
				}
				if err := tx.Abandon(in.TxnID); err != nil {
					return err
				}
			}
			b, ok, err := tx.tx.Block(n.Record, name)
			before := b
			listed := slices.IndexFunc(eo.Status.RetiredBlocks, func(r v1alpha1.RetiredBlock) bool { return r.Name == name })
			switch {
			case err != nil:
				return err
			case !ok && listed >= 0:
				if err := tx.tx.AddBlock(n.Record, n.retired(blk, eo.Status.RetiredBlocks[listed].Clean)); err != nil {
					return err
				}
				continue
			case !ok:
				// Recorded as Quarantined already: state.db lost its state.
				b = n.available(blk)
				b.State, b.StateBootID, b.StateBoottime = "Quarantined", n.BootID, at
				err = tx.tx.AddBlock(n.Record, b)
			case b.State != "Quarantined" && b.State != "Retired":
				err = tx.tx.ChangeBlock(n.Record, name, func(b *state.BlockRecord) error {
					b.State, b.StateBootID, b.StateBoottime = "Quarantined", n.BootID, at
					return nil
				})
			default:
				continue
			}
			if err != nil {
				return err
			}
			n.mu.Lock()
			kept := n.unstored[name]
			n.mu.Unlock()
			// The row's event is the last one, whose reason the metrics show.
			for _, reason := range slices.Compact([]string{cmp.Or(kept, isolated[row]), isolated[row]}) {
				var event ids.EventID
				rand.Read(event[:])
				e := state.Event{Block: name, Reason: reason, BlockState: b.State, Epoch: b.Epoch, ObservedAt: time.Now().UnixNano()}
				if err := tx.tx.AddEvent(n.Record, event, e); err != nil {
					return err
				}
				events = append(events, event)
			}
			moved, from = append(moved, name), append(from, before)
		}
		return nil
	})
	if err != nil {
		n.Ledger.refused.Store(true) // also when a step of it failed
		return errors.Join(err, n.killHolders(ctx, eo, blocks))
	}
	n.mu.Lock()
	kept := len(n.unstored)
	for _, block := range moved {
		delete(n.unstored, block)
	}
	if len(n.unstored) < kept {
		n.noteUnstored()
	}
	n.mu.Unlock()
	for _, b := range from {
		n.observeStateTime(b, "Quarantined", at)
	}
	errs := []error{n.killHolders(ctx, eo, blocks)}
	for i, block := range moved {
		_ = n.Events.Record("block-state", map[string]string{"block": block, "from": from[i].State, "to": "Quarantined"})
	}
	for _, event := range events {
		errs = append(errs, n.blockQuarantine(ctx, event))
	}
	return errors.Join(errs...)
}

// ensure creates the record, of the incarnation of eo's last owner, if
// state.db does not hold it. A record of another incarnation that acked no
// generation takes that owner's, and its open intents are abandoned, unless
// the archive has that incarnation or a later one, or that owner is older
// and did not initialize the record. While no generation is acked, each
// owner's retired Claim UIDs are stored too.
func (n *Node) ensure(tx *ledgerTx, eo *v1alpha1.EndpointOwnership) error {
	inc := uint64(eo.Spec.Owners[len(eo.Spec.Owners)-1].Incarnation)
	g, ok, err := tx.gen()
	older := len(eo.Spec.Owners) > 1 && uint64(eo.Status.WriterIncarnation) < inc && inc < g.Incarnation
	switch {
	case err != nil || ok && g.AckedGen > 0:
		return err
	case !ok:
		if err := tx.tx.CreateRecord(n.Record, state.Gen{Incarnation: inc, FirstSeq: 1, NextSeq: 1}); err != nil {
			return err
		}
	case g.Incarnation != inc && !older && !tx.tx.Archived(n.Record, inc):
		open, err := tx.Intents()
		for _, in := range open {
			err = errors.Join(err, tx.Abandon(in.TxnID))
		}
		if err = errors.Join(err, tx.tx.SetIncarnation(n.Record, inc)); err != nil {
			return err
		}
	}
	return n.addOwnersRetired(tx, eo)
}

// retired is b as a block record Retired before, clean or not.
func (n *Node) retired(b endpoint.Block, clean bool) state.BlockRecord {
	r := n.available(b)
	r.State, r.RetiredFrom, r.RetiredClean = "Retired", "Quarantined", clean
	if clean {
		r.RetiredFrom = "Available"
	}
	return r
}

// podUIDs are the Pods the cgroup of process pid names.
var podUIDs = func(pid int) ([]string, error) {
	cg, err := proc.ReadCgroup(pid)
	return proc.PodUIDsInCgroup(cg), err
}

// gateAddrs returns the gateIngress addresses of blocks and of every entry of
// eo, as a relay may run on the port of one that does not parse.
func gateAddrs(eo *v1alpha1.EndpointOwnership, blocks []endpoint.Block) []netip.AddrPort {
	var out []netip.AddrPort
	for _, b := range blocks {
		out = append(out, netip.AddrPortFrom(b.GateIngress.BindIP, b.GateIngress.Port))
	}
	ip, err := netip.ParseAddr(eo.Spec.LocalIP)
	if err != nil {
		return out // the CRD admits none
	}
	for _, e := range eo.Spec.Blocks {
		if gate := netip.AddrPortFrom(ip, uint16(e.GateIngress.Port)); !slices.Contains(out, gate) {
			out = append(out, gate)
		}
	}
	return out
}

// killHolders kills, with SIGKILL, each process that holds gateIngress of
// a block of blocks or an entry of eo and passes the caller check for the
// one Pod its cgroup names, as a relay does; it does not need state.db
// (design L438). Any other holder is only logged. The socket scans run at
// the same time and have 5 s, also once ctx has ended; when one fails or is
// incomplete, the holders they show are killed all the same.
func (n *Node) killHolders(ctx context.Context, eo *v1alpha1.EndpointOwnership, blocks []endpoint.Block) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	all := gateAddrs(eo, blocks)
	scans, errs := make([]sockdiag.Scan, len(all)), make([]error, len(all))
	var wg sync.WaitGroup
	for i, gate := range all {
		wg.Go(func() {
			s, err := n.occupied(ctx, gate.Addr(), sockdiag.UDP, gate.Port(), gate.Port())
			if err == nil && !s.Complete {
				err = fmt.Errorf("%w: socket scan incomplete", reconcile.ErrRetry)
			}
			if err != nil {
				errs[i] = fmt.Errorf("holders of %s: %w", gate, err)
			}
			scans[i] = s
		})
	}
	wg.Wait()
	var inodes []uint64
	for _, s := range scans {
		for _, l := range s.Live {
			inodes = append(inodes, l.Inode)
		}
	}
	// A walk that lists no process is tried again. Holders found by a
	// walk that could not read every process are killed; the others are
	// only warned about (design L438).
	owners, walkErr := socketOwners(inodes)
	switch {
	case owners == nil && walkErr != nil:
		walkErr = fmt.Errorf("%w: %w", reconcile.ErrRetry, walkErr)
	case walkErr != nil:
		walkErr = &unreadError{walkErr}
	}
	errs = append(errs, walkErr)
	pids := map[int]bool{}
	for _, held := range owners {
		for _, o := range held {
			pids[o.pid] = true
		}
	}
	for pid := range pids {
		errs = append(errs, n.killHolder(pid))
	}
	return errors.Join(errs...)
}

// killHolder kills process pid if it is a relay.
func (n *Node) killHolder(pid int) error {
	pidfd, err := proc.PidfdOpen(pid)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(pidfd) }()
	uids, err := podUIDs(pid)
	if err == nil && len(uids) == 1 {
		_, err = n.Caller(pidfd, pid, uids[0])
	}
	if err != nil || len(uids) != 1 {
		slog.Warn("a process that is not a relay holds a block's gateIngress; it is not killed", "pid", pid, "pods", uids, "err", err)
		return nil
	}
	return proc.SendKill(pidfd)
}

// isolation is the row 3, 9, 10 or 13 that d isolates for, also below
// row 4, or 0.
func isolation(d reconcile.Decision) int {
	row := d.Row
	if row == 4 && len(d.Under4) == 1 {
		row = d.Under4[0]
	}
	if isolated[row] == "" {
		return 0
	}
	return row
}

// isolateRow isolates every block of record eo for d, with a conflict for
// rows 3, 9 and 10; below row 4 the conflicts are there already. Row 13
// drops the note of a lost commit. An entry that does not parse is an
// error once the other blocks are isolated.
func (n *Node) isolateRow(ctx context.Context, eo *v1alpha1.EndpointOwnership, d reconcile.Decision) error {
	blocks, bad := n.toIsolate(eo)
	row := isolation(d)
	incarnation := eo.Spec.Owners[len(eo.Spec.Owners)-1].Incarnation
	err := n.isolate(ctx, eo, blocks, row)
	unread := err != nil && onlyUnread(err)
	switch {
	case unread && (d.Row == 4 || row == 13):
		// Row 13 keeps its note of a lost commit, so that a later start
		// isolates again.
		slog.Warn("isolated, but not every holder of the blocks' ports could be read", "record", n.Record, "row", row, "err", err)
		return bad
	case d.Row == 4:
		return errors.Join(bad, err)
	case row == 13:
		if err := errors.Join(bad, err); err != nil {
			return err
		}
		return n.dropLostCommit()
	case err != nil && !unread:
		return errors.Join(bad, err)
	}
	// Row 9 is not judged again below row 4, so a holder that could not
	// be read does not hold back its conflict.
	return errors.Join(bad, err, n.addConflict(ctx, incarnation, isolated[row]))
}

// addRefusal adds row 3's conflict to record eo, unless this start
// isolated the record's blocks, a start of this boot added one for the
// same last owner, and the record still holds that ForeignMachine conflict
// of this machine and boot, acknowledged or not. A note in the run
// directory names that owner.
func (n *Node) addRefusal(ctx context.Context, eo *v1alpha1.EndpointOwnership, isolatedNow bool) error {
	o := eo.Spec.Owners[len(eo.Spec.Owners)-1]
	if n.Ledger.Mirror == "" {
		return n.addConflict(ctx, o.Incarnation, isolated[3])
	}
	note := filepath.Join(n.Ledger.Mirror, eo.Name+".refused")
	line := fmt.Sprintf("v1 %s %d\n", o.MachineUUID, o.Incarnation)
	b, err := os.ReadFile(note)
	if isolatedNow && err == nil && string(b) == line && slices.ContainsFunc(eo.Status.Conflicts, func(c v1alpha1.Conflict) bool {
		return c.MachineUUID == n.Reconcile.MachineUUID && c.BootNonce == n.Reconcile.BootNonce.String() && c.Reason == isolated[3]
	}) {
		return nil
	}
	if err := n.addConflict(ctx, o.Incarnation, isolated[3]); err != nil {
		return err
	}
	return os.WriteFile(note, []byte(line), 0o600)
}

// addConflict appends a conflict of this machine and boot for reason to
// the record, unless an unacked one of the same is there (design L436) or
// the record was transferred since it was judged at owner incarnation.
func (n *Node) addConflict(ctx context.Context, incarnation int64, reason string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*reconcile.TAPI)
	defer cancel()
	eo, _, err := n.Reconcile.External.Get(ctx, n.Record)
	if err != nil {
		return fmt.Errorf("%w: read record %s: %w", reconcile.ErrRetry, n.Record, err)
	}
	if o := eo.Spec.Owners; len(o) == 0 || o[len(o)-1].Incarnation != incarnation {
		slog.Warn("conflict not added: the record changed owner since it was judged", "record", n.Record, "reason", reason)
		return nil
	}
	c := v1alpha1.Conflict{NodeName: n.NodeName, MachineUUID: n.Reconcile.MachineUUID, BootNonce: n.Reconcile.BootNonce.String(),
		Reason: reason, At: time.Now().UTC().Format(time.RFC3339)}
	all := eo.Status.Conflicts
	unacked := all[min(max(eo.Spec.ConflictAck, 0), int64(len(all))):]
	if slices.ContainsFunc(unacked, func(u v1alpha1.Conflict) bool {
		return u.MachineUUID == c.MachineUUID && u.BootNonce == c.BootNonce && u.Reason == c.Reason
	}) {
		return nil
	}
	out := eo.DeepCopy()
	out.Status.Conflicts = append(out.Status.Conflicts, c)
	if _, err := n.Reconcile.External.UpdateStatus(ctx, out, eo.ResourceVersion); err != nil {
		return fmt.Errorf("%w: conflict: %w", reconcile.ErrRetry, err)
	}
	return nil
}
