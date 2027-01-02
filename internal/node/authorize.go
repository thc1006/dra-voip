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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// claimSocket answers the requests on the socket of claim uid.
type claimSocket struct {
	n   *Node
	uid string
}

// view runs f in one read-only state.db transaction, which writes nothing.
// It takes the local lock only to stop the ledger at a value that does not
// open, also while writes are frozen.
func (l *Ledger) view(f func(*ledgerTx) error) error {
	err := state.View(l.DB, func(tx *state.LocalTx) error { return f(&ledgerTx{l, tx}) })
	if _, ok := errors.AsType[*state.ValueError](err); !ok {
		return err
	}
	_, release, lerr := locks.Acquire(context.Background(), locks.Local, localLock, 0)
	if lerr != nil {
		return errors.Join(err, lerr)
	}
	defer release()
	if l.stopped == nil {
		l.stopIfDamaged(err)
	}
	return err
}

// CheckCaller refuses, before any op and in a read-only transaction, a
// caller that is not the relay of the Pod holding the claim's block, so
// that a refused caller writes nothing. A claim that holds no block, or a
// read that fails, is left to the op.
func (s claimSocket) CheckCaller(c authority.Caller) error {
	var b state.BlockRecord
	err := s.n.Ledger.view(func(tx *ledgerTx) error {
		g, ok, err := tx.tx.Claim(state.Granted, s.uid)
		if err != nil || !ok {
			return err
		}
		b, _, err = tx.tx.Block(s.n.Record, g.Block)
		return err
	})
	if err != nil || b.ClaimUID != s.uid {
		return nil
	}
	_, err = s.n.Caller(c.Pidfd, c.PID, b.PodUID)
	return err
}

func (s claimSocket) AuthorizeStart(ctx context.Context, c authority.Caller, v int) authority.Reply {
	r := s.n.authorize(ctx, s.uid, c, v)
	_ = s.n.Events.Record("authorize-result", map[string]string{"claim": s.uid, "result": r.Result, "epoch": r.Epoch, "detail": r.Detail})
	return r
}

// ConfirmStart moves the block of the caller's epoch from Starting to
// Serving and confirms the epoch, in one local transaction before the
// reply (design L273 to L281). The caller of a confirmed epoch gets OK
// again, whatever its block's state and holder are by then.
func (s claimSocket) ConfirmStart(ctx context.Context, c authority.Caller, epoch string) authority.Reply {
	id, e, r := s.n.callerEpoch(s.uid, c, authority.OpConfirmStart, epoch)
	if r.Result != authority.OK {
		return r
	}
	if err := fault.Point(fault.ConfirmBeforeWrite); err != nil {
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	err := s.n.commitBlockState(ctx, e.Block, func(tx *ledgerTx, b state.BlockRecord) (string, error) {
		// The request may have waited for the local lock.
		if r := s.n.sameCaller(c, e); r.Result != authority.OK {
			return "", refusal{r}
		}
		stored, _, err := tx.tx.Epoch(s.n.Record, id)
		if err != nil {
			return "", err
		}
		_, revoked, err := tx.tx.Claim(state.Revoked, s.uid)
		switch {
		case err != nil:
			return "", err
		case stored.Confirmed:
			return b.State, nil
		case revoked || b.ClaimUID != s.uid:
			return "", refusal{authority.Reply{Result: authority.Revoked, Detail: "the claim was unprepared"}}
		case b.Epoch != id || b.State != "Starting":
			return "", refusal{authority.Reply{Result: authority.NotPrepared, Detail: "block " + e.Block + " is " + b.State}}
		}
		err = tx.tx.ChangeEpoch(s.n.Record, id, func(e *state.Epoch) error {
			e.Confirmed, e.ConfirmedBoottime = true, s.n.Boottime()
			return nil
		})
		if err != nil {
			return "", err
		}
		return "Serving", s.n.Reconcile.Tighten(tx, reconcile.Change{Block: e.Block, ToState: "Serving", ClaimUID: s.uid, Reason: "ConfirmStart"})
	})
	var ref refusal
	if errors.As(err, &ref) {
		return ref.Reply
	}
	if err != nil {
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	return authority.Reply{Result: authority.OK}
}

// ReadyToRegister records that the caller's epoch may be registered in
// Kamailio, once ackedGen covers the tightening of its ConfirmStart
// (design L505). An epoch that drains gets OK with no write.
func (s claimSocket) ReadyToRegister(ctx context.Context, c authority.Caller, epoch string) authority.Reply {
	id, e, r := s.n.callerEpoch(s.uid, c, authority.OpReadyToRegister, epoch)
	if r.Result != authority.OK {
		return r
	}
	var due bool
	var gen uint64
	err := s.n.Ledger.view(func(tx *ledgerTx) (err error) {
		if due, err = s.n.registrable(tx, id, e.Block); err != nil || !due {
			return err
		}
		// localGen covers the confirm, which committed before.
		gen, _, err = tx.Gens()
		return err
	})
	if err == nil && due {
		err = s.n.waitSynced(ctx, gen)
	}
	var marked bool
	if err == nil && due {
		err = s.n.Ledger.update(ctx, func(tx *ledgerTx) error {
			if r := s.n.sameCaller(c, e); r.Result != authority.OK {
				return refusal{r}
			}
			if due, err := s.n.registrable(tx, id, e.Block); err != nil || !due {
				return err
			}
			marked = true
			return tx.tx.ChangeEpoch(s.n.Record, id, func(e *state.Epoch) error {
				e.ReadyToRegister = true
				return nil
			})
		})
	}
	var ref refusal
	if errors.As(err, &ref) {
		return ref.Reply
	}
	if err != nil {
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	if marked {
		_ = s.n.Events.Record("epoch-ready", map[string]string{"claim": s.uid, "epoch": epoch, "block": e.Block})
	}
	return authority.Reply{Result: authority.OK}
}

// registrable reports whether epoch id is still to be marked ready:
// neither marked nor draining. An unprepared claim, or a block not
// Serving under the epoch, refuses it.
func (n *Node) registrable(tx *ledgerTx, id ids.EpochID, block string) (bool, error) {
	e, _, err := tx.tx.Epoch(n.Record, id)
	if err != nil {
		return false, err
	}
	b, _, err := tx.tx.Block(n.Record, block)
	if err != nil || e.ReadyToRegister || e.Draining.Source != "" {
		return false, err
	}
	_, revoked, err := tx.tx.Claim(state.Revoked, e.ClaimUID)
	switch {
	case err != nil:
		return false, err
	case revoked || b.ClaimUID != e.ClaimUID:
		return false, refusal{authority.Reply{Result: authority.Revoked, Detail: "the claim was unprepared"}}
	case b.Epoch != id || b.State != "Serving":
		return false, refusal{authority.Reply{Result: authority.NotPrepared, Detail: "block " + block + " is " + b.State}}
	}
	return true, nil
}

// registerWait bounds ReadyToRegister's wait for a sync: two periodic rounds.
const registerWait = 2 * reconcile.Period

// waitSynced waits until ackedGen is at least gen.
func (n *Node) waitSynced(ctx context.Context, gen uint64) error {
	ctx, cancel := context.WithTimeout(ctx, registerWait)
	defer cancel()
	for {
		var acked uint64
		if err := n.Ledger.view(func(tx *ledgerTx) (err error) { _, acked, err = tx.Gens(); return err }); err != nil {
			return err
		}
		if acked >= gen {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("generation %d is not synced yet", gen)
		case <-n.Reconcile.Clock.After(requestPoll):
		}
	}
}

// ReportDraining moves the block of the caller's epoch from Serving to
// Draining and records when, in one local transaction before the reply
// (decision 1). Draining already, it gets OK again with no write; a holder
// cleared by Unprepare does not refuse it.
func (s claimSocket) ReportDraining(ctx context.Context, c authority.Caller, epoch string) authority.Reply {
	id, e, r := s.n.callerEpoch(s.uid, c, authority.OpReportDraining, epoch)
	if r.Result != authority.OK {
		return r
	}
	err := s.n.commitBlockState(ctx, e.Block, func(tx *ledgerTx, b state.BlockRecord) (string, error) {
		if r := s.n.sameCaller(c, e); r.Result != authority.OK {
			return "", refusal{r}
		}
		switch {
		case b.Epoch == id && b.State == "Draining":
			return b.State, nil
		case b.Epoch != id || b.State != "Serving":
			return "", refusal{authority.Reply{Result: authority.NotPrepared, Detail: "block " + e.Block + " is " + b.State}}
		}
		err := tx.tx.ChangeEpoch(s.n.Record, id, func(e *state.Epoch) error {
			e.Draining = state.Draining{Boottime: s.n.Boottime(), Source: "ReportDraining"}
			return nil
		})
		if err != nil {
			return "", err
		}
		return "Draining", s.n.Reconcile.Tighten(tx, reconcile.Change{Block: e.Block, ToState: "Draining", ClaimUID: s.uid, Reason: "ReportDraining"})
	})
	var ref refusal
	if errors.As(err, &ref) {
		return ref.Reply
	}
	if err != nil {
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	return authority.Reply{Result: authority.OK}
}

// ReportDrainComplete records the drain report of the caller's epoch once,
// before the reply (decision 1). A Serving block, whose ReportDraining was
// lost, goes to Draining in the same transaction. The same report again
// gets OK, whatever the block's state and holder are by then. Another one
// gets BadRequest, is kept as evidence, and puts a Draining block in
// Quarantined; it ends the relay whatever the commit returns.
func (s claimSocket) ReportDrainComplete(ctx context.Context, c authority.Caller, req authority.Request) authority.Reply {
	id, e, r := s.n.callerEpoch(s.uid, c, authority.OpReportDrainComplete, req.Epoch)
	if r.Result != authority.OK {
		return r
	}
	sum := sha256.Sum256([]byte(req.Answer))
	answer := hex.EncodeToString(sum[:])
	report := state.DrainReport{Seq: req.Seq, Digest: req.Digest, Answer: answer, Boottime: s.n.Boottime()}
	same := func(d state.DrainReport) bool {
		return d.Seq == report.Seq && d.Digest == report.Digest && d.Answer == report.Answer
	}
	conflict := e.DrainReport.Seq != 0 && !same(e.DrainReport)
	var event ids.EventID
	// A relay that is killed cannot send its report again.
	err := s.n.commitBlockState(context.WithoutCancel(ctx), e.Block, func(tx *ledgerTx, b state.BlockRecord) (string, error) {
		if r := s.n.sameCaller(c, e); r.Result != authority.OK {
			return "", refusal{r}
		}
		stored, _, err := tx.tx.Epoch(s.n.Record, id)
		if err != nil {
			return "", err
		}
		switch {
		case same(stored.DrainReport):
			return b.State, nil
		case stored.DrainReport.Seq != 0:
			conflict = true
			err = tx.tx.ChangeEpoch(s.n.Record, id, func(e *state.Epoch) error {
				e.DrainConflict = cmp.Or(e.DrainConflict, report)
				return nil
			})
			if err != nil || b.Epoch != id || b.State != "Draining" {
				return b.State, err
			}
			event, err = s.n.addQuarantine(tx, state.Event{Block: e.Block, Reason: "DrainReportConflict", BlockState: b.State, Epoch: id}, b.ClaimUID)
			return "Quarantined", err
		case b.Epoch != id || b.State != "Serving" && b.State != "Draining":
			return "", refusal{authority.Reply{Result: authority.NotPrepared, Detail: "block " + e.Block + " is " + b.State}}
		}
		err = tx.tx.ChangeEpoch(s.n.Record, id, func(e *state.Epoch) error {
			if b.State == "Serving" {
				e.Draining = state.Draining{Boottime: report.Boottime, Source: "ReportDrainComplete"}
			}
			e.DrainReport = report
			return nil
		})
		if err != nil || b.State == "Draining" {
			return b.State, err
		}
		return "Draining", s.n.Reconcile.Tighten(tx, reconcile.Change{Block: e.Block, ToState: "Draining", ClaimUID: s.uid, Reason: "ReportDrainComplete"})
	})
	var ref refusal
	if errors.As(err, &ref) {
		return ref.Reply
	}
	if err != nil && conflict {
		err = errors.Join(err, s.n.killConflicting(id, e.Block, report))
	}
	if err != nil {
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	if !conflict {
		return authority.Reply{Result: authority.OK}
	}
	// SyncBlockQuarantines creates a BlockQuarantine whose Create failed.
	if event != (ids.EventID{}) {
		if err := errors.Join(s.n.killRelay(id), s.n.blockQuarantine(ctx, event)); err != nil {
			slog.Warn("quarantine for a conflicting drain report", "block", e.Block, "err", err)
		}
	}
	return authority.Reply{Result: authority.BadRequest, Detail: "epoch " + req.Epoch + " has another drain report"}
}

// ReportStats adds to the gate metrics what the caller's epoch's totals
// have above the largest it reported, and sets its block's RTP metrics.
// It writes nothing to state.db.
func (s claimSocket) ReportStats(_ context.Context, c authority.Caller, req authority.Request) authority.Reply {
	id, e, r := s.n.callerEpoch(s.uid, c, authority.OpReportStats, req.Epoch)
	if r.Result != authority.OK {
		return r
	}
	s.n.addStats(id, req.Stats)
	if req.Stats.RTP != nil {
		s.n.setRTP(e.Block, id, *req.Stats.RTP)
	}
	return authority.Reply{Result: authority.OK}
}

// callerEpoch returns claim uid's epoch that s names, once the epoch takes
// op and the caller is the process it was authorized for (design L262).
func (n *Node) callerEpoch(uid string, c authority.Caller, op, s string) (ids.EpochID, state.Epoch, authority.Reply) {
	var e state.Epoch
	id, err := ids.ParseEpochID(s)
	if err != nil {
		return id, e, authority.Reply{Result: authority.BadRequest, Detail: err.Error()}
	}
	ok := false
	if err := n.Ledger.view(func(tx *ledgerTx) (err error) { e, ok, err = tx.tx.Epoch(n.Record, id); return err }); err != nil {
		return id, e, authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	switch {
	case !ok || e.ClaimUID != uid:
		return id, e, authority.Reply{Result: authority.CallerRejected, Detail: "epoch " + s + " is not this claim's"}
	case !authority.Takes(e.Proto, op):
		return id, e, authority.Reply{Result: authority.BadRequest, Detail: fmt.Sprintf("epoch %s of protocol %d does not take %s", s, e.Proto, op)}
	}
	return id, e, n.sameCaller(c, e)
}

// sameCaller checks that c is the process of epoch e and still runs.
func (n *Node) sameCaller(c authority.Caller, e state.Epoch) authority.Reply {
	alive, err := n.Alive(proc.Identity{PID: int(e.CallerPID), StartTicks: e.CallerStart, BootID: e.BootID})
	switch {
	case err != nil:
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	case c.PID != int(e.CallerPID) || !alive:
		return authority.Reply{Result: authority.CallerRejected, Detail: fmt.Sprintf("process %d is not the running relay of the epoch", c.PID)}
	}
	return authority.Reply{Result: authority.OK}
}

// requestPoll is how often a request looks again at what it waits for.
const requestPoll = 100 * time.Millisecond

// RetireEpoch records the end of the caller's epoch as soon as the caller
// has ended, within the request: WatchEpochs would notice it a round
// later (design L286, L292). A relay sends it as it ends; the reply comes
// after the relay is gone.
func (s claimSocket) RetireEpoch(ctx context.Context, c authority.Caller, epoch string) authority.Reply {
	id, e, r := s.n.callerEpoch(s.uid, c, authority.OpRetireEpoch, epoch)
	if r.Result != authority.OK {
		return r
	}
	relay := proc.Identity{PID: int(e.CallerPID), StartTicks: e.CallerStart, BootID: e.BootID}
	t := time.NewTicker(requestPoll)
	defer t.Stop()
	for {
		alive, err := s.n.Alive(relay)
		if err != nil {
			return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
		}
		if !alive {
			break
		}
		select {
		case <-ctx.Done():
			return authority.Reply{Result: authority.Unavailable, Detail: "the relay still runs"}
		case <-t.C:
		}
	}
	if err := s.n.relayEnded(ctx, id); err != nil {
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	return authority.Reply{Result: authority.OK}
}

// authorize is AuthorizeStart of protocol v for claim uid (design L264 to
// L272): the caller is the relay of the Pod that holds the block, uid was
// never authorized or unprepared, and the block is Prepared. A relaxation
// then moves the block to Starting under a new epoch.
func (n *Node) authorize(ctx context.Context, uid string, c authority.Caller, v int) authority.Reply {
	var b state.BlockRecord
	var block string
	var revoked, authorized bool
	var prev ids.EpochID
	var e state.Epoch
	var left *reconcile.Intent
	err := n.Ledger.view(func(tx *ledgerTx) error {
		g, ok, err := tx.tx.Claim(state.Granted, uid)
		if err != nil || !ok {
			return err
		}
		open, err := tx.Intents()
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(open, func(in reconcile.Intent) bool {
			return !in.Abandoned && in.Kind == reconcile.AuthorizeStart && in.Body.ClaimUID == uid
		}); i >= 0 {
			left = &open[i]
		}
		block = g.Block
		if b, _, err = tx.tx.Block(n.Record, block); err != nil {
			return err
		}
		if _, revoked, err = tx.tx.Claim(state.Revoked, uid); err != nil {
			return err
		}
		// Not through the block, which drops the epoch once Available.
		epochs, err := tx.tx.ClaimEpochs(n.Record, uid)
		if err != nil || len(epochs) == 0 {
			return err
		}
		prev = epochs[0]
		e, authorized, err = tx.tx.Epoch(n.Record, prev)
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
	case authorized && held && e.CallerPID == uint32(id.PID) && e.CallerStart == id.StartTicks && e.BootID == id.BootID:
		// The same process asks again, after a restart of this node, say.
		n.watch(block, prev, id)
		return n.started(ctx, prev, b.PodUID)
	case authorized:
		return authority.Reply{Result: authority.AlreadyAuthorized}
	case revoked:
		return authority.Reply{Result: authority.Revoked}
	case !held || b.State != "Prepared":
		return authority.Reply{Result: authority.NotPrepared, Detail: "block " + block + " is " + b.State}
	case left != nil:
		r := n.settleStart(ctx, *left, id)
		// It may have frozen the record, or isolated its blocks and
		// another check ended the freeze since.
		if r.Result != authority.OK || n.frozen.Load() {
			n.taint(ctx)
		}
		return r
	}
	if r := n.startable(ctx, block, c.PID); r.Result != authority.OK {
		return r
	}
	var epoch ids.EpochID
	rand.Read(epoch[:])
	body := reconcile.Body{Block: block, ToState: "Starting", ClaimUID: uid, PodUID: b.PodUID, Epoch: epoch,
		CallerPID: uint32(id.PID), CallerStart: id.StartTicks, CallerBootID: id.BootID, Proto: uint8(v)}
	// The record may have retired the block since startable read it.
	in, err := n.Reconcile.Relax(ctx, reconcile.AuthorizeStart, body, func(eo *v1alpha1.EndpointOwnership) error {
		if retires(eo, block) {
			return refusal{authority.Reply{Result: authority.Retired}}
		}
		return nil
	})
	if err == nil {
		// The CAS took effect: a request that ends now still commits it
		// (decision 8, T_post).
		err = n.commitAuthorize(context.WithoutCancel(ctx), in)
	}
	if errors.Is(err, reconcile.ErrTable) {
		n.freeze()
		n.taint(ctx)
	}
	var r refusal
	if errors.As(err, &r) {
		return r.Reply
	}
	if err != nil {
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	n.watch(block, epoch, id)
	return n.started(ctx, epoch, b.PodUID)
}

// settleStart settles in, the AuthorizeStart of an earlier request whose
// CAS answer was lost. For its own caller, the live process asking, it is
// resumed and committed (row 5). Any other caller waits while that caller
// runs, and asks again once its start is abandoned, without its CAS sent
// again.
func (n *Node) settleStart(ctx context.Context, in reconcile.Intent, id proc.Identity) authority.Reply {
	b := in.Body
	if b.CallerPID != uint32(id.PID) || b.CallerStart != id.StartTicks || b.CallerBootID != id.BootID {
		ended, err := n.abandonEnded(ctx, in)
		switch {
		case err != nil:
			return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
		case ended:
			return authority.Reply{Result: authority.Unavailable, Detail: "the start of an ended caller is abandoned"}
		}
		return authority.Reply{Result: authority.Unavailable, Detail: "another caller's start of this claim is not settled"}
	}
	in, err := n.resume(ctx, in)
	if err != nil && !errors.Is(err, errNotShown) {
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	// Rows that isolate come before the commit, as in a round.
	switch isolated, ierr := n.isolateStale(ctx); {
	case ierr != nil:
		return authority.Reply{Result: authority.Unavailable, Detail: ierr.Error()}
	case isolated:
		return authority.Reply{Result: authority.NotPrepared, Detail: "block " + b.Block + " is Quarantined"}
	case err != nil:
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	err = n.commitAuthorize(context.WithoutCancel(ctx), in)
	var r refusal
	if errors.As(err, &r) {
		return r.Reply
	}
	if err != nil {
		return authority.Reply{Result: authority.Unavailable, Detail: err.Error()}
	}
	n.watch(b.Block, b.Epoch, id)
	return n.started(ctx, b.Epoch, b.PodUID)
}

// abandonEnded abandons AuthorizeStart intent in if its caller has ended,
// as row 5 does instead of a commit, and reports whether it did. A failed
// check is ErrRetry, so that a start tries again in its next round.
func (n *Node) abandonEnded(ctx context.Context, in reconcile.Intent) (bool, error) {
	b := in.Body
	alive, err := n.Alive(proc.Identity{PID: int(b.CallerPID), StartTicks: b.CallerStart, BootID: b.CallerBootID})
	if err != nil {
		return false, fmt.Errorf("%w: caller of %v: %w", reconcile.ErrRetry, in.TxnID, err)
	}
	if alive {
		return false, nil
	}
	return true, n.Ledger.update(ctx, func(tx *ledgerTx) error { return tx.Abandon(in.TxnID) })
}

// refusal is a reply of the table found in a transaction.
type refusal struct{ authority.Reply }

func (r refusal) Error() string { return r.Result + " " + r.Detail }

// recheckStart is Ledger.StartCheck: rows 2 to 4 again, in the
// transaction of the intent (design L267), and that the block is trusted
// and of the build's authority. A start committed since the read gets
// Unavailable, and the relay asks again for row 1.
func (n *Node) recheckStart(tx *state.LocalTx, body reconcile.Body) error {
	b, _, err := tx.Block(n.Record, body.Block)
	if err != nil {
		return err
	}
	_, revoked, err := tx.Claim(state.Revoked, body.ClaimUID)
	switch {
	case err != nil:
		return err
	case b.Epoch != (ids.EpochID{}):
		return refusal{authority.Reply{Result: authority.Unavailable, Detail: "block " + body.Block + " started meanwhile"}}
	case revoked:
		return refusal{authority.Reply{Result: authority.Revoked}}
	case b.ClaimUID != body.ClaimUID || b.State != "Prepared":
		return refusal{authority.Reply{Result: authority.NotPrepared, Detail: "block " + body.Block + " is " + b.State}}
	case b.Untrusted:
		return notTrusted(body.Block)
	}
	blk, err := n.blockOf(tx, body.Block)
	if err != nil {
		return err
	}
	if err := served(body.Block, blk); err != nil {
		return refusal{authority.Reply{Result: authority.NotPrepared, Detail: err.Error()}}
	}
	return nil
}

// notTrusted refuses a start on Untrusted block.
func notTrusted(block string) error {
	return refusal{authority.Reply{Result: authority.NotPrepared, Detail: "block " + block + " is not trusted"}}
}

// started answers a committed start of Pod pod's relay once its RelayEpoch
// is there. A relay that gets Unavailable asks again and gets row 1.
func (n *Node) started(ctx context.Context, epoch ids.EpochID, pod string) authority.Reply {
	err := n.relayEpoch(ctx, epoch, pod)
	var r refusal
	if errors.As(err, &r) {
		return r.Reply
	}
	if err != nil {
		return authority.Reply{Result: authority.Unavailable, Detail: "RelayEpoch: " + err.Error()}
	}
	return authority.Reply{Result: authority.OK, Epoch: epoch.String()}
}

// startable is rows 5 to 7 of the table: the record does not retire
// block, no socket holds its media range or relayBackend, and the one
// socket on its gateIngress, bound to it exactly, is the caller's.
func (n *Node) startable(ctx context.Context, block string, pid int) authority.Reply {
	unavailable := func(detail string) authority.Reply {
		return authority.Reply{Result: authority.Unavailable, Detail: detail}
	}
	conflict := func(detail string) authority.Reply {
		return authority.Reply{Result: authority.SocketConflict, Detail: detail}
	}
	eo, _, err := n.Reconcile.External.Get(ctx, n.Reconcile.Name)
	if err != nil {
		return unavailable(err.Error())
	}
	if retires(eo, block) {
		return authority.Reply{Result: authority.Retired}
	}
	var b endpoint.Block
	if err := n.Ledger.update(ctx, func(tx *ledgerTx) (err error) { b, err = n.blockOf(tx.tx, block); return err }); err != nil {
		return unavailable(err.Error())
	}
	media, gate, backend, err := n.scans(ctx, b)
	if err != nil {
		return unavailable(err.Error())
	}
	for _, s := range []sockdiag.Scan{media, backend} {
		switch ok, retry := s.Grantable(); {
		case retry:
			return unavailable("media or relayBackend: scan incomplete or sockets closing")
		case !ok:
			return conflict(fmt.Sprintf("socket %v is bound", s.Live[0].Local))
		}
	}
	switch {
	case !gate.Complete:
		return unavailable("gateIngress: scan incomplete")
	case len(gate.Live) > 1:
		return conflict(fmt.Sprintf("%d sockets on gateIngress", len(gate.Live)))
	case len(gate.Live) == 0 || len(gate.Orphan) > 0:
		return unavailable("gateIngress: no live socket alone")
	}
	s := gate.Live[0]
	if s.Local.Addr().Unmap() != b.GateIngress.BindIP {
		return conflict(fmt.Sprintf("gateIngress held by %v", s.Local))
	}
	own, err := proc.HoldsSocket(pid, s.Inode)
	if err != nil {
		return unavailable(err.Error())
	}
	if !own {
		return conflict(fmt.Sprintf("socket %v is not the caller's", s.Local))
	}
	return authority.Reply{Result: authority.OK}
}

// retires reports whether eo retires block, alone or with its address; a
// retired address also retires a block that eo does not list.
func retires(eo *v1alpha1.EndpointOwnership, block string) bool {
	i := slices.IndexFunc(eo.Spec.Blocks, func(e v1alpha1.BlockEntry) bool { return e.Name == block })
	return eo.Spec.Retired || i >= 0 && eo.Spec.Blocks[i].Retired
}

// listed reports whether eo has block.
func listed(eo *v1alpha1.EndpointOwnership, block string) bool {
	return slices.ContainsFunc(eo.Spec.Blocks, func(e v1alpha1.BlockEntry) bool { return e.Name == block })
}

// offers reports whether eo lists block and does not retire it.
func offers(eo *v1alpha1.EndpointOwnership, block string) bool {
	return listed(eo, block) && !retires(eo, block)
}

// commitAuthorize commits authorization intent in, whose CAS took effect:
// the block is Starting under the intent's epoch, kept for good. A
// tightening of the block abandoned the intent meanwhile, so Commit fails.
// On an Untrusted block it abandons the intent and returns a refusal.
func (n *Node) commitAuthorize(ctx context.Context, in reconcile.Intent) error {
	var refused error
	err := n.commitBlockState(ctx, in.Body.Block, func(tx *ledgerTx, b state.BlockRecord) (string, error) {
		if b.Untrusted {
			refused = notTrusted(in.Body.Block)
			return b.State, tx.Abandon(in.TxnID)
		}
		if err := n.addEpoch(tx, in.Body); err != nil {
			return "", err
		}
		return "Starting", n.Reconcile.Commit(tx, in.TxnID)
	})
	return cmp.Or(err, refused)
}

// addEpoch stores the epoch of AuthorizeStart b as its block's. An intent
// written under schema 1 has no protocol, and its relay spoke v 1.
func (n *Node) addEpoch(tx *ledgerTx, b reconcile.Body) error {
	e := state.Epoch{Block: b.Block, ClaimUID: b.ClaimUID, CallerPID: b.CallerPID, CallerStart: b.CallerStart, BootID: b.CallerBootID,
		Proto: cmp.Or(b.Proto, 1)}
	if err := tx.tx.AddEpoch(n.Record, b.Epoch, e); err != nil {
		return err
	}
	return tx.tx.ChangeBlock(n.Record, b.Block, func(r *state.BlockRecord) error {
		r.Epoch = b.Epoch
		return nil
	})
}
