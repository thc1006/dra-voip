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

package reconcile

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

var quarantine = Change{Block: "b", ToState: "Quarantined", Reason: "WitnessDialog"}

func TestTightenLocalOnly(t *testing.T) {
	r, l, a := withAPI()
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	if rec := l.record(); rec.local != 6 || rec.acked != 5 || rec.syncs[6] != quarantine || len(a.history) != 1 {
		t.Fatalf("record %+v, %d versions", rec, len(a.history))
	}
	if err := r.SyncTightenings(t.Context()); err != nil {
		t.Fatal(err)
	}
	rec, st := l.record(), a.latest().Status
	if rec.local != 6 || rec.acked != 6 || len(rec.syncs) != 0 || len(a.history) != 2 {
		t.Errorf("record %+v, %d versions", rec, len(a.history))
	}
	if st.Generation != 6 || st.WriteID != rec.writeIDs[len(rec.writeIDs)-1].String() || st.WriteID == lastWrite.String() {
		t.Errorf("status %+v", st)
	}
	// Nothing left to sync writes nothing.
	if err := r.SyncTightenings(t.Context()); err != nil || len(a.history) != 2 {
		t.Errorf("%d versions, %v", len(a.history), err)
	}

	// A tightening during the sync waits for the next one.
	a.onUpdate = func(context.Context, *v1alpha1.EndpointOwnership) error {
		return l.Update(func(tx Tx) error { return r.Tighten(tx, Change{Block: "c", ToState: "Cleaning"}) })
	}
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	if err := r.SyncTightenings(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rec := l.record(); rec.local != 8 || rec.acked != 7 || len(rec.syncs) != 1 || a.latest().Status.Generation != 7 {
		t.Errorf("record %+v", rec)
	}
}

func TestSyncWaitsForOpenGrantIntent(t *testing.T) {
	r, l, a := withAPI()
	// The witness and CAS of a grant took effect; its files are not
	// written yet.
	in, err := r.Relax(t.Context(), Grant, Body{Block: "c"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	versions := len(a.history)
	if err := r.SyncTightenings(t.Context()); err != nil || len(a.history) != versions {
		t.Fatalf("synced under an open grant: %v", err)
	}
	if err := l.Update(func(tx Tx) error { return r.Commit(tx, in.TxnID) }); err != nil {
		t.Fatal(err)
	}
	if err := r.SyncTightenings(t.Context()); err != nil || a.latest().Status.Generation != 7 || l.record().acked != 7 {
		t.Errorf("after the commit: generation %d, %v", a.latest().Status.Generation, err)
	}
}

func TestTightenQuarantineAbandonsOpenRelax(t *testing.T) {
	grant := Intent{TxnID: ids.TxnID{1}, Kind: Grant, TargetGen: 6, Body: Body{Block: "b"}, State: Sent}
	other := Intent{TxnID: ids.TxnID{2}, Kind: AddBlock, TargetGen: 6, Body: Body{Block: "c"}, State: Confirmed}
	init := Intent{TxnID: ids.TxnID{3}, Kind: Init7, Init: true, TargetGen: 1, State: Sent}
	l := &fakeLedger{rec: fakeRecord{local: 6, acked: 5, intents: []Intent{grant, other, init}}}
	r := New(Config{Ledger: l})
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, Change{ToState: "Quarantined"}) }); err == nil {
		t.Error("a tightening without a block")
	}
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	rec := l.record()
	if !rec.intents[0].Abandoned || rec.intents[1].Abandoned || rec.intents[2].Abandoned || rec.local != 7 {
		t.Errorf("record %+v", rec)
	}
}

// A sync adds each Retired block that status.retiredBlocks lacks and the
// spec retires, and leaves the ones it lists as they are.
func TestSyncWritesRetiredBlocks(t *testing.T) {
	r, l, a := withAPI()
	a.history[0].Status.RetiredBlocks = []v1alpha1.RetiredBlock{{Name: "d", Clean: false}}
	a.history[0].Spec.Blocks = []v1alpha1.BlockEntry{{Name: "b", Retired: true}, {Name: "c", Retired: true}, {Name: "d", Retired: true}, {Name: "e"}}
	l.rec.held = map[string]Holding{"a": {State: "Available"}, "b": {State: "Retired", RetiredClean: true},
		"c": {State: "Retired"}, "d": {State: "Retired", RetiredClean: true}, "e": {State: "Retired"}, "f": {State: "Retired"}}
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, Change{Block: "c", ToState: "Retired", Reason: "Retire"}) }); err != nil {
		t.Fatal(err)
	}
	if err := r.SyncTightenings(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []v1alpha1.RetiredBlock{{Name: "d", Clean: false}, {Name: "b", Clean: true}, {Name: "c", Clean: false}}
	if got := a.latest().Status.RetiredBlocks; !slices.Equal(got, want) {
		t.Errorf("retiredBlocks %+v, want %+v", got, want)
	}
}

func TestSyncChecksBase(t *testing.T) {
	r, l, a := withAPI()
	a.history[0].Spec.Owners[1].MachineUUID = otherMachine
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	if err := r.SyncTightenings(t.Context()); !errors.Is(err, ErrTable) || len(a.history) != 1 || l.record().acked != 5 {
		t.Errorf("%d versions, %v", len(a.history), err)
	}
}

func TestRelaxSyncsTighteningFirst(t *testing.T) {
	r, l, a := withAPI()
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	var gens []int64
	a.onUpdate = func(_ context.Context, eo *v1alpha1.EndpointOwnership) error {
		gens = append(gens, eo.Status.Generation)
		return nil
	}
	in, err := r.Relax(t.Context(), Grant, Body{Block: "c"}, nil)
	if err != nil || in.TargetGen != 7 || len(gens) != 3 || gens[0] != 6 || gens[1] != 6 || gens[2] != 7 {
		t.Errorf("intent %+v, writes at generations %v: %v", in, gens, err)
	}
}

func TestSyncCatchesUpAfterLostReply(t *testing.T) {
	r, l, a := withAPI()
	a.loseReply = func(*v1alpha1.EndpointOwnership) bool { return true }
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	if err := r.SyncTightenings(t.Context()); err == nil || l.record().acked != 5 {
		t.Fatalf("lost answer: ackedGen %d, %v", l.record().acked, err)
	}
	a.loseReply = nil
	versions := len(a.history)
	if err := r.SyncTightenings(t.Context()); err != nil || l.record().acked != 6 || len(a.history) != versions {
		t.Errorf("caught up: ackedGen %d, %d new versions, %v", l.record().acked, len(a.history)-versions, err)
	}

	// With a later tightening, the catch-up is followed by its write.
	a.loseReply = func(*v1alpha1.EndpointOwnership) bool { return true }
	for range 2 {
		if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
			t.Fatal(err)
		}
		_ = r.SyncTightenings(t.Context())
		a.loseReply = nil
	}
	if rec := l.record(); rec.local != 8 || rec.acked != 8 || len(rec.syncs) != 0 || a.latest().Status.Generation != 8 {
		t.Errorf("record %+v, generation %d", rec, a.latest().Status.Generation)
	}

	// A generation past localGen is row 13, not a lost answer.
	r, l, a = withAPI()
	a.history[0].Status.Generation = 9
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	if err := r.SyncTightenings(t.Context()); !errors.Is(err, ErrTable) || l.record().acked != 5 {
		t.Errorf("generation past localGen: ackedGen %d, %v", l.record().acked, err)
	}
}

// Before row 7's CAS takes effect the external generation is the older
// incarnation's, and no sync of the last owner's. The Reconciler is at the
// last owner's incarnation once that CAS went out.
func TestSyncBeforeInit7(t *testing.T) {
	owners := append(base().Spec.Owners, v1alpha1.Owner{MachineUUID: thisMachine, Incarnation: 3})
	for _, c := range []struct {
		name        string
		owners      []v1alpha1.Owner
		incarnation int64
	}{
		{"before the CAS", owners, 2},
		{"after a failed CAS", owners, 3},
		{"no owner", nil, 2},
	} {
		r, l, a := withAPI()
		r.Incarnation = c.incarnation
		a.history[0].Spec.Owners, a.history[0].Status.Generation = c.owners, 1
		l.rec.local, l.rec.acked = 1, 0
		if err := r.SyncTightenings(t.Context()); !errors.Is(err, ErrTable) || l.record().acked != 0 || len(a.history) != 1 {
			t.Errorf("%s: ackedGen %d, %d versions, %v; want 0, 1, ErrTable", c.name, l.record().acked, len(a.history), err)
		}
	}
}

// A tightening abandons the relaxation of its block wherever that is among
// the intents, and no other.
func TestTightenAmongIntents(t *testing.T) {
	r, l, _ := withAPI()
	l.rec.intents = []Intent{
		{TxnID: ids.TxnID{1}, Abandoned: true, Body: Body{Block: "b"}},
		{TxnID: ids.TxnID{2}, Body: Body{Block: "c"}},
		{TxnID: ids.TxnID{3}, Body: Body{Block: "b"}},
	}
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	if in := l.record().intents; in[1].Abandoned || !in[2].Abandoned {
		t.Errorf("intents %+v, want that of c open and that of b abandoned", in)
	}
}

// A record at a generation not acked yet, but written by another node, is
// no lost answer.
func TestSyncForeignWriteID(t *testing.T) {
	r, l, a := withAPI()
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	a.history[0].Status.Generation, a.history[0].Status.WriteID = 6, ids.WriteID{7: 9, 8: 0xff}.String()
	if err := r.SyncTightenings(t.Context()); !errors.Is(err, ErrTable) || l.record().acked != 5 || len(a.history) != 1 {
		t.Errorf("ackedGen %d, %d versions, %v; want nothing acked or written", l.record().acked, len(a.history), err)
	}
}
