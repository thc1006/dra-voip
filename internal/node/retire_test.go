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
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// newServedNode is newStartNode after its first start, which initialized
// the record.
func newServedNode(t *testing.T) *testNode {
	t.Helper()
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	return tn
}

// retireSpec has the record list testBlock retired.
func (tn *testNode) retireSpec() {
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	tn.api.eo.Spec = testEO().Spec
	tn.api.eo.Spec.Blocks[0].Retired = true
	tn.api.put(tn.api.eo.Status)
}

// retireAddress has the record retire its address.
func (tn *testNode) retireAddress() {
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	tn.api.eo.Spec = testEO().Spec
	tn.api.eo.Spec.Retired = true
	tn.api.put(tn.api.eo.Status)
}

// publishedDevices is what the node publishes of its record now.
func (tn *testNode) publishedDevices(t *testing.T) []resourceapi.Device {
	t.Helper()
	var entries []publish.Entry
	err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) (err error) { entries, _, _, err = tn.entries(tx, onAnyHost); return err })
	if err != nil {
		t.Fatal(err)
	}
	return publish.Resources(tn.NodeName, entries).Pools[tn.NodeName].Slices[0].Devices
}

// syncedRetired syncs tn's tightenings and returns status.retiredBlocks.
func (tn *testNode) syncedRetired(t *testing.T) []v1alpha1.RetiredBlock {
	t.Helper()
	if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
		t.Fatal(err)
	}
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	return tn.api.eo.Status.RetiredBlocks
}

// An Available block the record retires is Retired, clean, after the
// next round, neither published nor granted (design L99, L246), and
// listed clean in status.retiredBlocks once synced.
func TestRetireAvailable(t *testing.T) {
	tn := newServedNode(t)
	tn.retireSpec()
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Retired" || b.RetiredFrom != "Available" || !b.RetiredClean {
		t.Errorf("block %s from %q, clean %v; want Retired clean from Available", b.State, b.RetiredFrom, b.RetiredClean)
	}
	if g, err := tn.gen(t); err != nil || g.LocalGen != g.AckedGen+1 {
		t.Errorf("gen %+v, %v; want the retirement to sync", g, err)
	}
	if got, want := tn.syncedRetired(t), []v1alpha1.RetiredBlock{{Name: testBlock, Clean: true}}; !slices.Equal(got, want) {
		t.Errorf("retiredBlocks %+v, want %+v", got, want)
	}
	if d := tn.publishedDevices(t); len(d) != 0 {
		t.Errorf("published %d devices, want none", len(d))
	}
	if _, err := tn.prepare(t); err == nil || errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), BlockNotAvailable) {
		t.Errorf("Prepare = %v, want %s", err, BlockNotAvailable)
	}
}

// A block retired before the node added it is Retired, clean, after one
// relaxation, and listed so, unless a socket or a call may hold it, its
// quarantine is not stored yet, its address retired or was transferred, or
// the status lists it already.
func TestRetireBeforeAdded(t *testing.T) {
	for _, c := range []struct {
		name    string
		setup   func(tn *testNode)
		state   string // "" if not stored
		listed  []bool // clean, of the block in status.retiredBlocks
		refused string // what AddBlocks returns
	}{
		{"free", func(*testNode) {}, "Retired", []bool{true}, ""},
		{"socket on its media", func(tn *testNode) {
			tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:20300", 77)}
		}, "", nil, "20300"},
		{"scan incomplete", func(tn *testNode) { tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: {}} }, "", nil, "scan"},
		{"call on its set", func(tn *testNode) {
			tn.api.counts = []v1alpha1.WitnessCount{{SetID: tn.api.eo.Spec.Blocks[1].KamailioSetID, ClaimUID: "claim-x",
				Epoch: ids.EpochID{9}.String(), Dialogs: 1, Established: 1}}
		}, "Quarantined", nil, "WitnessDialog"},
		{"quarantine not stored", func(tn *testNode) {
			tn.unstored = map[string]string{tn.api.eo.Spec.Blocks[1].Name: "WitnessDialog"}
		}, "Quarantined", nil, ""},
		{"address retired", func(tn *testNode) { tn.api.eo.Spec.Retired = true }, "", nil, ""},
		{"address transferred", func(tn *testNode) {
			o := tn.api.eo.Spec.Owners
			tn.api.eo.Spec.Owners = []v1alpha1.Owner{{MachineUUID: "machine-0", NodeName: "worker-0"}, o[0]}
		}, "", nil, ""},
		{"entry that does not parse", func(tn *testNode) { tn.api.eo.Spec.Blocks[1].MediaLast = 1 }, "", nil, ""},
		{"listed already", func(tn *testNode) {
			tn.api.eo.Status.RetiredBlocks = []v1alpha1.RetiredBlock{{Name: tn.api.eo.Spec.Blocks[1].Name}}
		}, "", []bool{false}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn := newTestNode(t)
			eo, b := grownEO(t, 20256)
			eo.Spec.Blocks[1].Retired = true
			tn.api.eo.Spec = eo.Spec
			c.setup(tn)
			name := endpoint.DeviceName(b)
			err := tn.AddBlocks(t.Context())
			if (err == nil) != (c.refused == "") || err != nil && !strings.Contains(err.Error(), c.refused) {
				t.Errorf("AddBlocks = %v, want %q", err, c.refused)
			}
			if err := tn.writeBack(t.Context()); err != nil {
				t.Fatal(err)
			}
			got, ok := tn.stored(t, name)
			if got.State != c.state || ok && got.State == "Retired" && (got.RetiredFrom != "Available" || !got.RetiredClean) {
				t.Errorf("block %+v, want %q, clean from Available if Retired", got, c.state)
			}
			var listed []bool
			for _, r := range tn.record().Status.RetiredBlocks {
				if r.Name == name {
					listed = append(listed, r.Clean)
				}
			}
			if !slices.Equal(listed, c.listed) {
				t.Errorf("listed with clean %v, want %v", listed, c.listed)
			}
			writes := len(tn.api.history)
			if err := tn.AddBlocks(t.Context()); c.refused == "" && (err != nil || len(tn.api.history) != writes) {
				t.Errorf("second round: %v, %d status writes; want none", err, len(tn.api.history)-writes)
			}
		})
	}
}

// A block retired before it was added is left as it is while an unretired
// one could not work next to it, so that one goes on, added before or not.
func TestRetireBeforeAddedCollides(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(e *v1alpha1.BlockEntry, first v1alpha1.BlockEntry)
	}{
		{"same gate", func(e *v1alpha1.BlockEntry, first v1alpha1.BlockEntry) { e.GateIngress = first.GateIngress }},
		{"same set ID", func(e *v1alpha1.BlockEntry, first v1alpha1.BlockEntry) { e.KamailioSetID = first.KamailioSetID }},
		{"gate in its media", func(e *v1alpha1.BlockEntry, first v1alpha1.BlockEntry) { e.GateIngress.Port = int32(first.MediaFirst) }},
	} {
		// collide appends to eo a retired block that collides with block i.
		collide := func(t *testing.T, eo *v1alpha1.EndpointOwnership, i int, media int64, k int32) string {
			grow(t, eo, media, k)
			e := &eo.Spec.Blocks[len(eo.Spec.Blocks)-1]
			c.change(e, eo.Spec.Blocks[i])
			b, _ := endpoint.ParseBlockEntry(eo.Spec, *e)
			e.Name, e.Retired = endpoint.DeviceName(b), true
			if _, err := endpoint.ParseBlockEntry(eo.Spec, *e); err != nil {
				t.Fatal(err)
			}
			return e.Name
		}
		t.Run(c.name+"/added before", func(t *testing.T) {
			tn := newTestNode(t)
			eo := testEO()
			retired := collide(t, &eo, 0, 20256, 1)
			tn.api.eo.Spec = eo.Spec
			if err := tn.AddBlocks(t.Context()); err != nil {
				t.Fatal(err)
			}
			if b, ok := tn.stored(t, retired); ok {
				t.Errorf("retired block stored %s, want it left out", b.State)
			}
			tn.mustPrepare(t)
		})
		t.Run(c.name+"/both new", func(t *testing.T) {
			tn := newTestNode(t)
			eo, first := grownEO(t, 20256)
			retired := collide(t, &eo, 1, 20512, 2)
			tn.api.eo.Spec = eo.Spec
			if err := tn.AddBlocks(t.Context()); err != nil {
				t.Fatal(err)
			}
			if b, _ := tn.stored(t, endpoint.DeviceName(first)); b.State != "Available" {
				t.Errorf("unretired block %q, want Available", b.State)
			}
			if b, ok := tn.stored(t, retired); ok {
				t.Errorf("retired block stored %s, want it left out", b.State)
			}
		})
	}
}

// Each block that the record does not list gets an Event, whatever its
// state, and stays as it is.
func TestRetireBlocksUnlisted(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t, 20256)
	tn.api.eo.Spec = eo.Spec
	if err := tn.AddBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	tn.setBlock(t, "Quarantined", false)
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := tn.nodeEvents(t, "BlockNotInRecord"); len(got) != 0 {
		t.Errorf("BlockNotInRecord Events %q for listed blocks, want none", got)
	}
	tn.api.mu.Lock()
	tn.api.eo.Spec.Blocks = nil
	tn.api.mu.Unlock()
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	other := endpoint.DeviceName(b)
	got := strings.Join(tn.nodeEvents(t, "BlockNotInRecord"), "\n")
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, "block "+testBlock+",") || !strings.Contains(got, "block "+other+",") {
		t.Errorf("BlockNotInRecord Events %q, want one for %s and one for %s", got, testBlock, other)
	}
	list, err := tn.kube.CoreV1().Events(metav1.NamespaceDefault).List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range list.Items {
		if ev.Reason == "BlockNotInRecord" && ev.Type != corev1.EventTypeWarning {
			t.Errorf("Event of type %s, want Warning", ev.Type)
		}
	}
	if s, _ := tn.stored(t, other); tn.block(t).State != "Quarantined" || s.State != "Available" {
		t.Errorf("blocks %s and %s, want Quarantined and Available", tn.block(t).State, s.State)
	}
}

// A block that the record retires gets no BlockNotInRecord Event.
func TestRetireBlocksRetiredNoEvent(t *testing.T) {
	tn := newServedNode(t)
	tn.retireBlock(testBlock)
	if err := tn.RetireBlocks(t.Context()); err != nil || tn.block(t).State != "Retired" {
		t.Fatalf("RetireBlocks: %v, block %s; want Retired", err, tn.block(t).State)
	}
	if got := tn.nodeEvents(t, "BlockNotInRecord"); len(got) != 0 {
		t.Errorf("BlockNotInRecord Events %q, want none", got)
	}
}

// An Untrusted block that is still Available is published Frozen.
func TestPublishUntrustedFrozen(t *testing.T) {
	tn, pb, other, taints := publishAvailable(t)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, other, func(b *state.BlockRecord) error { b.Untrusted = true; return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	want := taintsPlugin{testBlock: "", other: "Frozen"}
	if err := pb.taint(t.Context(), tn.Node); err != nil || !maps.Equal(taints, want) {
		t.Errorf("published taints %v, %v; want %v", taints, err, want)
	}
	clear(taints)
	pb.entries = nil
	pb.republish(t, tn)
	if !maps.Equal(taints, want) {
		t.Errorf("published taints %v in full, want %v", taints, want)
	}
}

// RetireBlocks drops a noted block only once it compared the record's list,
// as read after the note, with state.db.
func TestRetireBlocksKeepsNoted(t *testing.T) {
	setAcked := func(t *testing.T, tn *testNode, acked uint64) {
		if err := tn.Ledger.Update(func(tx reconcile.Tx) error { return tx.SetGens(1, acked) }); err != nil {
			t.Fatal(err)
		}
	}
	for name, retire := range map[string]func(t *testing.T, tn *testNode) error{
		"noted again after the read": func(t *testing.T, tn *testNode) error {
			tn.api.onGet = func() { tn.withhold(testBlock) }
			return tn.RetireBlocks(t.Context())
		},
		"record not initialized": func(t *testing.T, tn *testNode) error {
			setAcked(t, tn, 0)
			defer setAcked(t, tn, 1)
			return tn.RetireBlocks(t.Context())
		},
	} {
		t.Run(name, func(t *testing.T) {
			tn := newServedNode(t)
			tn.withhold(testBlock)
			if err := retire(t, tn); err != nil || !tn.blockFrozen(testBlock) {
				t.Errorf("RetireBlocks: %v, block frozen %t; want it frozen", err, tn.blockFrozen(testBlock))
			}
			if err := tn.RetireBlocks(t.Context()); err != nil || tn.blockFrozen(testBlock) {
				t.Errorf("next RetireBlocks: %v, block frozen %t; want it not frozen", err, tn.blockFrozen(testBlock))
			}
		})
	}
}

// RetireBlocks keeps a block noted since its read next to the one that it
// found itself.
func TestRetireBlocksAddsToNoted(t *testing.T) {
	tn, other := startTwo(t)
	tn.unlist(other)
	tn.api.onGet = func() { tn.withhold(testBlock) }
	if err := tn.RetireBlocks(t.Context()); err != nil || !tn.blockFrozen(testBlock) || !tn.blockFrozen(other) {
		t.Errorf("RetireBlocks: %v, noted %q; want both blocks", err, *tn.withheld.Load())
	}
}

// RetireBlocks drops the note of a block that is listed again, also while a
// check runs on a record with a Retired block.
func TestRetireBlocksBesideCheck(t *testing.T) {
	tn, other := startTwo(t)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, other, func(b *state.BlockRecord) error { b.State, b.RetiredFrom = "Retired", "Available"; return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.unlist(other)
	tn.withhold(testBlock)
	tn.api.onGet = func() {
		if _, _, _, _, err := tn.judge(t.Context()); err != nil {
			t.Error(err)
		}
	}
	if err := tn.RetireBlocks(t.Context()); err != nil || tn.blockFrozen(testBlock) {
		t.Errorf("RetireBlocks: %v, block frozen %t; want it not frozen", err, tn.blockFrozen(testBlock))
	}
}

// Blocks noted at once are all kept, and one that the record does not list
// stays noted while RetireBlocks runs next to other notes.
func TestWithholdAtOnce(t *testing.T) {
	tn, other := startTwo(t)
	var wg sync.WaitGroup
	const notes = 50
	for i := range notes {
		wg.Go(func() { tn.withhold(fmt.Sprint(i)) })
	}
	wg.Wait()
	if got := *tn.withheld.Load(); len(got) != notes {
		t.Errorf("noted %q, want %d blocks", got, notes)
	}
	tn.unlist(other)
	tn.withhold(other)
	for range notes {
		wg.Go(func() { tn.withhold(testBlock) })
		wg.Go(func() {
			if err := tn.RetireBlocks(t.Context()); err != nil || !tn.blockFrozen(other) {
				t.Errorf("RetireBlocks: %v, block frozen %t; want it frozen", err, tn.blockFrozen(other))
			}
		})
	}
	wg.Wait()
}

// An Available block is published Frozen while the record does not list
// it, as last read, and a block that it lists is not.
func TestPublishUnlisted(t *testing.T) {
	tn := newTestNode(t)
	eo, _ := grownEO(t, 20256)
	tn.api.eo.Spec = eo.Spec
	if err := tn.AddBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		listed []v1alpha1.BlockEntry
		errs   int // failed reads
		want   int // Frozen
	}{
		{"both listed", eo.Spec.Blocks, 0, 0},
		{"one not listed", eo.Spec.Blocks[:1], 0, 1},
		{"record not read", eo.Spec.Blocks, 1, 1},
		{"listed again", eo.Spec.Blocks, 0, 0},
	} {
		tn.api.eo.Spec.Blocks, tn.api.getErrs = c.listed, c.errs
		if err := tn.RetireBlocks(t.Context()); (err != nil) != (c.errs > 0) {
			t.Fatalf("%s: RetireBlocks = %v", c.name, err)
		}
		var frozen []string
		for _, d := range tn.publishedDevices(t) {
			if len(d.Taints) == 1 && d.Taints[0].Value == "Frozen" {
				frozen = append(frozen, d.Name)
			}
		}
		if len(frozen) != c.want || c.want == 1 && frozen[0] != eo.Spec.Blocks[1].Name {
			t.Errorf("%s: %q Frozen, want %d", c.name, frozen, c.want)
		}
	}
}

// A Prepare after the record retires the block is refused by the base its
// grant reads (design L246, L698).
func TestPrepareRetiredInBase(t *testing.T) {
	tn := newTestNode(t)
	tn.retireSpec()
	if _, err := tn.prepare(t); err == nil || errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), "is retired") {
		t.Errorf("Prepare = %v, want the block retired", err)
	}
	if open := tn.intents(t); len(open) != 0 {
		t.Errorf("intents %+v, want none", open)
	}
	if b := tn.block(t); b.State != "Available" || b.ClaimUID != "" {
		t.Errorf("block %s held by %q, want Available with no holder", b.State, b.ClaimUID)
	}
}

// A grant whose CAS went out before the round keeps the block.
func TestRetireWaitsForGrant(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Sent)
	tn.retireSpec()
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Available" {
		t.Errorf("block %s, want Available", b.State)
	}
	if open := tn.intents(t); len(open) != 1 || open[0].TxnID != in.TxnID {
		t.Errorf("intents %+v, want the grant's", open)
	}
}

// A running node leaves a block out of its slices once the record
// retires it.
func TestRunRetiresBlock(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	tn.retireSpec()
	r.devices(t, 0)
}

// A node whose address is retired runs on after a restart in a new boot,
// and its block is retired and listed.
func TestRunRetiredAddress(t *testing.T) {
	t.Parallel()
	tn, dir := newTestNode(t), t.TempDir()
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	tn.retireAddress()
	tn.BootID = otherUID
	r = startRunIn(t, tn, dir)
	for deadline := time.Now().Add(publishWait); len(tn.record().Status.RetiredBlocks) != 1; time.Sleep(20 * time.Millisecond) {
		if len(r.done) > 0 || time.Now().After(deadline) {
			t.Fatalf("record %+v, Run %v; want its block retired and Run running", tn.record().Status, r.stop())
		}
	}
	r.devices(t, 0)
}

// A node that never served its record before the address retired runs,
// publishes no block, adds none and answers Unprepare.
func TestRunRetiredAddressNeverServed(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.eo.Spec.Retired = true
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	before := tn.record()
	r := startRun(t, tn)
	r.devices(t, 0)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Errorf("Unprepare: %v", err)
	}
	if _, err := tn.prepare(t); err == nil {
		t.Error("Prepare succeeded")
	}
	if err := r.stop(); err != nil || tn.record().ResourceVersion != before.ResourceVersion {
		t.Errorf("Run %v, record %+v; want no error and the record as it was", err, tn.record().Status)
	}
}

// A block the record retires while Cooling cools on, and is Retired,
// clean, where it would be Available (design L699).
func TestRetireCooling(t *testing.T) {
	tn := newTestNode(t)
	tn.cooling(t, 5)
	tn.retireSpec()
	if err := tn.RetireBlocks(t.Context()); err != nil || tn.block(t).State != "Cooling" {
		t.Fatalf("RetireBlocks: %v, block %s; want Cooling", err, tn.block(t).State)
	}
	tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
	if err := tn.FinishCooling(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Retired" || b.RetiredFrom != "Cooling" || !b.RetiredClean {
		t.Errorf("block %s from %q, clean %v; want Retired clean from Cooling", b.State, b.RetiredFrom, b.RetiredClean)
	}
	if d := tn.publishedDevices(t); len(d) != 0 {
		t.Errorf("published %d devices, want none", len(d))
	}
	if open := tn.intents(t); len(open) != 0 {
		t.Errorf("intents %+v, want none", open)
	}
}

// A Quarantined block stays Quarantined until the record retires it, and
// then is Retired, not clean, not published (design L715), and listed
// not clean in status.retiredBlocks once synced.
func TestRetireQuarantined(t *testing.T) {
	tn := newTestNode(t)
	tn.quarantineLate(t)
	if err := tn.RetireBlocks(t.Context()); err != nil || tn.block(t).State != "Quarantined" {
		t.Fatalf("RetireBlocks: %v, block %s; want Quarantined", err, tn.block(t).State)
	}
	tn.retireSpec()
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Retired" || b.RetiredFrom != "Quarantined" || b.RetiredClean {
		t.Errorf("block %s from %q, clean %v; want Retired not clean from Quarantined", b.State, b.RetiredFrom, b.RetiredClean)
	}
	if d := tn.publishedDevices(t); len(d) != 0 {
		t.Errorf("published %d devices, want none", len(d))
	}
	if got, want := tn.syncedRetired(t), []v1alpha1.RetiredBlock{{Name: testBlock, Clean: false}}; !slices.Equal(got, want) {
		t.Errorf("retiredBlocks %+v, want %+v", got, want)
	}
}

// A block that the record does not list is granted once the record lists
// it, and the claim may ask again until then.
func TestPrepareUnlisted(t *testing.T) {
	tn := newServedNode(t)
	blocks := tn.api.eo.Spec.Blocks
	tn.api.eo.Spec.Blocks = nil
	if _, err := tn.prepare(t); !errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), "does not list block") {
		t.Errorf("Prepare without the block in the record: %v, want a retry", err)
	}
	if b := tn.block(t); b.State != "Available" {
		t.Errorf("block %s, want Available", b.State)
	}
	tn.api.eo.Spec.Blocks = blocks
	if _, err := tn.prepare(t); err != nil {
		t.Errorf("Prepare of the listed block: %v", err)
	}
}

// A record that retires its address retires each block the node holds,
// and the node grants none.
func TestRetireAddress(t *testing.T) {
	for _, c := range []struct {
		from  string
		clean bool
	}{{"Available", true}, {"Cooling", true}, {"Quarantined", false}} {
		t.Run(c.from, func(t *testing.T) {
			tn := newServedNode(t)
			switch c.from {
			case "Cooling":
				tn.cooling(t, 5)
				tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
			case "Quarantined":
				tn.quarantineLate(t)
			}
			tn.retireAddress()
			if c.from == "Available" {
				if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), "is retired") {
					t.Errorf("Prepare = %v, want the block retired", err)
				}
			}
			if err := errors.Join(tn.FinishCooling(t.Context()), tn.RetireBlocks(t.Context())); err != nil {
				t.Fatal(err)
			}
			if b := tn.block(t); b.State != "Retired" || b.RetiredFrom != c.from || b.RetiredClean != c.clean {
				t.Errorf("block %s from %q, clean %v; want Retired, clean %v", b.State, b.RetiredFrom, b.RetiredClean, c.clean)
			}
		})
	}
}

// The address's blocks retire each in its own time, and status.retiredBlocks
// gets them all. One that the node does not hold yet is not added.
func TestRetireAddressBlocks(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t, 20256)
	tn.api.eo.Spec = eo.Spec
	if err := tn.AddBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	tn.cooling(t, 5)
	third := grow(t, &eo, 20512, 2)
	eo.Spec.Retired = true
	tn.api.eo.Spec = eo.Spec
	tn.api.put(tn.api.eo.Status)
	name := endpoint.DeviceName(b)
	for _, want := range [][]v1alpha1.RetiredBlock{{{Name: name, Clean: true}}, {{Name: name, Clean: true}, {Name: testBlock, Clean: true}}} {
		if err := errors.Join(tn.AddBlocks(t.Context()), tn.FinishCooling(t.Context()), tn.RetireBlocks(t.Context())); err != nil {
			t.Fatal(err)
		}
		if got := tn.syncedRetired(t); !slices.Equal(got, want) {
			t.Errorf("retiredBlocks %+v, want %+v", got, want)
		}
		tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
	}
	if _, ok := tn.stored(t, endpoint.DeviceName(third)); ok {
		t.Error("a block was added")
	}
}

// A block whose address retires by the time the base is read again is not
// added. One whose CAS answer was lost before is stored Retired, clean.
func TestAddBlockAddressRetired(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t, 20256)
	tn.api.eo.Spec = eo.Spec
	tn.api.eo.Spec.Retired = true
	if err := tn.addBlock(t.Context(), b); err == nil || !strings.Contains(err.Error(), "unretired") {
		t.Errorf("addBlock = %v, want refused as retired", err)
	}
	tn = newTestNode(t)
	tn.api.eo.Spec = eo.Spec
	tn.api.lostCAS = 1
	if err := tn.AddBlocks(t.Context()); !errors.Is(err, reconcile.ErrUnknown) {
		t.Fatalf("first round: %v, want an unknown CAS outcome", err)
	}
	tn.api.eo.Spec.Retired = true
	tn.api.put(tn.api.eo.Status)
	err := errors.Join(tn.Reconcile.SyncTightenings(t.Context()), tn.FinishCooling(t.Context()))
	if got, ok := tn.stored(t, endpoint.DeviceName(b)); err != nil || got.State != "Retired" || !got.RetiredClean {
		t.Errorf("next round: %v, block %+v, stored %v; want Retired clean", err, got, ok)
	}
}

// An added block whose CAS the record no longer shows once its address
// retires is not committed. As another writer wrote the record, it is
// stored Retired, not clean.
func TestAddBlockRetiredOverwritten(t *testing.T) {
	tn := newServedNode(t)
	eo, b := grownEO(t, 20256)
	tn.api.eo.Spec = eo.Spec
	tn.api.lostCAS = 1
	if err := tn.AddBlocks(t.Context()); !errors.Is(err, reconcile.ErrUnknown) {
		t.Fatalf("first round: %v, want an unknown CAS outcome", err)
	}
	if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
		t.Fatal(err)
	}
	now := tn.record()
	now.Spec.Retired, now.Status.WriteID = true, ids.WriteID{7: 9, 8: 0xab}.String()
	tn.restore(now)
	if err := tn.FinishCooling(t.Context()); !errors.Is(err, errNotShown) {
		t.Errorf("next round: %v, want %v", err, errNotShown)
	}
	tn.round(t)
	tn.round(t)
	if got, ok := tn.stored(t, endpoint.DeviceName(b)); got.State != "Retired" || got.RetiredClean {
		t.Errorf("block %+v, stored %v; want Retired, not clean", got, ok)
	}
}

// What a start checks before the table isolates the blocks of a retired
// address as it does others: a lost last commit, taken as row 13, and a last
// owner that is another machine on another node, taken as row 3.
func TestStartIsolatesRetiredAddress(t *testing.T) {
	for _, row := range []int{3, 13} {
		tn := newStartNode(t)
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Fatal(err)
		}
		tn.api.eo.Spec.Retired = true
		if row == 3 {
			o := &tn.api.eo.Spec.Owners[0]
			o.MachineUUID, o.NodeName = testUID, "worker-b"
		} else {
			tn.lostCommit = filepath.Join(t.TempDir(), "lost-commit")
		}
		err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy())
		if _, refused := errors.AsType[*RowError](err); refused != (row == 3) || !refused && err != nil {
			t.Errorf("row %d: %v", row, err)
		}
		if got := tn.block(t).State; got != "Quarantined" {
			t.Errorf("row %d: block %s, want Quarantined", row, got)
		}
	}
}

// On the record of a retired address no row of the table isolates the
// blocks or initializes the record, at a start or in a round. A start ends
// only if another machine owns the record.
func TestStartRetiredAddressRows(t *testing.T) {
	for _, row := range []int{2, 3, 4, 6, 7, 9, 10, 13} {
		t.Run(fmt.Sprintf("row %d", row), func(t *testing.T) {
			tn := newStartNode(t)
			if row != 6 {
				tn.toRow(t, row)
			}
			switch row {
			case 2:
				tn.api.eo.Spec.Owners[0].Incarnation = 0
			case 4:
				tn.api.eo.Status.Conflicts = []v1alpha1.Conflict{{NodeName: "worker-b", MachineUUID: testUID, Reason: "OlderOwner"}}
			}
			tn.api.eo.Spec.Retired = true
			tn.api.put(tn.api.eo.Status)
			before, relay := tn.record(), tn.relayOnGate(t)
			err := tn.reconcileStart(t.Context(), tn.record())
			if refused, ok := errors.AsType[*RowError](err); ok != (row == 3) || ok && refused.Row != 3 || !ok && err != nil {
				t.Errorf("start: %v", err)
			}
			if err := tn.reconcileRound(t.Context()); err != nil {
				t.Errorf("round: %v", err)
			}
			if got := tn.record(); got.ResourceVersion != before.ResourceVersion || !tn.frozen.Load() {
				t.Errorf("record %+v, frozen %t; want %+v, frozen", got.Status, tn.frozen.Load(), before.Status)
			}
			if b, ok := tn.stored(t, testBlock); !ok || b.State != "Available" {
				t.Errorf("block %q, stored %t; want it Available", b.State, ok)
			}
			err = waitKilled(relay)
			if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGTERM {
				t.Errorf("relay ended with %v, want this test's SIGTERM", err)
			}
		})
	}
}

// A block that a start marked Untrusted is not granted, and is Quarantined
// once the record is initialized and its address is not retired.
func TestStartRetiredAddressStateLost(t *testing.T) {
	tn := newStartNode(t)
	first := tn.record()
	tn.toRow(t, 9)
	tn.retireAddress()
	if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
		t.Fatal(err)
	}
	tn.restore(first)
	if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
		t.Fatal(err)
	}
	if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), "not trusted") {
		t.Errorf("Prepare = %v, want the block not trusted", err)
	}
	tn.round(t)
	if b := tn.block(t); b.State != "Quarantined" {
		t.Errorf("block %s, want Quarantined", b.State)
	}
}

// Prepare refuses a claim that an earlier owner retired, also if the first
// start as the new owner was on the record of a retired address.
func TestStartRetiredAddressTransfer(t *testing.T) {
	tn := newStartNode(t)
	tn.transferHere()
	eo := tn.record()
	eo.Spec.Owners[0].MachineUUID, eo.Spec.Owners[0].RetiredClaimUIDs = testUID, []string{testUID}
	eo.Status.Generation, eo.Status.WriterIncarnation = 3, 1
	tn.Reconcile.Incarnation = 2
	retired := eo.DeepCopy()
	retired.Spec.Retired = true
	for _, r := range []*v1alpha1.EndpointOwnership{retired, eo} {
		tn.restore(r)
		if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
			t.Fatal(err)
		}
	}
	if b := tn.block(t); b.State != "Quarantined" {
		t.Errorf("block %s, want Quarantined", b.State)
	}
	if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Errorf("Prepare = %v, want the claim retired", err)
	}
}

// A local record that acked no generation takes the incarnation of the last
// owner shown, and its blocks are Quarantined. Row 9, with a generation,
// adds a conflict, which freezes the record.
func TestStartRetiredAddressOlderOwner(t *testing.T) {
	for _, gen := range []int64{0, 3} {
		tn := newStartNode(t)
		old := tn.record()
		if old.Status.Generation = gen; gen > 0 {
			old.Status.WriterIncarnation = 1
		}
		tn.restore(old)
		tn.transferHere()
		eo := tn.record()
		eo.Spec.Retired = true
		for _, r := range []*v1alpha1.EndpointOwnership{eo, old} {
			tn.restore(r)
			if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
				t.Fatal(err)
			}
		}
		tn.round(t)
		if g, err := tn.gen(t); err != nil || g.Incarnation != 1 || tn.frozen.Load() != (gen > 0) {
			t.Errorf("generation %d: record %+v, %v, frozen %t; want incarnation 1, frozen %t", gen, g, err, tn.frozen.Load(), gen > 0)
		}
		if b := tn.block(t); b.State != "Quarantined" {
			t.Errorf("generation %d: block %s, want Quarantined", gen, b.State)
		}
	}
}

// An open initialization of an earlier incarnation is abandoned when the
// record takes a later one, on a retired address and on row 9: a start or a
// round still runs the transfer, and Prepare refuses the retired claim.
func TestOpenInitOfEarlierIncarnation(t *testing.T) {
	for i := range 4 {
		retired, round := i&1 != 0, i&2 != 0
		t.Run(fmt.Sprintf("retired %t, round %t", retired, round), func(t *testing.T) {
			tn := newStartNode(t)
			if err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) error {
				b, err := specBlocks(tn.record())
				return errors.Join(err, tn.ensure(tx, tn.record()), tx.tx.AddBlock(tn.Record, tn.available(b[0])))
			}); err != nil {
				t.Fatal(err)
			}
			if in, err := tn.Reconcile.Relax(t.Context(), reconcile.Init6, reconcile.Body{}, nil); err != nil || in.State != reconcile.Confirmed {
				t.Fatalf("initialization %+v, %v; want it confirmed", in, err)
			}
			eo := tn.record()
			eo.Spec.Owners = append(eo.Spec.Owners, v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 2},
				v1alpha1.Owner{MachineUUID: testMachine, NodeName: tn.NodeName, Incarnation: 3, RetiredClaimUIDs: []string{testUID}})
			eo.Status = v1alpha1.EndpointOwnershipStatus{Generation: 7, WriterIncarnation: 2}
			cfg := tn.Reconcile.Config
			cfg.Incarnation = 3
			tn.Reconcile = reconcile.New(cfg)
			reconciled := func() error {
				if round {
					return tn.reconcileRound(t.Context())
				}
				return tn.reconcileStart(t.Context(), tn.record())
			}

			first := eo.DeepCopy()
			if first.Spec.Retired = retired; retired {
				tn.restore(first)
				if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
					t.Fatal(err)
				}
			} else {
				first.Status.WriterIncarnation = 3
				tn.restore(first)
				if err := reconciled(); err != nil {
					t.Fatal(err)
				}
			}
			if open := tn.openIntents(t); len(open) != 0 {
				t.Errorf("open intents %+v, want none", open)
			}
			if err := tn.unused(t.Context(), testUID); err == nil {
				t.Error("the retired claim counts as unused")
			}

			tn.restore(eo)
			if err := reconciled(); err != nil {
				t.Fatal(err)
			}
			if g, err := tn.gen(t); err != nil || g.Incarnation != 3 || tn.record().Status.WriterIncarnation != 3 {
				t.Errorf("record %+v, %v, written by incarnation %d; want 3", g, err, tn.record().Status.WriterIncarnation)
			}
			if b := tn.block(t); b.State != "Quarantined" {
				t.Errorf("block %s, want Quarantined", b.State)
			}
			if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), "retired") {
				t.Errorf("Prepare = %v, want the claim retired", err)
			}
		})
	}
}

// The initialization after a transfer is lost, and the EndpointOwnership is
// restored to before the transfer. The next transfer, of the same incarnation
// or a later one, initializes the record.
func TestTransferAfterRestoreToArchived(t *testing.T) {
	for _, next := range []int64{2, 3} {
		for _, start := range []bool{false, true} {
			tn := newServedNode(t)
			run := func() error { return tn.startOrRound(t, start) }
			old := tn.record()
			old.Spec.Owners[0].RetiredClaimUIDs = []string{testUID}
			tn.transferHere()
			tn.api.casErrs = 1
			if err := run(); err == nil {
				t.Fatalf("next %d, start %t: the transfer's CAS did not fail", next, start)
			}
			tn.restore(old)
			if err := run(); err != nil {
				t.Fatal(err)
			}
			if err := tn.unused(t.Context(), testUID); err == nil {
				t.Errorf("next %d, start %t: the retired claim counts as unused", next, start)
			}
			tn.transferTo(next)
			// The first one may only settle the initialization left open.
			err := run()
			if errors.Is(err, reconcile.ErrRetry) {
				err = run()
			}
			if w := tn.record().Status.WriterIncarnation; err != nil || w != next {
				t.Errorf("next %d, start %t: %v, written by incarnation %d", next, start, err, w)
			}
		}
	}
}

// transferTo transfers the record to this machine as incarnation inc, and
// acknowledges its conflicts.
func (tn *testNode) transferTo(inc int64) {
	eo := tn.record()
	eo.Spec.Owners = append(eo.Spec.Owners, v1alpha1.Owner{MachineUUID: testMachine, NodeName: tn.NodeName, Incarnation: inc})
	eo.Spec.ConflictAck = int64(len(eo.Status.Conflicts))
	tn.restore(eo)
}

// startOrRound runs a round, or a start as the last owner.
func (tn *testNode) startOrRound(t *testing.T, start bool) error {
	if !start {
		return tn.reconcileRound(t.Context())
	}
	cfg, owners := tn.Reconcile.Config, tn.record().Spec.Owners
	cfg.Incarnation = owners[len(owners)-1].Incarnation
	tn.Reconcile = reconcile.New(cfg)
	return tn.reconcileStart(t.Context(), tn.record())
}

// An owner that did not initialize the record, and is older than the node's
// own record without an acked generation, is refused in each round or start,
// with or without unacked conflicts. Later transfers initialize the record.
func TestTransferAfterRestoreToUninitialized(t *testing.T) {
	for i := range 8 {
		archived, start := i&1 != 0, i&2 != 0
		tn := newServedNode(t)
		tn.transferTo(2)
		old := tn.record()
		if i&4 != 0 {
			old.Status.Generation = 3
		}
		if archived {
			if err := tn.reconcileRound(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		tn.transferTo(3)
		tn.api.casErrs = 1
		if err := tn.startOrRound(t, start); err == nil {
			t.Fatalf("archived %t, start %t: the transfer's CAS did not fail", archived, start)
		}
		tn.restore(old)
		for pass := range 5 {
			if pass == 3 {
				eo := tn.record()
				eo.Spec.ConflictAck = int64(len(eo.Status.Conflicts))
				tn.restore(eo)
			}
			tn.kube = fake.NewClientset()
			tn.kubeEvents = publish.NewNodeEvents(tn.kube.CoreV1(), tn.NodeName)
			err := tn.startOrRound(t, start)
			if row, ok := errors.AsType[*RowError](err); ok != start || ok && row.Row != 2 || !ok && err != nil {
				t.Errorf("case %d, pass %d: %v, want row 2 refused at a start", i, pass, err)
			}
			want := []string{endpoint.ReenrollReport(testRecord, testMachine, 3)}
			if got := nodeEvents(t, tn.kube, endpoint.ReenrollReason); !slices.Equal(got, want) {
				t.Errorf("case %d, pass %d: Events %q, want %q", i, pass, got, want)
			}
			eo := tn.record()
			if c := eo.Status.Conflicts[eo.Spec.ConflictAck:]; eo.Status.WriterIncarnation != 1 || len(c) != 1 || c[0].Reason != "OlderOwner" {
				t.Errorf("case %d, pass %d: status %+v; want no initialization and one unacked OlderOwner conflict", i, pass, eo.Status)
			}
			if g, err := tn.gen(t); err != nil || g.Incarnation != 3 {
				t.Errorf("case %d, pass %d: record %+v, %v; want incarnation 3", i, pass, g, err)
			}
		}
		for _, next := range []int64{3, 4} {
			tn.transferTo(next)
			err := tn.startOrRound(t, start)
			if errors.Is(err, reconcile.ErrRetry) { // it settled the lost initialization
				err = tn.startOrRound(t, start)
			}
			if w := tn.record().Status.WriterIncarnation; err != nil || w != next || tn.block(t).State != "Quarantined" {
				t.Errorf("archived %t, start %t: transfer to %d: %v, written by incarnation %d, block %s", archived, start, next, err, w, tn.block(t).State)
			}
		}
	}
}

// A start that takes row 13 before the table, as state.db may have lost its
// last commit or is behind /run, isolates the block and keeps the
// incarnation of an unfinished initialization. The next round refuses an
// older owner, and a transfer to that incarnation initializes the record.
func TestStartRow13KeepsLaterIncarnation(t *testing.T) {
	for _, behind := range []bool{false, true} {
		tn := newServedNode(t)
		tn.Ledger.Mirror = t.TempDir()
		tn.transferTo(2)
		old := tn.record()
		tn.transferTo(3)
		tn.api.casErrs = 1
		if err := tn.startOrRound(t, true); err == nil {
			t.Fatalf("behind %t: the transfer's CAS did not fail", behind)
		}
		tn.restore(old)
		if behind {
			if err := state.WriteMirror(tn.Ledger.Mirror, testRecord, state.Gen{Incarnation: 3, LocalGen: 9}); err != nil {
				t.Fatal(err)
			}
		} else {
			tn.lostCommit = filepath.Join(t.TempDir(), "lost-commit")
		}
		if err := tn.startOrRound(t, true); err != nil || tn.block(t).State != "Quarantined" {
			t.Errorf("behind %t: start: %v, block %s; want it Quarantined", behind, err, tn.block(t).State)
		}
		if err := tn.reconcileRound(t.Context()); err != nil {
			t.Fatal(err)
		}
		g, err := tn.gen(t)
		if st := tn.record().Status; err != nil || g.Incarnation != 3 || st.WriterIncarnation != 1 || len(st.Conflicts) != 1 || st.Conflicts[0].Reason != "OlderOwner" {
			t.Errorf("behind %t: record %+v, %v, status %+v; want incarnation 3, no initialization and an OlderOwner conflict", behind, g, err, st)
		}
		tn.transferTo(3)
		err = tn.startOrRound(t, true)
		if errors.Is(err, reconcile.ErrRetry) { // it settled the lost initialization
			err = tn.startOrRound(t, true)
		}
		if w := tn.record().Status.WriterIncarnation; err != nil || w != 3 || tn.block(t).State != "Quarantined" {
			t.Errorf("behind %t: transfer to 3: %v, written by incarnation %d, block %s", behind, err, w, tn.block(t).State)
		}
	}
}

// An older owner that initialized the record gets it back from an unfinished
// initialization, with the block isolated (row 9).
func TestStartOlderOwnerInitialized(t *testing.T) {
	tn := newServedNode(t)
	tn.transferTo(2)
	old := tn.record()
	old.Status.WriterIncarnation = 2
	tn.transferTo(3)
	tn.api.casErrs = 1
	if err := tn.startOrRound(t, true); err == nil {
		t.Fatal("the transfer's CAS did not fail")
	}
	tn.restore(old)
	if err := tn.startOrRound(t, true); err != nil {
		t.Fatal(err)
	}
	c := tn.record().Status.Conflicts
	if g, err := tn.gen(t); err != nil || g.Incarnation != 2 || tn.block(t).State != "Quarantined" || len(c) != 1 || c[0].Reason != "LocalStateUntrusted" {
		t.Errorf("record %+v, %v, block %s, conflicts %+v; want incarnation 2, Quarantined and LocalStateUntrusted", g, err, tn.block(t).State, c)
	}
}

// An Untrusted block of a transferred record is not granted, and a round
// moves it to Quarantined.
func TestTransferUntrustedBlock(t *testing.T) {
	for _, start := range []bool{false, true} {
		tn := newStartNode(t)
		first := tn.record()
		if err := tn.reconcileStart(t.Context(), first); err != nil {
			t.Fatal(err)
		}
		tn.transferTo(2)
		now := tn.Ledger.Now
		tn.Ledger.Now = func() time.Time {
			if g, err := tn.gen(t); err == nil && g.Incarnation == 2 {
				tn.Ledger.frozen = now().Add(time.Hour)
			}
			return now()
		}
		if err := tn.startOrRound(t, start); !errors.Is(err, reconcile.ErrRetry) {
			t.Fatalf("start %t: %v with the isolation refused, want ErrRetry", start, err)
		}
		tn.Ledger.Now, tn.Ledger.frozen = now, time.Time{}
		tn.restore(first)
		if err := tn.startOrRound(t, true); err != nil {
			t.Fatal(err)
		}
		tn.transferTo(2)
		if err := errors.Join(tn.startOrRound(t, true), tn.AddBlocks(t.Context())); err != nil {
			t.Fatal(err)
		}
		if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), BlockNotAvailable) {
			t.Errorf("start %t: Prepare: %v, want %s", start, err, BlockNotAvailable)
		}
		tn.round(t)
		if b := tn.block(t); b.State != "Quarantined" {
			t.Errorf("start %t: block %s after a round, want Quarantined", start, b.State)
		}
	}
}

// An isolation stores the claims that the owners retired, whether it creates
// the record or finds it without an acked generation.
func TestIsolationStoresOwnersRetired(t *testing.T) {
	tn := newStartNode(t)
	eo := tn.record()
	for _, uid := range []string{testUID, otherUID} {
		eo.Spec.Owners[0].RetiredClaimUIDs = []string{uid}
		if err := tn.isolate(t.Context(), eo, nil, 9); err != nil {
			t.Fatal(err)
		}
		if err := tn.unused(t.Context(), uid); err == nil {
			t.Errorf("retired claim %s counts as unused", uid)
		}
	}
}

// A start refuses a record whose last owner is another machine under this
// node's name, and stores nothing of it.
func TestStartRetiredAddressOtherMachine(t *testing.T) {
	tn := newStartNode(t)
	eo := tn.record()
	eo.Spec.Retired, eo.Spec.Owners[0].MachineUUID = true, testUID
	tn.restore(eo)
	err := tn.reconcileStart(t.Context(), tn.record())
	if refused, ok := errors.AsType[*RowError](err); !ok || refused.Row != 3 {
		t.Errorf("start: %v, want it refused on row 3", err)
	}
	if b, ok := tn.stored(t, testBlock); ok {
		t.Errorf("block stored %s, want none", b.State)
	}
}

// Nothing relaxes a block of a retired address, whether the record lists
// the block or not, was written back or not, or the node started since: a
// free block is not granted, a held one neither authorized nor granted to
// another claim, a cooled one not offered, and a listed one not added.
func TestRetiredAddressRelaxesNothing(t *testing.T) {
	grown, second := grownEO(t, 20256)
	grown.Spec.Retired = true
	for _, c := range []struct {
		from, to, refusal string
		setup             func(*testing.T, *testNode)
	}{
		{"Available", "Retired", "is retired", func(*testing.T, *testNode) {}},
		{"Prepared", "Prepared", BlockHeld, func(t *testing.T, tn *testNode) { tn.mustPrepare(t) }},
		{"Cooling", "Retired", BlockNotAvailable, func(t *testing.T, tn *testNode) { tn.cooling(t, 5) }},
	} {
		for i := range 8 {
			behind, unlisted, start := i&1 != 0, i&2 != 0, i&4 != 0
			t.Run(fmt.Sprintf("%s, behind %t, unlisted %t, start %t", c.from, behind, unlisted, start), func(t *testing.T) {
				tn := newServedNode(t)
				eo, old := grown.DeepCopy(), tn.record().Status
				c.setup(t, tn)
				if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
					t.Fatal(err)
				}
				eo.Status = tn.record().Status
				if behind {
					eo.Status = old
				}
				refusal := c.refusal
				if unlisted {
					eo.Spec.Blocks = eo.Spec.Blocks[1:]
					if c.from == "Available" {
						refusal = "does not list"
					}
				}
				tn.restore(eo)
				var err error
				if start {
					err = tn.reconcileStart(t.Context(), tn.record())
				} else {
					err = errors.Join(tn.reconcileRound(t.Context()), tn.writeBack(t.Context()))
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tn.prepareClaim(t, testClaim(otherUID)); err == nil || !strings.Contains(err.Error(), refusal) {
					t.Errorf("Prepare = %v, want %q", err, refusal)
				}
				tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))})
				if r := tn.authorize(t); r.Result != authority.Retired && (c.from == "Prepared" || r.Result == authority.OK) {
					t.Errorf("AuthorizeStart = %+v, want it refused", r)
				}
				if err := tn.addBlock(t.Context(), second); err == nil || !strings.Contains(err.Error(), "unretired") {
					t.Errorf("addBlock = %v, want refused as retired", err)
				}
				tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
				for range 2 {
					if err := errors.Join(tn.FinishCooling(t.Context()), tn.AddBlocks(t.Context())); err != nil {
						t.Error(err)
					}
					tn.round(t)
				}
				// Each relaxation writes a txnID of its own.
				if got := tn.record().Status.TxnID; got != eo.Status.TxnID || !tn.frozen.Load() {
					t.Errorf("txnID %s, frozen %t; want %s, frozen", got, tn.frozen.Load(), eo.Status.TxnID)
				}
				if _, ok := tn.stored(t, endpoint.DeviceName(second)); ok || tn.block(t).State != c.to {
					t.Errorf("block %s, second block stored %t; want %s, not stored", tn.block(t).State, ok, c.to)
				}
			})
		}
	}
}

// A block without a holder retires clean from Available on row 12, not clean
// on a row that isolates, also one a conflict hides, and not yet on row 4
// alone.
func TestRetireCleanRows(t *testing.T) {
	for _, c := range []struct {
		row                int
		conflict           bool // unacked: row 4, with row below it
		available, cooling string
		clean              bool
	}{
		{3, false, "Retired", "Retired", false},
		{4, true, "Available", "Cooling", false},
		{7, false, "Retired", "Retired", false},
		{10, false, "Retired", "Retired", false},
		{10, true, "Retired", "Retired", false},
		{12, false, "Retired", "Cooling", true},
		{13, false, "Retired", "Retired", false},
		{13, true, "Retired", "Retired", false},
	} {
		for i := range 4 {
			whole, want := i&1 != 0, c.available
			tn := newServedNode(t)
			if i&2 != 0 {
				want = c.cooling
				tn.cooling(t, 5)
				if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			tn.toRow(t, c.row)
			eo := tn.record()
			if c.conflict {
				eo.Status.Conflicts = []v1alpha1.Conflict{{NodeName: "worker-b", MachineUUID: testUID, Reason: "OlderOwner"}}
			}
			eo.Spec.Retired, eo.Spec.Blocks[0].Retired = whole, !whole
			tn.restore(eo)
			from := tn.block(t).State
			if err := tn.RetireBlocks(t.Context()); err != nil {
				t.Errorf("row %d, conflict %t, %s, address %t: %v", c.row, c.conflict, from, whole, err)
			}
			if b := tn.block(t); b.State != want || b.RetiredClean != (c.clean && want == "Retired") {
				t.Errorf("row %d, conflict %t, %s, address %t: block %s, clean %t; want %s, clean %t", c.row, c.conflict, from, whole, b.State, b.RetiredClean, want, c.clean && want == "Retired")
			}
		}
	}
}

// A block that retired while another node's writeID was in the record, with
// a conflict or not, is listed not clean once the record goes back to this
// node's last write.
func TestRetireForeignThenRestored(t *testing.T) {
	for i := range 4 {
		whole, conflict := i&1 != 0, i&2 != 0
		tn := newServedNode(t)
		last := tn.record()
		last.Spec.Retired, last.Spec.Blocks[0].Retired = whole, !whole
		foreign := last.DeepCopy()
		foreign.Status.WriteID = ids.WriteID{7: 9, 8: 0xab}.String()
		if conflict {
			foreign.Status.Conflicts = []v1alpha1.Conflict{{NodeName: "worker-b", MachineUUID: testUID, Reason: "DuplicateIdentity"}}
		}
		tn.restore(foreign)
		tn.round(t)
		tn.restore(last)
		for range 3 {
			tn.round(t)
		}
		if got, want := tn.record().Status.RetiredBlocks, []v1alpha1.RetiredBlock{{Name: testBlock, Clean: false}}; !slices.Equal(got, want) {
			t.Errorf("address %t, conflict %t: retiredBlocks %+v, want %+v", whole, conflict, got, want)
		}
	}
}

// A block of a retired address, held while another node's writeID was in the
// record, with a conflict or not, is listed not clean once it has cooled,
// though the record went back to this node's last write.
func TestRetireHeldUntrusted(t *testing.T) {
	for _, c := range []struct{ foreign, conflict, clean bool }{{false, false, true}, {false, true, true}, {true, false, false}, {true, true, false}} {
		tn := newServedNode(t)
		tn.mustPrepare(t)
		last := tn.record()
		last.Spec.Retired = true
		eo := last.DeepCopy()
		if c.foreign {
			eo.Status.WriteID = ids.WriteID{7: 9, 8: 0xab}.String()
		}
		if c.conflict {
			eo.Status.Conflicts = []v1alpha1.Conflict{{NodeName: "worker-b", MachineUUID: testUID, Reason: "DuplicateIdentity"}}
		}
		tn.restore(eo)
		tn.round(t)
		if got := tn.block(t).State; got != "Prepared" {
			t.Errorf("%+v: block %s after a round, want Prepared", c, got)
		}
		tn.restore(last)
		if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
			t.Fatal(err)
		}
		tn.release(t)
		tn.checkRetired(t, fmt.Sprintf("%+v", c), c.clean)
	}
}

// A block marked Untrusted while its address was retired is not granted. Once
// the record is as before that again, the block is Quarantined when it is
// Available or Cooling, and a claim that holds it keeps it.
func TestUntrustedUnretired(t *testing.T) {
	for _, from := range []string{"Prepared", "Cooling", "Cooling, held", "Available"} {
		tn := newServedNode(t)
		if from != "Available" {
			tn.mustPrepare(t)
		}
		if from == "Cooling" {
			tn.Media = media(5)
			if err := errors.Join(tn.unprepare(t, testUID), tn.Clean(t.Context())); err != nil {
				t.Fatal(err)
			}
		}
		if from == "Cooling, held" {
			tn.setBlock(t, "Cooling", false)
		}
		last := tn.record()
		eo := last.DeepCopy()
		eo.Spec.Retired = true
		eo.Status.WriteID = ids.WriteID{7: 9, 8: 0xab}.String()
		tn.restore(eo)
		// The node ended before it retired a free block.
		if err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) error { return tn.markUntrusted(tx, eo) }); err != nil {
			t.Fatal(err)
		}
		tn.restore(last)
		if from == "Prepared" {
			tn.round(t)
			if got := tn.block(t).State; got != from {
				t.Errorf("block %s after a round, want %s", got, from)
			}
			tn.release(t)
		}
		if _, err := tn.prepareClaim(t, testClaim(otherUID)); err == nil {
			t.Errorf("%s: another claim got the block", from)
		}
		tn.round(t)
		b := tn.block(t)
		if b.State != "Quarantined" {
			t.Errorf("%s: block %s after a round, want Quarantined", from, b.State)
		}
		if held := from == "Cooling, held"; held != (b.ClaimUID == testUID) {
			t.Errorf("%s: block held by %q after a round", from, b.ClaimUID)
		}
		for _, bq := range tn.BlockQuarantines.(*fakeBlockQuarantines).objs {
			if bq.Spec.Reason != "LocalStateUntrusted" {
				t.Errorf("%s: BlockQuarantine for %s, want LocalStateUntrusted", from, bq.Spec.Reason)
			}
		}
	}
}

// A block of a retired address that state.db does not hold yet is not trusted
// either, whether its addition is open or not: it retires not clean, and is
// Quarantined if the record stops retiring it before that.
func TestUntrustedNewBlock(t *testing.T) {
	for _, open := range []bool{false, true} {
		for _, back := range []bool{false, true} {
			tn := newServedNode(t)
			last := tn.record()
			second := grow(t, last, 20256, 1)
			tn.restore(last)
			if open {
				tn.api.lostCAS = 1
				if err := tn.AddBlocks(t.Context()); !errors.Is(err, reconcile.ErrUnknown) {
					t.Fatalf("addition: %v, want an unknown CAS outcome", err)
				}
				last = tn.record()
			}
			eo := last.DeepCopy()
			eo.Spec.Retired = true
			eo.Status.WriteID = ids.WriteID{7: 9, 8: 0xab}.String()
			tn.restore(eo)
			// The first block has its mark already.
			if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
				return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { b.Untrusted = true; return nil })
			}); err != nil {
				t.Fatal(err)
			}
			tn.round(t)
			want := "Retired"
			if back {
				tn.restore(last)
				want = "Quarantined"
			}
			tn.round(t)
			if err := tn.AddBlocks(t.Context()); err != nil {
				t.Errorf("open %t, back %t: %v", open, back, err)
			}
			if b, ok := tn.stored(t, endpoint.DeviceName(second)); !ok || b.State != want || b.RetiredClean {
				t.Errorf("open %t, back %t: block %q, clean %t, stored %t; want %s, not clean", open, back, b.State, b.RetiredClean, ok, want)
			}
		}
	}
}

// Only the open relaxation of a block that state.db does not hold yet is
// abandoned.
func TestUntrustedNewBlockIntents(t *testing.T) {
	tn := newServedNode(t)
	eo := tn.record()
	second := grow(t, eo, 20256, 1)
	eo.Spec.Retired = true
	eo.Status.WriteID = ids.WriteID{7: 9, 8: 0xab}.String()
	tn.restore(eo)
	kept, abandoned := ids.TxnID{7}, ids.TxnID{8}
	if err := tn.Ledger.Update(func(tx reconcile.Tx) error {
		return errors.Join(
			tx.WriteIntent(reconcile.Intent{TxnID: kept, Kind: reconcile.CoolingToAvailable, TargetGen: 9, Body: reconcile.Body{Block: testBlock, ToState: "Available"}}),
			tx.WriteIntent(reconcile.Intent{TxnID: abandoned, Kind: reconcile.AddBlock, TargetGen: 9, Body: reconcile.Body{Block: endpoint.DeviceName(second), ToState: "Available"}}))
	}); err != nil {
		t.Fatal(err)
	}
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Error(err)
	}
	if err := tn.Ledger.view(func(tx *ledgerTx) error {
		open, err := tx.Intents()
		for _, in := range open {
			if in.Abandoned != (in.TxnID == abandoned) {
				t.Errorf("%v of %s: abandoned %t", in.Kind, in.Body.Block, in.Abandoned)
			}
		}
		if len(open) != 2 {
			t.Errorf("%d intents, want 2", len(open))
		}
		return err
	}); err != nil {
		t.Error(err)
	}
}

// A block that the record does not retire is not stored. One that its status
// lists as retired is stored so, and stays Retired once the record is as
// before.
func TestUntrustedNotStored(t *testing.T) {
	for _, retired := range []bool{false, true} {
		tn := newServedNode(t)
		last := tn.record()
		second := grow(t, last, 20256, 1)
		eo := last.DeepCopy()
		eo.Spec.Retired = retired
		eo.Status.WriteID = ids.WriteID{7: 9, 8: 0xab}.String()
		if retired {
			eo.Status.RetiredBlocks = []v1alpha1.RetiredBlock{{Name: endpoint.DeviceName(second), Clean: true}}
		}
		tn.restore(eo)
		if err := tn.RetireBlocks(t.Context()); err != nil {
			t.Errorf("retired %t: %v", retired, err)
		}
		if b, ok := tn.stored(t, endpoint.DeviceName(second)); ok != retired {
			t.Errorf("retired %t: block stored %t, %s", retired, ok, b.State)
		}
		if !retired {
			continue
		}
		tn.restore(last)
		tn.round(t)
		if err := tn.AddBlocks(t.Context()); err != nil {
			t.Error(err)
		}
		if b, _ := tn.stored(t, endpoint.DeviceName(second)); b.State != "Retired" || !b.RetiredClean {
			t.Errorf("block %q, clean %t; want Retired, clean", b.State, b.RetiredClean)
		}
	}
}

// No new start is authorized on an Untrusted block. A start that took effect
// without an answer before the mark is abandoned when the relay asks again,
// or when the node starts.
func TestUntrustedStart(t *testing.T) {
	for _, name := range []string{"first request", "asked again", "node started"} {
		tn := newStartNode(t)
		if name == "first request" {
			if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
				t.Fatal(err)
			}
			tn.mustPrepare(t)
			tn.dumps = map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", ownSocket(t))}
		} else {
			tn.authorizeUnanswered(t)
		}
		eo := tn.record()
		eo.Spec.Retired = true
		if err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) error { return tn.markUntrusted(tx, eo) }); err != nil {
			t.Fatal(err)
		}
		tn.round(t)
		if name == "node started" {
			if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if in := tn.intents(t); len(in) != 0 {
				t.Errorf("%s: intents %+v are open", name, in)
			}
		}
		before := tn.record().Status.WriteID
		if r := tn.authorize(t); r.Result != authority.NotPrepared {
			t.Errorf("%s: reply %+v, want NotPrepared", name, r)
		}
		if got := tn.record().Status.WriteID; got != before {
			t.Errorf("%s: the record was written for the start", name)
		}
		if b, in := tn.block(t), tn.intents(t); b.State != "Prepared" || b.Epoch != (ids.EpochID{}) || len(in) != 0 {
			t.Errorf("%s: block %s with epoch %v, intents %+v; want Prepared with neither", name, b.State, b.Epoch, in)
		}
	}
}

// A row that isolates and is there only while the node starts keeps the
// blocks of a retired address from retiring clean, held or not.
func TestStartRetiredAddressUntrusted(t *testing.T) {
	for _, c := range []struct {
		row  int
		held bool
		node string // of row 3's owner
	}{{3, true, "worker-a"}, {3, false, "worker-a"}, {3, true, "worker-b"}, {10, true, ""}, {10, false, ""}} {
		tn := newServedNode(t)
		if c.held {
			tn.mustPrepare(t)
		}
		last := tn.record()
		last.Spec.Retired = true
		eo := last.DeepCopy()
		if c.row == 3 {
			eo.Spec.Owners[0].MachineUUID, eo.Spec.Owners[0].NodeName = testUID, c.node
		} else {
			eo.Status.WriteID = ids.WriteID{7: 9, 8: 0xab}.String()
		}
		tn.restore(eo)
		err := tn.reconcileStart(t.Context(), tn.record())
		if _, refused := errors.AsType[*RowError](err); refused != (c.row == 3) || !refused && err != nil {
			t.Errorf("%+v: start: %v", c, err)
		}
		tn.restore(last)
		if err := tn.reconcileStart(t.Context(), tn.record()); err != nil {
			t.Fatal(err)
		}
		if c.held {
			tn.release(t)
		}
		tn.checkRetired(t, fmt.Sprintf("%+v", c), false)
	}
}

// release ends the claim on testBlock and has the block cool.
func (tn *testNode) release(t *testing.T) {
	t.Helper()
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	tn.Media = media(5)
	if err := tn.Clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
	if err := tn.FinishCooling(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// checkRetired fails t unless two rounds list testBlock retired, clean or
// not.
func (tn *testNode) checkRetired(t *testing.T, name string, clean bool) {
	t.Helper()
	for range 2 {
		tn.round(t)
	}
	if got, want := tn.record().Status.RetiredBlocks, []v1alpha1.RetiredBlock{{Name: testBlock, Clean: clean}}; !slices.Equal(got, want) {
		t.Errorf("%s: retiredBlocks %+v, want %+v", name, got, want)
	}
}

// toRow brings n's record to row of the reconcile table, after a first
// start except on row 9, where state.db does not hold it.
func (tn *testNode) toRow(t *testing.T, row int) {
	t.Helper()
	if row != 9 {
		if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
			t.Fatal(err)
		}
	}
	st := tn.api.eo.Status
	switch row {
	case 3:
		tn.api.eo.Spec.Owners[0].MachineUUID = testUID
	case 7:
		tn.transferHere()
		tn.Reconcile.Incarnation = 2
	case 9:
		st.Generation, st.WriterIncarnation = 3, 1
	case 10:
		st.WriteID = ids.WriteID{7: 9, 8: 0xab}.String()
	case 13:
		st.Generation += 4
	}
	tn.api.put(st)
}

// relayOnGate has a new process hold the gateIngress of testBlock as a
// relay does.
func (tn *testNode) relayOnGate(t *testing.T) *exec.Cmd {
	t.Helper()
	relay, inode := heldSocket(t)
	tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", inode)})
	setVar(t, &podUIDs, func(int) ([]string, error) { return []string{"8e2ad1f4-1c2b-4f5e-9a7b-3c4d5e6f7a8b"}, nil })
	return relay
}

// checkKilled fails t unless relay was killed.
func checkKilled(t *testing.T, relay *exec.Cmd) {
	t.Helper()
	err := waitKilled(relay)
	if st, ok := relay.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		t.Errorf("relay ended with %v, want SIGKILL", err)
	}
}

// A block the record retires is Quarantined and its relay killed on each
// row that isolates, at a start, in a round and before a Prepare.
func TestIsolateRetiredBlock(t *testing.T) {
	for _, c := range []struct {
		name string
		rows []int
		run  func(ctx context.Context, tn *testNode) error
	}{
		{"start", []int{3, 7, 9, 10, 13}, func(ctx context.Context, tn *testNode) error { return tn.reconcileStart(ctx, tn.api.eo.DeepCopy()) }},
		{"round", []int{3, 7, 9, 10, 13}, func(ctx context.Context, tn *testNode) error { return tn.reconcileRound(ctx) }},
		{"Prepare", []int{3, 9, 10, 13}, func(ctx context.Context, tn *testNode) error { _, err := tn.isolateStale(ctx); return err }},
	} {
		for _, row := range c.rows {
			t.Run(fmt.Sprintf("%s row %d", c.name, row), func(t *testing.T) {
				tn := newStartNode(t)
				tn.toRow(t, row)
				tn.api.eo.Spec.Blocks[0].Retired = true
				relay := tn.relayOnGate(t)
				err := c.run(t.Context(), tn)
				if _, refused := errors.AsType[*RowError](err); refused != (c.name == "start" && row == 3) || !refused && err != nil {
					t.Error(err)
				}
				if b, ok := tn.stored(t, testBlock); !ok || b.State != "Quarantined" {
					t.Errorf("block %q, stored %t; want Quarantined", b.State, ok)
				}
				if len(tn.bqs.objs) != 1 {
					t.Errorf("%d BlockQuarantines, want 1", len(tn.bqs.objs))
				}
				checkKilled(t, relay)
			})
		}
	}
}

// On row 3 a start without a record kills the relay of a retired block.
func TestRow3StartKillsRetiredHolder(t *testing.T) {
	tn := newStartNode(t)
	tn.api.eo.Spec.Owners[0].MachineUUID = testUID
	tn.api.eo.Spec.Blocks[0].Retired = true
	relay := tn.relayOnGate(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err == nil {
		t.Error("row 3 start: not refused")
	}
	checkKilled(t, relay)
}

// Isolation leaves a Retired block as it is, and stores one that state.db
// lost Retired again, clean as status.retiredBlocks lists it.
func TestIsolateLeavesRetired(t *testing.T) {
	for _, c := range []struct {
		row   int
		clean bool
	}{{13, true}, {9, true}, {9, false}} {
		tn := newStartNode(t)
		if c.row != 9 {
			tn.toRow(t, 12)
			tn.api.eo.Spec.Blocks[0].Retired = true
			if err := tn.RetireBlocks(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		tn.toRow(t, c.row)
		if c.row == 9 {
			tn.api.eo.Spec.Blocks[0].Retired = true
			tn.api.eo.Status.RetiredBlocks = []v1alpha1.RetiredBlock{{Name: testBlock, Clean: c.clean}}
		}
		relay := tn.relayOnGate(t)
		if err := tn.reconcileRound(t.Context()); err != nil {
			t.Errorf("row %d: %v", c.row, err)
		}
		if b, ok := tn.stored(t, testBlock); !ok || b.State != "Retired" || b.RetiredClean != c.clean {
			t.Errorf("row %d: block %q, clean %t, stored %t; want Retired, clean %t", c.row, b.State, b.RetiredClean, ok, c.clean)
		}
		if len(tn.bqs.objs) != 0 {
			t.Errorf("row %d: %d BlockQuarantines, want none", c.row, len(tn.bqs.objs))
		}
		checkKilled(t, relay)
	}
}

// After a transfer a new block may have the media ports of a block listed
// Retired only if it retired clean, and never its gateIngress. A block
// that is not listed is Quarantined.
func TestAddBlockAfterRetiredTransfer(t *testing.T) {
	for _, c := range []struct {
		name  string
		clean bool
		media int64
		gate  int32         // from the retired block's
		rule  endpoint.Rule // that refuses it
	}{
		{"media, not clean", false, 20000, 2, endpoint.RuleRetiredUnclean},
		{"media, clean", true, 20000, 2, ""},
		{"gateIngress, clean", true, 20512, 0, endpoint.RuleGateReuse},
	} {
		t.Run(c.name, func(t *testing.T) {
			tn := newStartNode(t)
			eo, live := grownEO(t, 20256)
			tn.api.eo.Spec = eo.Spec
			tn.toRow(t, 7)
			tn.api.eo.Spec.Blocks[0].Retired = true
			tn.api.eo.Status.RetiredBlocks = []v1alpha1.RetiredBlock{{Name: testBlock, Clean: c.clean}}
			if err := tn.reconcileRound(t.Context()); err != nil {
				t.Fatal(err)
			}
			if b, ok := tn.stored(t, endpoint.DeviceName(live)); !ok || b.State != "Quarantined" {
				t.Errorf("block not listed %q, stored %t; want Quarantined", b.State, ok)
			}
			b := grow(t, &tn.api.eo, c.media, c.gate)
			tn.api.eo.Spec.Blocks[2].Retired = false // grow copies the first
			err := tn.AddBlocks(t.Context())
			if c.rule == "" && err != nil || c.rule != "" && (!errors.Is(err, errCollides) || !strings.Contains(err.Error(), string(c.rule))) {
				t.Errorf("AddBlocks = %v, want refused by rule %q", err, c.rule)
			}
			if _, ok := tn.stored(t, endpoint.DeviceName(b)); ok != (c.rule == "") {
				t.Errorf("new block stored %t, want %t", ok, c.rule == "")
			}
		})
	}
}

// A retired entry that does not parse does not keep the others from
// being isolated.
func TestIsolateBesideBadRetired(t *testing.T) {
	tn := newStartNode(t)
	tn.toRow(t, 13)
	bad := tn.api.eo.Spec.Blocks[0]
	bad.Name, bad.Retired = "no-such-block", true
	tn.api.eo.Spec.Blocks = append(tn.api.eo.Spec.Blocks, bad)
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Error(err)
	}
	if got := tn.block(t).State; got != "Quarantined" {
		t.Errorf("block %s, want Quarantined", got)
	}
}

// The blocks of a transferred record retire once its initialization, which
// fails first, is committed, and one retired later does too.
func TestRetireAfterTransferRetried(t *testing.T) {
	for _, early := range []bool{false, true} {
		testRetireAfterTransferRetried(t, early)
	}
}

// testRetireAfterTransferRetried retires two blocks before the transfer
// if early, and else after its first try.
func testRetireAfterTransferRetried(t *testing.T, early bool) {
	t.Helper()
	tn := newStartNode(t)
	eo, second := grownEO(t, 20256)
	third := grow(t, &eo, 20512, 2)
	tn.api.eo.Spec = eo.Spec
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	retire := func() { tn.api.eo.Spec.Blocks[0].Retired, tn.api.eo.Spec.Blocks[1].Retired = true, true }
	tn.transferHere()
	if early {
		retire()
	}
	tn.Reconcile.Incarnation = 2
	tn.bqs.onCreate = func(*v1alpha1.BlockQuarantine) { tn.api.getErrs = 1 }
	if err := tn.reconcileRound(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("round with the base unread: %v, want ErrRetry", err)
	}
	tn.bqs.onCreate = nil
	retire()
	if err := errors.Join(tn.RetireBlocks(t.Context()), tn.reconcileRound(t.Context()), tn.RetireBlocks(t.Context())); err != nil {
		t.Fatal(err)
	}
	want := []v1alpha1.RetiredBlock{{Name: testBlock}, {Name: endpoint.DeviceName(second)}}
	if got := tn.syncedRetired(t); !slices.Equal(got, want) {
		t.Errorf("retiredBlocks %+v, want %+v", got, want)
	}
	tn.api.eo.Spec.Blocks[2].Retired = true
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Errorf("a later retirement: %v", err)
	}
	want = append(want, v1alpha1.RetiredBlock{Name: endpoint.DeviceName(third)})
	if got := tn.syncedRetired(t); !slices.Equal(got, want) {
		t.Errorf("retiredBlocks %+v, want %+v", got, want)
	}
}

// A running node leaves the blocks of a retired address out of its slices.
func TestRunRetiresAddress(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	tn.retireAddress()
	r.devices(t, 0)
}

// An open intent keeps a Quarantined block too. A move to Quarantined
// abandons the block's intents, so the test sets the state directly.
func TestRetireQuarantinedWaitsForGrant(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Sent)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.State = "Quarantined"
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.retireSpec()
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Quarantined" {
		t.Errorf("block %s, want Quarantined", b.State)
	}
	if open := tn.intents(t); len(open) != 1 || open[0].TxnID != in.TxnID {
		t.Errorf("intents %+v, want the grant's", open)
	}
}

// A Quarantined block whose relay has not ended stays Quarantined, also
// across a restart, and is Retired once the relay ends. Its holder does
// not keep it, and its Unprepare leaves it Retired.
func TestRetireQuarantinedAfterRelay(t *testing.T) {
	tn := newTestNode(t)
	relay := sleeper(t)
	tn.Caller = func(int, int, string) (proc.Identity, error) {
		return proc.Identity{PID: relay.Process.Pid, StartTicks: 7, BootID: testUID}, nil
	}
	alive := true
	epoch := tn.started(t, &alive)
	if err := tn.quarantine(t.Context(), testBlock, "Starting", "ForeignSocket"); err != nil {
		t.Fatal(err)
	}
	_ = waitKilled(relay)
	tn.retireSpec()
	if err := tn.RetireBlocks(t.Context()); err != nil || tn.block(t).State != "Quarantined" {
		t.Fatalf("relay running: %v, block %s; want Quarantined", err, tn.block(t).State)
	}
	tn.relays = nil
	if err := tn.rewatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := tn.RetireBlocks(t.Context()); err != nil || tn.block(t).State != "Quarantined" {
		t.Fatalf("after restart: %v, block %s; want Quarantined", err, tn.block(t).State)
	}
	alive = false
	if err := tn.WatchEpochs(t.Context()); err != nil || tn.ended(t, epoch) == "" {
		t.Fatalf("WatchEpochs: %v, end %q", err, tn.ended(t, epoch))
	}
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Retired" || b.RetiredFrom != "Quarantined" || b.RetiredClean || b.ClaimUID != testUID {
		t.Errorf("block %s from %q, clean %v, held by %q; want Retired not clean from Quarantined, held by %s", b.State, b.RetiredFrom, b.RetiredClean, b.ClaimUID, testUID)
	}
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Retired" || b.ClaimUID != "" {
		t.Errorf("after Unprepare: block %s held by %q, want Retired with no holder", b.State, b.ClaimUID)
	}
}

// holdSync stores a tightening at the next generation.
func (tn *testNode) holdSync(t *testing.T) {
	t.Helper()
	g, err := tn.gen(t)
	if err == nil {
		err = state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			return tx.AddSync(testRecord, g.LocalGen+1, state.Change{Block: testBlock, ToState: "Retired", Reason: "Retire"})
		})
	}
	if err != nil {
		t.Fatal(err)
	}
}

// A block Retired between two tries of the record's initialization, and
// one Retired after it, are both listed in status.retiredBlocks.
func TestRetireBetweenInits(t *testing.T) {
	for _, c := range []struct {
		name    string
		from    string // the block's state before it retires
		lostCAS int    // of the second try
		held    bool   // a tightening at the next generation before the third try
	}{
		{"row 6", "Available", 0, false},
		{"row 7", "Quarantined", 0, false},
		{"row 7, then row 5", "Quarantined", 1, false},
		{"row 7, then row 5, held", "Quarantined", 1, true},
	} {
		tn := newStartNode(t)
		eo, second := grownEO(t, 20256)
		tn.api.eo.Spec = eo.Spec
		try := func() error { return tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()) }
		if c.from == "Quarantined" {
			if err := try(); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			tn.transferHere()
			try = func() error { return tn.reconcileRound(t.Context()) }
			// The base read is the first read after the isolation.
			tn.bqs.onCreate = func(*v1alpha1.BlockQuarantine) { tn.api.getErrs = 1 }
		} else {
			tn.api.getErrs = 1
		}
		if err := try(); !errors.Is(err, reconcile.ErrRetry) {
			t.Fatalf("%s: first try: %v, want ErrRetry", c.name, err)
		}
		tn.api.eo.Spec.Blocks[0].Retired = true
		if err := tn.Node.retire(t.Context(), testBlock, c.from, false); err != nil || tn.block(t).State != "Retired" {
			t.Fatalf("%s: block %s, %v; want Retired", c.name, tn.block(t).State, err)
		}
		tn.holdSync(t)
		tn.api.lostCAS = c.lostCAS
		if err := try(); (err != nil) != (c.lostCAS > 0) {
			t.Errorf("%s: second try: %v", c.name, err)
		}
		if c.held {
			tn.holdSync(t)
		}
		if err := try(); err != nil {
			t.Errorf("%s: third try: %v", c.name, err)
		}
		var left []uint64
		err := state.View(tn.Ledger.DB, func(tx *state.LocalTx) (err error) { left, err = tx.Syncs(testRecord); return err })
		if err != nil || !slices.Equal(left, []uint64{2}) {
			t.Errorf("%s: tightenings %v, %v; want only the new one, 2", c.name, left, err)
		}
		if got := tn.syncedRetired(t); len(got) != 1 || got[0].Name != testBlock {
			t.Errorf("%s: retiredBlocks %+v, want %s", c.name, got, testBlock)
		}
		tn.api.eo.Spec.Blocks[1].Retired = true
		if err := tn.RetireBlocks(t.Context()); err != nil {
			t.Errorf("%s: retire the second block: %v", c.name, err)
		}
		if got := tn.syncedRetired(t); len(got) != 2 || got[1].Name != endpoint.DeviceName(second) {
			t.Errorf("%s: retiredBlocks %+v, want %s too", c.name, got, endpoint.DeviceName(second))
		}
	}
}

// A block read as Available keeps its state when it is Quarantined, or
// has an open grant, by the time it would retire.
func TestRetireRechecksBlock(t *testing.T) {
	for _, c := range []struct {
		state string
		grant bool
	}{{"Quarantined", false}, {"Available", true}} {
		tn := newTestNode(t)
		tn.setBlock(t, c.state, false)
		if c.grant {
			tn.openGrant(t, reconcile.Sent)
		}
		if err := tn.Node.retire(t.Context(), testBlock, "Available", true); err != nil || tn.block(t).State != c.state {
			t.Errorf("%+v: retire: %v, block %s; want %s", c, err, tn.block(t).State, c.state)
		}
	}
}
