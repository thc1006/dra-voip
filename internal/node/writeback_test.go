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
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// record is a copy of the record on the API server.
func (tn *testNode) record() *v1alpha1.EndpointOwnership {
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	return tn.api.eo.DeepCopy()
}

// restore puts the record back to eo, at a new resourceVersion.
func (tn *testNode) restore(eo *v1alpha1.EndpointOwnership) {
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	tn.api.eo.Spec = *eo.Spec.DeepCopy()
	tn.api.put(eo.Status)
}

// round is what a round does about the record and its retired blocks.
func (tn *testNode) round(t *testing.T) {
	t.Helper()
	if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
		t.Logf("sync: %v", err)
	}
	if err := errors.Join(tn.reconcileRound(t.Context()), tn.RetireBlocks(t.Context()), tn.writeBack(t.Context())); err != nil {
		t.Fatal(err)
	}
}

// A record that went back to before a block was retired gets the node's
// generation in one round. The block stays Retired, also while the record
// has it in service, and is listed again once the record retires it.
func TestWriteBackRetired(t *testing.T) {
	tn := newServedNode(t)
	before := tn.record()
	tn.retireSpec()
	tn.round(t)
	if got := tn.record().Status.RetiredBlocks; len(got) != 0 {
		t.Errorf("retiredBlocks %+v before the retirement's sync, want none", got)
	}
	want := tn.syncedRetired(t)
	if want == nil {
		t.Fatal("the block was not retired")
	}
	tn.restore(before)
	tn.round(t)
	st := tn.record().Status
	if g, err := tn.gen(t); err != nil || st.Generation != int64(g.LocalGen) || g.LocalGen != g.AckedGen || len(st.RetiredBlocks) != 0 {
		t.Errorf("record %+v at local generations %+v, %v; want it at both, without the block it does not retire", st, g, err)
	}
	tn.round(t)
	if s := tn.block(t).State; s != "Retired" || len(tn.publishedDevices(t)) != 0 || tn.frozen.Load() {
		t.Errorf("block %s, %d devices published, frozen %t; want Retired, none, not frozen", s, len(tn.publishedDevices(t)), tn.frozen.Load())
	}
	if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), BlockNotAvailable) {
		t.Errorf("Prepare of the block: %v, want %s", err, BlockNotAvailable)
	}
	err := tn.Ledger.Update(func(tx reconcile.Tx) error {
		return tn.Reconcile.Tighten(tx, reconcile.Change{Block: testBlock, ToState: "Retired", Reason: "Retire"})
	})
	if err := errors.Join(err, tn.Reconcile.SyncTightenings(t.Context())); err != nil {
		t.Errorf("sync while the record has the block in service: %v", err)
	}
	tn.retireSpec()
	tn.round(t)
	rv := tn.record().ResourceVersion
	tn.round(t)
	if got := tn.record(); !slices.Equal(got.Status.RetiredBlocks, want) || got.ResourceVersion != rv {
		t.Errorf("retiredBlocks %+v, written again %t; want %+v, once", got.Status.RetiredBlocks, got.ResourceVersion != rv, want)
	}
}

// The record of a retired address is written back in a round and at a
// start, which lists its retired block. The record stays frozen.
func TestWriteBackRetiredAddress(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*testing.T, *testNode)
	}{
		{"row 8", func(_ *testing.T, tn *testNode) { tn.restore(&v1alpha1.EndpointOwnership{Spec: testEO().Spec}) }},
		{"row 12, a new boot", func(t *testing.T, tn *testNode) { tn.reboot(t) }},
		{"row 14", func(t *testing.T, tn *testNode) {
			before := tn.record()
			err := tn.Ledger.Update(func(tx reconcile.Tx) error {
				return tn.Reconcile.Tighten(tx, reconcile.Change{Block: testBlock, ToState: "Available", Reason: "Test"})
			})
			if err := errors.Join(err, tn.Reconcile.SyncTightenings(t.Context())); err != nil {
				t.Fatal(err)
			}
			tn.restore(before)
		}},
		{"row 12, the block Retired before", func(t *testing.T, tn *testNode) {
			before := tn.record()
			tn.retireSpec()
			tn.round(t)
			if tn.syncedRetired(t) == nil {
				t.Fatal("the block was not retired")
			}
			tn.restore(before)
			tn.round(t)
		}},
	} {
		for _, start := range []bool{false, true} {
			tn := newServedNode(t)
			c.setup(t, tn)
			tn.retireAddress()
			if start {
				if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
					t.Errorf("%s: start: %v", c.name, err)
				}
			}
			tn.round(t)
			tn.round(t)
			st := tn.record().Status
			if g, err := tn.gen(t); err != nil || st.Generation != int64(g.LocalGen) || g.LocalGen != g.AckedGen || st.BootNonce != tn.Reconcile.BootNonce.String() {
				t.Errorf("%s, start %t: record %+v at local generations %+v, %v; want it at both, of this boot", c.name, start, st, g, err)
			}
			if want := []v1alpha1.RetiredBlock{{Name: testBlock, Clean: true}}; !slices.Equal(st.RetiredBlocks, want) || !tn.frozen.Load() {
				t.Errorf("%s, start %t: retiredBlocks %+v, frozen %t; want %+v, frozen", c.name, start, st.RetiredBlocks, tn.frozen.Load(), want)
			}
		}
	}
}

// A record that went back to before a grant leaves the block with its
// claim, and no other claim gets it.
func TestWriteBackHeld(t *testing.T) {
	tn := newServedNode(t)
	before := tn.record()
	tn.mustPrepare(t)
	tn.restore(before)
	for range 2 {
		tn.round(t)
	}
	if b := tn.block(t); b.State != "Prepared" || b.ClaimUID != testUID || tn.frozen.Load() {
		t.Errorf("block %s of claim %q, frozen %t; want Prepared of %s, not frozen", b.State, b.ClaimUID, tn.frozen.Load(), testUID)
	}
	if _, err := tn.prepareClaim(t, testClaim(otherUID)); err == nil || !strings.Contains(err.Error(), BlockHeld) {
		t.Errorf("Prepare of another claim: %v, want %s", err, BlockHeld)
	}
}

// Only a record behind the node is written back, and none with an unacked
// conflict or while an intent is open. A start writes it back too.
func TestWriteBackRows(t *testing.T) {
	quarantine := reconcile.Change{Block: testBlock, ToState: "Quarantined", Reason: "StartingAcrossBoot"}
	for _, c := range []struct {
		name  string
		setup func(*testing.T, *testNode, *v1alpha1.EndpointOwnership)
		wrote bool
	}{
		{"row 14", func(*testing.T, *testNode, *v1alpha1.EndpointOwnership) {}, true},
		{"row 14, a tightening to sync", func(t *testing.T, tn *testNode, _ *v1alpha1.EndpointOwnership) {
			if err := tn.Ledger.Update(func(tx reconcile.Tx) error { return tn.Reconcile.Tighten(tx, quarantine) }); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"row 8", func(_ *testing.T, _ *testNode, eo *v1alpha1.EndpointOwnership) {
			eo.Status = v1alpha1.EndpointOwnershipStatus{}
		}, true},
		{"row 11, then 14", func(t *testing.T, tn *testNode, eo *v1alpha1.EndpointOwnership) {
			in := reconcile.Intent{TxnID: ids.TxnID{1}, Kind: reconcile.AddBlock, Body: reconcile.Body{Block: testBlock, ToState: "Available"}}
			if err := tn.Ledger.Update(func(tx reconcile.Tx) error { return errors.Join(tx.WriteIntent(in), tx.Abandon(in.TxnID)) }); err != nil {
				t.Fatal(err)
			}
			eo.Status.TxnID = in.TxnID.String()
		}, true},
		{"unacked conflict", func(_ *testing.T, _ *testNode, eo *v1alpha1.EndpointOwnership) {
			eo.Status.Conflicts = []v1alpha1.Conflict{{NodeName: "worker-b", MachineUUID: testUID, Reason: "OlderOwner"}}
		}, false},
		{"foreign writeID", func(_ *testing.T, _ *testNode, eo *v1alpha1.EndpointOwnership) {
			eo.Status.WriteID = ids.WriteID{7: 4, 8: 0xab}.String()
		}, false},
		{"another machine's", func(_ *testing.T, _ *testNode, eo *v1alpha1.EndpointOwnership) {
			eo.Spec.Owners[0].MachineUUID = testUID
		}, false},
		{"intent open", func(t *testing.T, tn *testNode, _ *v1alpha1.EndpointOwnership) {
			in := reconcile.Intent{TxnID: ids.TxnID{1}, Kind: reconcile.AddBlock, Body: reconcile.Body{Block: testBlock, ToState: "Available"}}
			if err := tn.Ledger.Update(func(tx reconcile.Tx) error { return tx.WriteIntent(in) }); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		for _, start := range []bool{false, true} {
			if start && !c.wrote {
				continue
			}
			tn := newServedNode(t)
			before := tn.record()
			tn.mustPrepare(t)
			c.setup(t, tn, before)
			tn.restore(before)
			if c.wrote {
				if err := tn.reconcileRound(t.Context()); err != nil || !tn.frozen.Load() {
					t.Errorf("%s: round %v, frozen %t before the write; want it frozen", c.name, err, tn.frozen.Load())
				}
			}
			write := tn.writeBack
			if start {
				write = func(ctx context.Context) error { return tn.reconcileStart(ctx, tn.record()) }
			}
			if err := write(t.Context()); err != nil {
				t.Errorf("%s, start %t: %v", c.name, start, err)
			}
			g, err := tn.gen(t)
			if err != nil {
				t.Fatal(err)
			}
			st := tn.record().Status
			if wrote := st.Generation == int64(g.LocalGen) && st.WriterIncarnation == 1; wrote != c.wrote {
				t.Errorf("%s, start %t: record %+v at local generation %d, want written %t", c.name, start, st, g.LocalGen, c.wrote)
			}
			if n := len(nodeEvents(t, tn.kube, "RecordWrittenBack")); (n == 1) != c.wrote {
				t.Errorf("%s, start %t: %d RecordWrittenBack Events, want %t", c.name, start, n, c.wrote)
			}
			if !c.wrote {
				continue
			}
			tn.round(t)
			if g, err := tn.gen(t); err != nil || g.AckedGen != g.LocalGen || tn.frozen.Load() {
				t.Errorf("%s, start %t: generations %+v, %v, frozen %t after the next round; want them equal, not frozen", c.name, start, g, err, tn.frozen.Load())
			}
		}
	}
}

// A record that went back to before its transfer to this machine freezes
// its older owner until a reenroll, which this node's write-back follows.
func TestWriteBackReenrolled(t *testing.T) {
	tn := newStartNode(t)
	older := tn.record()
	older.Spec.Owners[0] = v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 1}
	older.Status = v1alpha1.EndpointOwnershipStatus{Generation: 5, WriterIncarnation: 1, BootNonce: ids.Nonce{7}.String(), WriteID: ids.WriteID{7: 4, 8: 0xab}.String()}
	mine := v1alpha1.Owner{MachineUUID: testMachine, NodeName: "worker-a", Incarnation: 2, Reason: "transfer"}
	transferred := older.DeepCopy()
	transferred.Spec.Owners = append(transferred.Spec.Owners, mine)
	tn.restore(transferred)
	if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
		t.Fatal(err)
	}
	tn.restore(older)
	tn.round(t)
	eo := tn.record()
	e, err := external(eo)
	if err != nil {
		t.Fatal(err)
	}
	// The older owner's node, whose state.db the record matches.
	seen := reconcile.Local{MachineUUID: testUID, HasRecord: true, Incarnation: 1, LocalGen: 5, AckedGen: 5,
		NonceSeen: func(ids.Nonce) bool { return true }, WriteIDSeen: func(ids.WriteID) bool { return true }}
	if d := reconcile.Evaluate(seen, e); !frozen(d) || eo.Status.WriterIncarnation != 1 {
		t.Errorf("older owner's node at row %d, record %+v; want it frozen and the record not written", d.Row, eo.Status)
	}
	mine.Reason = "reenroll"
	eo.Spec.Owners = append(eo.Spec.Owners, mine)
	eo.Spec.ConflictAck = int64(len(eo.Status.Conflicts))
	tn.restore(eo)
	for range 2 {
		tn.round(t)
	}
	st := tn.record().Status
	if g, err := tn.gen(t); err != nil || st.WriterIncarnation != 2 || st.Generation != int64(g.LocalGen) || tn.frozen.Load() {
		t.Errorf("record %+v at %+v, %v, frozen %t; want it written at incarnation 2, not frozen", st, g, err, tn.frozen.Load())
	}
	if b := tn.block(t); b.State != "Quarantined" {
		t.Errorf("block %s, want Quarantined as the transfer left it", b.State)
	}
}
