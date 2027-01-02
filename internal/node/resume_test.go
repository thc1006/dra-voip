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
	"io/fs"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// eachRecordChange runs f for each change of the record after a CAS that
// took effect without an answer, made before and after a retry confirms the
// CAS, with whether its relaxation still commits.
func eachRecordChange(t *testing.T, f func(t *testing.T, confirmed, commits bool, change func(*testNode))) {
	conflict := func(eo *v1alpha1.EndpointOwnership) {
		eo.Status.Conflicts = append(eo.Status.Conflicts, v1alpha1.Conflict{NodeName: "worker-b", Reason: "ForeignMachine"})
	}
	owner := func(machine, node string) func(*v1alpha1.EndpointOwnership) {
		return func(eo *v1alpha1.EndpointOwnership) {
			eo.Spec.Owners = append(eo.Spec.Owners, v1alpha1.Owner{MachineUUID: machine, NodeName: node, Incarnation: 2})
		}
	}
	for _, c := range []struct {
		name    string
		change  func(*v1alpha1.EndpointOwnership)
		commits bool
	}{
		{"conflict", conflict, false},
		{"acked conflict", func(eo *v1alpha1.EndpointOwnership) { conflict(eo); eo.Spec.ConflictAck = 1 }, true},
		{"transfer to another machine", owner(otherUID, "worker-b"), false},
		{"transfer to this machine", owner(testMachine, "worker-a"), false},
		{"block retired", func(eo *v1alpha1.EndpointOwnership) { eo.Spec.Blocks[0].Retired = true }, true},
		{"address retired", func(eo *v1alpha1.EndpointOwnership) { eo.Spec.Retired = true }, true},
	} {
		for _, confirmed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, confirmed %t", c.name, confirmed), func(t *testing.T) {
				f(t, confirmed, c.commits, func(tn *testNode) {
					eo := tn.record()
					c.change(eo)
					tn.restore(eo)
				})
			})
		}
	}
}

// beforeCAS is the last version of the record under another txnID.
func (tn *testNode) beforeCAS() *v1alpha1.EndpointOwnership {
	last := tn.record().Status.TxnID
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	for _, eo := range slices.Backward(tn.api.history) {
		if eo.Status.TxnID != last {
			return eo.DeepCopy()
		}
	}
	return nil
}

// confirmOpen retries the CAS of the one open intent, which took effect.
func (tn *testNode) confirmOpen(t *testing.T) reconcile.Intent {
	t.Helper()
	in, err := tn.Reconcile.RetryCAS(t.Context(), tn.openIntents(t)[0].TxnID)
	if err != nil || in.State != reconcile.Confirmed {
		t.Fatalf("retry: intent %+v, %v", in, err)
	}
	return in
}

// A relay whose start got no answer asks again after the record changed. A
// start that no longer commits is abandoned, and its block stays Prepared.
func TestAuthorizeAfterRecordChange(t *testing.T) {
	eachRecordChange(t, func(t *testing.T, confirmed, commits bool, change func(*testNode)) {
		tn := newStartNode(t)
		tn.authorizeUnanswered(t)
		if confirmed {
			tn.confirmOpen(t)
		}
		change(tn)
		result, want := authority.Unavailable, "Prepared"
		if commits {
			result, want = authority.OK, "Starting"
		}
		r, b := tn.authorize(t), tn.block(t)
		if r.Result != result || b.State != want || (b.Epoch != ids.EpochID{}) != commits {
			t.Errorf("reply %+v, block %s with epoch %v; want %s and %s", r, b.State, b.Epoch, result, want)
		}
		if open := tn.openIntents(t); len(open) != 0 {
			t.Errorf("open intents %+v, want none", open)
		}
	})
}

// A start that an unacked conflict abandoned does not stop the node's next
// starts.
func TestStartAfterAbandonedAuthorize(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		tn := newStartNode(t)
		tn.authorizeUnanswered(t)
		if confirmed {
			tn.confirmOpen(t)
		}
		eo := tn.record()
		eo.Status.Conflicts = []v1alpha1.Conflict{{NodeName: "worker-b", Reason: "ForeignMachine"}}
		tn.restore(eo)
		if r := tn.authorize(t); r.Result != authority.Unavailable || len(tn.openIntents(t)) != 0 {
			t.Fatalf("confirmed %t: reply %+v, open intents %+v; want Unavailable and none", confirmed, r, tn.openIntents(t))
		}
		for i := range 2 {
			if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
				t.Errorf("confirmed %t: start %d: %v", confirmed, i+1, err)
			}
		}
		if b := tn.block(t); b.State != "Prepared" {
			t.Errorf("confirmed %t: block %s, want Prepared", confirmed, b.State)
		}
	}
}

// A confirmed start does not commit on a record that row 10 or 13 isolates
// for: one that another writer wrote, or that is ahead of state.db. Its
// block is quarantined.
func TestAuthorizeOnIsolatingRow(t *testing.T) {
	for row, change := range map[int]func(*v1alpha1.EndpointOwnershipStatus){
		10: func(st *v1alpha1.EndpointOwnershipStatus) { st.WriteID = ids.WriteID{7: 9, 8: 0xab}.String() },
		13: func(st *v1alpha1.EndpointOwnershipStatus) { st.TxnID = ids.TxnID{1}.String(); st.Generation += 5 },
	} {
		tn := newStartNode(t)
		tn.authorizeUnanswered(t)
		tn.confirmOpen(t)
		eo := tn.record()
		change(&eo.Status)
		tn.restore(eo)
		if _, _, _, d, err := tn.judge(t.Context()); d.Row != row || err != nil {
			t.Fatalf("row %d, %v; want %d", d.Row, err, row)
		}
		r, b := tn.authorize(t), tn.block(t)
		if r.Result != authority.NotPrepared || b.State != "Quarantined" {
			t.Errorf("row %d: reply %+v, block %s; want NotPrepared and Quarantined", row, r, b.State)
		}
		if open := tn.openIntents(t); len(open) != 0 {
			t.Errorf("row %d: open intents %+v, want none", row, open)
		}
	}
}

// lastGet answers Get gets times, and then fails once.
type lastGet struct {
	reconcile.ExternalStore
	gets int
}

func (a *lastGet) Get(ctx context.Context, name string) (*v1alpha1.EndpointOwnership, time.Time, error) {
	if a.gets--; a.gets == -1 {
		return nil, time.Time{}, errors.New("connection refused")
	}
	return a.ExternalStore.Get(ctx, name)
}

// A relay asks again for a start that was confirmed before. It commits only
// once CheckOwner and the reconcile table have each read the record, and
// stays open until then.
func TestAuthorizeRecordUnread(t *testing.T) {
	tn := newStartNode(t)
	tn.authorizeUnanswered(t)
	tn.confirmOpen(t)
	api := tn.Reconcile.External
	for gets := range 2 {
		tn.Reconcile.External = &lastGet{api, gets}
		r, b := tn.authorize(t), tn.block(t)
		if open := tn.openIntents(t); r.Result != authority.Unavailable || b.State != "Prepared" || len(open) != 1 {
			t.Errorf("after %d reads: reply %+v, block %s, open intents %+v; want Unavailable, Prepared and one", gets, r, b.State, open)
		}
	}
	tn.Reconcile.External = api
	if r, b := tn.authorize(t), tn.block(t); r.Result != authority.OK || b.State != "Starting" {
		t.Errorf("record read: reply %+v, block %s; want OK and Starting", r, b.State)
	}
}

// A confirmed start does not commit on a record that row 2 or 14 freezes:
// one restored to before the last transfer, or to an older generation. It
// is abandoned, and its block stays Prepared.
func TestAuthorizeOnFreezingRow(t *testing.T) {
	for _, row := range []int{2, 14} {
		tn := newStartNode(t)
		tn.authorizeUnanswered(t)
		tn.confirmOpen(t)
		eo := tn.record()
		eo.Status.Generation, eo.Status.TxnID = 1, ids.TxnID{1}.String()
		if row == 2 {
			eo.Spec.Owners[0].Incarnation, eo.Status.WriterIncarnation = 0, 0
		}
		tn.restore(eo)
		if _, _, _, d, err := tn.judge(t.Context()); d.Row != row || err != nil {
			t.Fatalf("row %d, %v; want %d", d.Row, err, row)
		}
		if r, b := tn.authorize(t), tn.block(t); r.Result != authority.Unavailable || b.State != "Prepared" {
			t.Errorf("row %d: reply %+v, block %s; want Unavailable and Prepared", row, r, b.State)
		}
		if open := tn.openIntents(t); len(open) != 0 {
			t.Errorf("row %d: open intents %+v, want none", row, open)
		}
	}
}

// A confirmed grant, offer or addition does not commit on a record that was
// restored to before its CAS. It is abandoned, and what it would change
// stays as it was.
func TestResumeAfterRestore(t *testing.T) {
	for _, kind := range []string{"grant", "offer", "addition"} {
		tn := newServedNode(t)
		relax, want := func(ctx context.Context) error { _, err := tn.prepare(t); return err }, "Available"
		switch kind {
		case "offer":
			tn.cooling(t, 5)
			tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
			if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
				t.Fatal(err)
			}
			relax, want = tn.FinishCooling, "Cooling"
		case "addition":
			eo := tn.record()
			grow(t, eo, 20256, 1)
			tn.restore(eo)
			relax = tn.AddBlocks
		}
		tn.api.lostCAS = 1
		if err := relax(t.Context()); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("%s: %v, want an unknown CAS outcome", kind, err)
		}
		in := tn.confirmOpen(t)
		tn.restore(tn.beforeCAS())
		if err := tn.complete(t.Context(), in); !errors.Is(err, errNotShown) || len(tn.openIntents(t)) != 0 {
			t.Errorf("%s: %v, open intents %+v; want %v and none", kind, err, tn.openIntents(t), errNotShown)
		}
		_, added := tn.stored(t, in.Body.Block)
		if b := tn.block(t); b.State != want || b.ClaimUID != "" || added != (kind != "addition") {
			t.Errorf("%s: block %s held by %q, %s stored %t; want %s", kind, b.State, b.ClaimUID, in.Body.Block, added, want)
		}
	}
}

// kubelet prepares a claim again whose confirmed grant the record no longer
// shows, as it went back to an older generation (row 14). The grant is
// abandoned, the call is to be retried, and it writes no new intent.
func TestPrepareOnOlderGeneration(t *testing.T) {
	tn := newServedNode(t)
	tn.api.lostCAS = 1
	if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrUnknown) {
		t.Fatalf("first Prepare: %v, want an unknown CAS outcome", err)
	}
	in := tn.confirmOpen(t)
	eo := tn.record()
	eo.Status.Generation, eo.Status.TxnID = 0, ids.TxnID{1}.String()
	tn.restore(eo)
	if _, _, _, d, err := tn.judge(t.Context()); d.Row != 14 || err != nil {
		t.Fatalf("row %d, %v; want 14", d.Row, err)
	}
	if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrRetry) {
		t.Errorf("Prepare: %v, want a retry", err)
	}
	err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) error {
		all, err := tx.Intents()
		if len(all) != 1 || all[0].TxnID != in.TxnID || !all[0].Abandoned {
			t.Errorf("intents %+v, want only the first grant, abandoned", all)
		}
		return err
	})
	if b := tn.block(t); err != nil || b.State != "Available" || b.ClaimUID != "" {
		t.Errorf("%v, block %s held by %q; want Available without a claim", err, b.State, b.ClaimUID)
	}
}

// kubelet prepares a claim again whose grant got no answer, after the record
// changed. A grant that no longer commits is abandoned, its files are
// removed, and its block stays Available.
func TestPrepareAfterRecordChange(t *testing.T) {
	eachRecordChange(t, func(t *testing.T, confirmed, commits bool, change func(*testNode)) {
		tn := newServedNode(t)
		tn.api.lostCAS = 1
		if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("first Prepare: %v, want an unknown CAS outcome", err)
		}
		if confirmed {
			// The Prepare that confirmed it stopped before its commit.
			in, stopped := tn.confirmOpen(t), errors.New("stopped")
			_, err := tn.fill(t.Context(), testUID, func(ctx context.Context) (state.GrantFiles, bool, error) { return tn.intentFiles(ctx, in) },
				func(context.Context, state.GrantFiles) (bool, error) { return false, stopped })
			if _, _, ferr := tn.grantFilesOnDisk(); !errors.Is(err, stopped) || ferr != nil {
				t.Fatalf("fill: %v, files %v", err, ferr)
			}
		}
		change(tn)
		_, err := tn.prepare(t)
		if commits {
			if err != nil {
				t.Error(err)
			}
			tn.checkGranted(t, "Prepare")
			return
		}
		if b := tn.block(t); !errors.Is(err, reconcile.ErrRetry) || b.State != "Available" || b.ClaimUID != "" {
			t.Errorf("Prepare: %v, block %s held by %q; want a retry and Available without a claim", err, b.State, b.ClaimUID)
		}
		if _, _, err := tn.grantFilesOnDisk(); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("files on disk: %v, want none", err)
		}
		if n := tn.storedFiles(t); n != 0 {
			t.Errorf("%d files in state.db, want none", n)
		}
		if open := tn.openIntents(t); len(open) != 0 {
			t.Errorf("open intents %+v, want none", open)
		}
	})
}

// The offer of a cooled block and the addition of a new one got no answer,
// and the next round finds the record changed. One that no longer commits
// is abandoned: the block stays Cooling, or is not stored.
func TestOfferAfterRecordChange(t *testing.T) {
	for _, add := range []bool{false, true} {
		t.Run(fmt.Sprintf("add %t", add), func(t *testing.T) {
			eachRecordChange(t, func(t *testing.T, confirmed, commits bool, change func(*testNode)) {
				tn := newServedNode(t)
				relax, committed := tn.FinishCooling, func() bool { return tn.block(t).State != "Cooling" }
				if add {
					eo := tn.record()
					b := grow(t, eo, 20256, 1)
					tn.restore(eo)
					relax, committed = tn.AddBlocks, func() bool { _, ok := tn.stored(t, endpoint.DeviceName(b)); return ok }
				} else {
					tn.cooling(t, 5)
					tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
					if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				tn.api.lostCAS = 1
				if err := relax(t.Context()); !errors.Is(err, reconcile.ErrUnknown) {
					t.Fatalf("first round: %v, want an unknown CAS outcome", err)
				}
				if confirmed {
					tn.confirmOpen(t)
				}
				change(tn)
				err := errors.Join(tn.Reconcile.SyncTightenings(t.Context()), tn.FinishCooling(t.Context()))
				if (err == nil) != commits || committed() != commits {
					t.Errorf("next round: %v, committed %t; want %t", err, committed(), commits)
				}
				if open := tn.openIntents(t); len(open) != 0 {
					t.Errorf("open intents %+v, want none", open)
				}
			})
		})
	}
}

// A start after a transfer to this machine commits no grant that took effect
// before it. The next one starts the new record, with the block Quarantined.
func TestStartAfterTransferDropsGrant(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		tn := newServedNode(t)
		tn.api.lostCAS = 1
		if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("Prepare: %v, want an unknown CAS outcome", err)
		}
		if confirmed {
			tn.confirmOpen(t)
		}
		tn.transferHere()
		tn.Reconcile.Incarnation = 2 // as Run reads it
		if err := tn.reconcileStart(t.Context(), tn.record()); !errors.Is(err, reconcile.ErrRetry) {
			t.Errorf("confirmed %t: start: %v, want a retry", confirmed, err)
		}
		if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
			t.Errorf("confirmed %t: next start: %v", confirmed, err)
		}
		var granted bool
		err := tn.Ledger.view(func(tx *ledgerTx) (err error) { _, granted, err = tx.tx.Claim(state.Granted, testUID); return err })
		g, gerr := tn.gen(t)
		if b := tn.block(t); errors.Join(err, gerr) != nil || granted || g.Incarnation != 2 || b.State != "Quarantined" {
			t.Errorf("confirmed %t: granted %t, incarnation %d, block %s, %v; want no grant, 2 and Quarantined",
				confirmed, granted, g.Incarnation, b.State, errors.Join(err, gerr))
		}
	}
}

// A Confirmed initialization commits also below an unacked conflict.
func TestResumeInitialization(t *testing.T) {
	tn := newServedNode(t)
	tn.transferHere()
	tn.api.lostCAS = 1
	if err := tn.reconcileRound(t.Context()); !errors.Is(err, reconcile.ErrUnknown) {
		t.Fatalf("round after the transfer: %v, want an unknown CAS outcome", err)
	}
	in := tn.confirmOpen(t)
	eo := tn.record()
	eo.Status.Conflicts = []v1alpha1.Conflict{{NodeName: "worker-b", Reason: "ForeignMachine"}}
	tn.restore(eo)
	if err := tn.complete(t.Context(), in); err != nil || len(tn.openIntents(t)) != 0 {
		t.Errorf("complete: %v, open intents %+v; want it committed", err, tn.openIntents(t))
	}
}

// Abandon fails when it cannot tell whether the claim of a grant is in use.
func TestAbandonUnreadGrant(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Written)
	tn.damage(t, "blocks", []byte(testBlock))
	if err := tn.Ledger.Update(func(tx reconcile.Tx) error { return tx.Abandon(in.TxnID) }); err == nil {
		t.Error("the grant was abandoned")
	}
}
