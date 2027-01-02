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
	"path/filepath"
	"slices"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// transferHere adds an owner of incarnation 2 on this machine to the
// record, as dra-voip-plan transfer does.
func (tn *testNode) transferHere() {
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	tn.api.eo.Spec.Owners = append(tn.api.eo.Spec.Owners, v1alpha1.Owner{MachineUUID: testMachine, NodeName: tn.NodeName, Incarnation: 2})
	tn.api.put(tn.api.eo.Status)
}

// An initialization whose CAS took effect without an answer before the
// address retired is completed, by a round and by a start, and the block
// then retires.
func TestRetiredAddressCompletesInit(t *testing.T) {
	for _, start := range []bool{false, true} {
		tn := newServedNode(t)
		tn.transferHere()
		tn.api.lostCAS = 1
		if err := tn.reconcileRound(t.Context()); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("round after the transfer: %v, want an unknown CAS outcome", err)
		}
		eo := tn.record()
		eo.Spec.Retired = true
		tn.restore(eo)
		if start {
			if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
				t.Errorf("start: %v", err)
			}
		}
		tn.round(t)
		want := []v1alpha1.RetiredBlock{{Name: testBlock, Clean: false}}
		if got := tn.syncedRetired(t); !slices.Equal(got, want) || !tn.frozen.Load() {
			t.Errorf("start %t: retiredBlocks %+v, frozen %t; want %+v, frozen", start, got, tn.frozen.Load(), want)
		}
	}
}

// A round and a start complete an initialization whose CAS took effect also
// once the record has an unacked conflict (row 4). Once the conflict is
// gone, the block Retired meanwhile goes to retiredBlocks.
func TestInitBelowRow4(t *testing.T) {
	for _, start := range []bool{false, true} {
		tn := newServedNode(t)
		tn.transferHere()
		tn.api.lostCAS = 1
		if err := tn.reconcileRound(t.Context()); !errors.Is(err, reconcile.ErrUnknown) {
			t.Fatalf("round after the transfer: %v, want an unknown CAS outcome", err)
		}
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
				b.State, b.RetiredFrom = "Retired", "Quarantined"
				return nil
			})
		})
		if err != nil {
			t.Fatal(err)
		}
		tn.unackedConflict()
		if start {
			err = tn.reconcileStart(t.Context(), tn.record())
		} else {
			err = tn.reconcileRound(t.Context())
		}
		g, gerr := tn.gen(t)
		if err = errors.Join(err, gerr); err != nil || g.AckedGen != 1 || len(tn.intents(t)) != 0 || !tn.frozen.Load() {
			t.Errorf("start %t: %v, ackedGen %d, intents %+v open, frozen %t; want 1, none, frozen", start, err, g.AckedGen, tn.intents(t), tn.frozen.Load())
		}
		eo := tn.record()
		eo.Status.Conflicts, eo.Spec.Blocks[0].Retired = nil, true
		tn.restore(eo)
		if got := tn.syncedRetired(t); len(got) != 1 || got[0].Name != testBlock {
			t.Errorf("start %t: retiredBlocks %+v, want %s", start, got, testBlock)
		}
	}
}

// A transfer while the node runs takes row 7 in one round, with the
// Reconciler still at the incarnation of the start.
func TestReconcileRoundTransfer(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	tn.transferHere()
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatalf("round after the transfer: %v", err)
	}
	if g, err := tn.gen(t); err != nil || g.Incarnation != 2 || g.AckedGen != 1 {
		t.Errorf("record %+v, %v; want incarnation 2 at generation 1", g, err)
	}
	if b := tn.block(t); b.State != "Quarantined" {
		t.Errorf("block %s is %q, want Quarantined", testBlock, b.State)
	}
	if st := tn.api.eo.Status; st.WriterIncarnation != 2 || st.Generation != 1 {
		t.Errorf("external status %+v; want generation 1 written by incarnation 2", st)
	}
	for _, bq := range tn.bqs.objs {
		if bq.Spec.Reason != "TransferInit" {
			t.Errorf("BlockQuarantine for %s, want TransferInit", bq.Spec.Reason)
		}
	}
	if len(tn.bqs.objs) != 1 {
		t.Errorf("%d BlockQuarantines, want 1", len(tn.bqs.objs))
	}
}

// The periodic round after a failed initialization, which syncs the
// tightenings first, initializes a transferred record whose generation 1
// is the older incarnation's, and a restart serves it.
func TestReconcileRoundTransferRetried(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	tn.transferHere()
	// The base read is the first read after the isolation.
	tn.bqs.onCreate = func(*v1alpha1.BlockQuarantine) { tn.api.getErrs = 1 }
	if err := tn.reconcileRound(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("round with its base unread: %v, want ErrRetry", err)
	}
	if err := tn.Reconcile.SyncTightenings(t.Context()); !errors.Is(err, reconcile.ErrTable) {
		t.Errorf("sync before the initialization: %v, want ErrTable", err)
	}
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Errorf("next round: %v", err)
	}
	if st := tn.api.eo.Status; st.WriterIncarnation != 2 || st.Generation != 1 {
		t.Errorf("external status %+v; want generation 1 written by incarnation 2", st)
	}
	tn.Reconcile.Incarnation = 2
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Errorf("restart: %v", err)
	}
}

// relayEpochSpec takes the incarnation from state.db, so that it reads
// nothing a round's row 7 CAS writes, under the external lock, in the
// Reconciler.
func TestRelayEpochSpecBesideTransfer(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	tn.transferHere()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := tn.reconcileRound(t.Context()); err != nil {
			t.Errorf("round after the transfer: %v", err)
		}
	}()
	e := state.Epoch{Block: testBlock, ClaimUID: testUID}
	for {
		select {
		case <-done:
			return
		default:
		}
		// The new record has no block until the isolation; only the
		// reads matter here.
		_ = tn.Ledger.view(func(tx *ledgerTx) error {
			_, err := tn.relayEpochSpec(tx.tx, ids.EpochID{3}, e, testPod)
			return err
		})
	}
}

// The running node takes row 7 after a transfer, without a restart, and
// publishes its block with a taint.
func TestRunTransferWithoutRestart(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	tn.transferHere()
	for deadline := time.Now().Add(publishWait); ; time.Sleep(10 * time.Millisecond) {
		tn.api.mu.Lock()
		st := tn.api.eo.Status
		tn.api.mu.Unlock()
		if st.WriterIncarnation == 2 && st.Generation == 1 {
			t.Logf("written at %s", r.at(time.Since(r.epoch)))
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status %+v %v after the transfer, want generation 1 written by incarnation 2; %s", st, publishWait, r.publications())
		}
	}
	r.tainted(t)
	select {
	case err := <-r.done:
		r.done <- err
		t.Fatalf("Run ended: %v", err)
	default:
	}
}

// A round finds a second copy of this node (row 10) and a stale state.db
// (row 13) as the start does: the block is Quarantined, and row 10 adds a
// conflict.
func TestReconcileRoundIsolates(t *testing.T) {
	for _, c := range []struct {
		row       int
		edit      func(st *v1alpha1.EndpointOwnershipStatus)
		reason    string
		conflicts int
	}{
		{10, func(st *v1alpha1.EndpointOwnershipStatus) { st.WriteID = ids.WriteID{7: 9, 8: 0xab}.String() }, "DuplicateIdentity", 1},
		{13, func(st *v1alpha1.EndpointOwnershipStatus) { st.Generation = 5 }, "LocalStateStale", 0},
	} {
		tn := newStartNode(t)
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		st := tn.api.eo.Status
		c.edit(&st)
		tn.api.put(st)
		if err := tn.reconcileRound(t.Context()); err != nil {
			t.Fatalf("row %d: %v", c.row, err)
		}
		if b := tn.block(t); b.State != "Quarantined" {
			t.Errorf("row %d: block %s is %q, want Quarantined", c.row, testBlock, b.State)
		}
		for _, bq := range tn.bqs.objs {
			if bq.Spec.Reason != c.reason {
				t.Errorf("row %d: BlockQuarantine for %s, want %s", c.row, bq.Spec.Reason, c.reason)
			}
		}
		if n := len(tn.api.eo.Status.Conflicts); len(tn.bqs.objs) != 1 || n != c.conflicts {
			t.Errorf("row %d: %d BlockQuarantines and %d conflicts, want 1 and %d", c.row, len(tn.bqs.objs), n, c.conflicts)
		}
	}
}

// Another copy of this node writes a heartbeat, which changes no
// generation: a round quarantines the block (row 10).
func TestReconcileRoundHeartbeatOfCopy(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	alive := true
	tn.serving(t, &alive)
	if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
		t.Fatal(err)
	}
	own, path := tn.Ledger.DB, filepath.Join(t.TempDir(), "copy.db")
	if err := own.View(func(tx *bolt.Tx) error { return tx.CopyFile(path, 0o600) }); err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	before := tn.api.eo.Status

	// The copy writes the heartbeat after its first round; the second one
	// ends the loop.
	tn.Ledger.DB = db
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rounds := 0
	_ = tn.Reconcile.Periodic(ctx, time.Millisecond, func(context.Context) error {
		if rounds++; rounds == 2 {
			cancel()
		}
		return nil
	}, func() (time.Duration, bool) { return 0, false }, nil)
	if tn.api.eo.Status.WriteID == before.WriteID {
		t.Fatal("the heartbeat did not change the writeID")
	}
	if g := tn.api.eo.Status.Generation; g != before.Generation {
		t.Fatalf("generation %d after the heartbeat, want %d", g, before.Generation)
	}

	tn.Ledger.DB = own
	// The gate's socket is this process's, and the round kills its holder.
	tn.setDumps(nil)
	if b := tn.block(t); b.State != "Serving" {
		t.Fatalf("block %s is %q before the round, want Serving", testBlock, b.State)
	}
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Quarantined" {
		t.Errorf("block %s is %q, want Quarantined", testBlock, b.State)
	}
	for _, bq := range tn.bqs.objs {
		if bq.Spec.Reason != "DuplicateIdentity" {
			t.Errorf("BlockQuarantine for %s, want DuplicateIdentity", bq.Spec.Reason)
		}
	}
	if len(tn.bqs.objs) != 1 {
		t.Errorf("%d BlockQuarantines, want 1", len(tn.bqs.objs))
	}
}

// A writeID history that does not read leaves the round without a
// conclusion, instead of taking the record's writeID as foreign (row 10).
func TestReconcileRoundHistoryUnread(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	err := tn.Ledger.DB.Update(func(tx *bolt.Tx) error {
		wid := tx.Bucket([]byte("rec")).Bucket([]byte(testRecord)).Bucket([]byte("wid"))
		k, _ := wid.Cursor().First()
		return wid.Put(k, []byte("not a chunk"))
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tn.reconcileRound(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
		t.Errorf("round: %v, want ErrRetry", err)
	}
	if b := tn.block(t); b.State != "Available" || len(tn.api.eo.Status.Conflicts) != 0 {
		t.Errorf("block %s is %q with %d conflicts, want Available and none", testBlock, b.State, len(tn.api.eo.Status.Conflicts))
	}
}

// A record transferred after the round judged it gets no conflict: the
// next round judges it again.
func TestAddConflictAfterTransfer(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	tn.transferHere()
	for _, c := range []struct {
		incarnation int64
		want        int
	}{{1, 0}, {2, 1}} {
		if err := tn.addConflict(t.Context(), c.incarnation, "DuplicateIdentity"); err != nil {
			t.Fatalf("judged at incarnation %d: %v", c.incarnation, err)
		}
		if n := len(tn.api.eo.Status.Conflicts); n != c.want {
			t.Errorf("judged at incarnation %d: %d conflicts, want %d", c.incarnation, n, c.want)
		}
	}
}

// Unacked conflicts freeze the record (design L432): after a round, or a
// start in the same boot, its Available block is published Frozen, and
// it is published without a taint once a round finds them acked.
func TestFrozenWhileConflictsUnacked(t *testing.T) {
	for _, c := range []struct {
		name      string
		reconcile func(*testNode) error
	}{
		{"round", func(tn *testNode) error { return tn.reconcileRound(context.Background()) }},
		{"start", func(tn *testNode) error { return tn.reconcileStart(context.Background(), tn.api.eo.DeepCopy()) }},
	} {
		tn := newStartNode(t)
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		if err := tn.addConflict(t.Context(), 1, "DuplicateIdentity"); err != nil {
			t.Fatal(err)
		}
		if err := c.reconcile(tn); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := tn.publishedDevices(t)[0].Taints; len(got) != 1 || got[0].Value != "Frozen" {
			t.Errorf("%s: taints %+v, want Frozen", c.name, got)
		}
		tn.api.eo.Spec.ConflictAck = 1
		tn.api.put(tn.api.eo.Status)
		if err := tn.reconcileRound(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := tn.publishedDevices(t)[0].Taints; len(got) != 0 {
			t.Errorf("%s: taints %+v after the ack, want none", c.name, got)
		}
	}
}

// Rows 1, 2 and 14 freeze the record too. An external record restored
// to before a transfer to this machine is row 2, which comes before the
// row 4 of its unacked conflict: a round publishes the block Frozen, and
// a start stops. Both report, in a Warning Event, the machine UUID and
// incarnation that a reenroll appends, and add one conflict, which
// freezes the older owner.
func TestFrozenRow2(t *testing.T) {
	for _, start := range []bool{false, true} {
		tn := newTestNode(t)
		dir := t.TempDir()
		if err := state.CreateDB(dir, testMachine); err != nil {
			t.Fatal(err)
		}
		db, err := state.OpenDB(dir + "/" + state.DBName)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		err = state.Update(db, func(l *state.LocalTx) error {
			return l.CreateRecord(testRecord, state.Gen{Incarnation: 2, LocalGen: 1, AckedGen: 1, FirstSeq: 1, NextSeq: 1})
		})
		if err != nil {
			t.Fatal(err)
		}
		addBlock(t, db)
		tn.Ledger = &Ledger{DB: db, Record: testRecord, Now: time.Now, GrantFiles: tn.grantFiles, StartCheck: tn.recheckStart}
		tn.api.eo = testEO()
		tn.api.put(v1alpha1.EndpointOwnershipStatus{Generation: 1, WriterIncarnation: 1,
			Conflicts: []v1alpha1.Conflict{{NodeName: tn.NodeName, MachineUUID: testMachine, Reason: "DuplicateIdentity"}}})
		// A conflict that is not written is an error, and is written later.
		tn.api.statusErrs = 1
		if start {
			if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); !errors.Is(err, reconcile.ErrRetry) {
				t.Errorf("start without the conflict: %v, want ErrRetry", err)
			}
			for range 2 {
				err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())
				if row, ok := errors.AsType[*RowError](err); !ok || row.Row != 2 {
					t.Errorf("start: %v, want row 2 refused", err)
				}
			}
		} else {
			if err := tn.reconcileRound(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
				t.Errorf("round without the conflict: %v, want ErrRetry", err)
			}
			for range 2 {
				if err := tn.reconcileRound(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if got := tn.publishedDevices(t)[0].Taints; len(got) != 1 || got[0].Value != "Frozen" {
				t.Errorf("taints %+v, want Frozen", got)
			}
		}
		want := endpoint.ReenrollReport(testRecord, testMachine, 2)
		if got := nodeEvents(t, tn.kube, endpoint.ReenrollReason); len(got) != 1 || got[0] != want {
			t.Errorf("start %t: %s Events %q, want %q", start, endpoint.ReenrollReason, got, want)
		}
		if c := tn.api.eo.Status.Conflicts; len(c) != 2 || c[1].Reason != "OlderOwner" || c[1].MachineUUID != testMachine {
			t.Errorf("start %t: conflicts %+v, want one OlderOwner added", start, c)
		}
	}
}

// A round that finds the record gone from the API server freezes it and,
// while state.db holds it, reports what an enroll gives it again (row 1).
// A record not acked yet has no incarnation to report.
func TestFrozenRow1(t *testing.T) {
	for _, acked := range []bool{true, false} {
		tn := newTestNode(t)
		if acked {
			err := state.Update(tn.Ledger.DB, func(l *state.LocalTx) error {
				return l.ChangeGen(testRecord, func(g *state.Gen) error { g.LocalGen, g.AckedGen = 1, 1; return nil })
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		tn.api.gone = true
		if err := tn.reconcileRound(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := tn.publishedDevices(t)[0].Taints; len(got) != 1 || got[0].Value != "Frozen" {
			t.Errorf("acked %t: taints %+v, want Frozen", acked, got)
		}
		var want []string
		if acked {
			want = []string{endpoint.EnrollReport(testRecord, testMachine, 1)}
		}
		if got := nodeEvents(t, tn.kube, endpoint.ReenrollReason); !slices.Equal(got, want) {
			t.Errorf("acked %t: %s Events %q, want %q", acked, endpoint.ReenrollReason, got, want)
		}
	}
}

// The Available block is published Frozen unless the last judge ran the
// table and found the record neither frozen nor to isolate.
func TestFrozenUntilChecked(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	tn.api.getErrs = 1
	if err := tn.reconcileRound(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("round with the record unread = %v, want a retry", err)
	}
	if got := tn.publishedDevices(t)[0].Taints; len(got) != 1 || got[0].Value != "Frozen" {
		t.Errorf("taints %+v with the record unread, want Frozen", got)
	}
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := tn.publishedDevices(t)[0].Taints; len(got) != 0 {
		t.Errorf("taints %+v after a round, want none", got)
	}
	st := tn.api.eo.Status
	st.Generation, st.TxnID, st.WriteID = st.Generation+3, ids.TxnID{8}.String(), ids.WriteID{6}.String()
	tn.api.put(st)
	if _, _, _, d, err := tn.judge(t.Context()); err != nil || isolation(d) == 0 {
		t.Fatalf("judge on a record ahead: row %d, %v; want a row that isolates", d.Row, err)
	}
	if got := tn.publishedDevices(t)[0].Taints; len(got) != 1 || got[0].Value != "Frozen" {
		t.Errorf("taints %+v before the isolation, want Frozen", got)
	}
}

// The start compares state.db with /run before the table; a round does
// not, so a mirror ahead leaves the block as it is.
func TestReconcileRoundIgnoresMirror(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	tn.Ledger.Mirror = t.TempDir()
	if err := state.WriteMirror(tn.Ledger.Mirror, testRecord, state.Gen{Incarnation: 1, LocalGen: 9}); err != nil {
		t.Fatal(err)
	}
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Available" || len(tn.bqs.objs) != 0 {
		t.Errorf("block %s is %q with %d BlockQuarantines, want Available with none", testBlock, b.State, len(tn.bqs.objs))
	}
}

// A relaxation the start would settle is left to its caller by a round:
// one not sent yet, and an AuthorizeStart the record shows (row 5).
func TestReconcileRoundLeavesRelaxations(t *testing.T) {
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	written := reconcile.Intent{TxnID: ids.TxnID{7}, Kind: reconcile.CoolingToAvailable, TargetGen: 2, Body: reconcile.Body{Block: testBlock, ToState: "Available"}}
	if err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) error { return tx.WriteIntent(written) }); err != nil {
		t.Fatal(err)
	}
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatal(err)
	}
	if in := tn.intents(t); len(in) != 1 || in[0].TxnID != written.TxnID || in[0].Abandoned {
		t.Errorf("intents %+v after a round, want %v open", in, written.TxnID)
	}

	tn = newTestNode(t)
	tn.mustPrepare(t)
	tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
	tn.api.lostCAS = 1
	if r := tn.authorize(t); r.Result != authority.Unavailable {
		t.Fatalf("reply %+v, want Unavailable", r)
	}
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatal(err)
	}
	in := tn.intents(t)
	if b := tn.block(t); b.State != "Prepared" || len(in) != 1 || in[0].Kind != reconcile.AuthorizeStart || in[0].State != reconcile.Sent {
		t.Errorf("block %q, intents %+v after a round; want Prepared and the AuthorizeStart still sent", b.State, in)
	}
}

// intents returns the open intents of the record.
func (tn *testNode) intents(t *testing.T) []reconcile.Intent {
	t.Helper()
	var all []reconcile.Intent
	err := tn.Ledger.update(context.Background(), func(tx *ledgerTx) (err error) { all, err = tx.Intents(); return err })
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(all, func(in reconcile.Intent) bool { return in.Abandoned })
}

// A check of the record that began before another one froze the record does
// not end that freeze. The next check does.
func TestJudgeKeepsLaterFreeze(t *testing.T) {
	tn := newServedNode(t)
	tn.api.onGet = func() {
		tn.api.getErrs = 1
		if _, err := tn.isolateStale(t.Context()); err == nil {
			t.Error("the second check read the record")
		}
	}
	for i, want := range []bool{true, false} {
		if err := tn.reconcileRound(t.Context()); err != nil || tn.frozen.Load() != want {
			t.Errorf("round %d: %v, frozen %t; want %t", i+1, err, tn.frozen.Load(), want)
		}
	}
}
