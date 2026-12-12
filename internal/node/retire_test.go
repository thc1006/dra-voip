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
	"errors"
	"strings"
	"testing"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// retireSpec has the record list testBlock retired.
func (tn *testNode) retireSpec() {
	tn.api.mu.Lock()
	defer tn.api.mu.Unlock()
	tn.api.eo.Spec = testEO().Spec
	tn.api.eo.Spec.Blocks[0].Retired = true
	tn.api.put(tn.api.eo.Status)
}

// publishedDevices is what the node publishes of its record now.
func (tn *testNode) publishedDevices(t *testing.T) []resourceapi.Device {
	t.Helper()
	var entries []publish.Entry
	err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) (err error) { entries, _, err = tn.entries(tx, onAnyHost); return err })
	if err != nil {
		t.Fatal(err)
	}
	return publish.Resources(tn.NodeName, entries).Pools[tn.NodeName].Slices[0].Devices
}

// An Available block the record retires is Retired, clean, after the
// next round, and neither published nor granted (design L99, L246).
func TestRetireAvailable(t *testing.T) {
	tn := newTestNode(t)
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
	if d := tn.publishedDevices(t); len(d) != 0 {
		t.Errorf("published %d devices, want none", len(d))
	}
	if _, err := tn.prepare(t); err == nil || errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), BlockNotAvailable) {
		t.Errorf("Prepare = %v, want %s", err, BlockNotAvailable)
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
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	tn.retireSpec()
	r.devices(t, 0)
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
