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
	"testing"

	"github.com/thc1006/dra-voip/internal/state"
)

// A Cooling block that the record retires waits for its holder to let it
// go, on a row that isolates too.
func TestRetireCoolingWaitsForHolder(t *testing.T) {
	tn := newServedNode(t)
	tn.mustPrepare(t)
	tn.setBlock(t, "Cooling", false)
	tn.toRow(t, 10)
	tn.retireSpec()
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Cooling" || b.ClaimUID != testUID {
		t.Errorf("block %s held by %q, want Cooling held by %s", b.State, b.ClaimUID, testUID)
	}
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Retired" || b.RetiredClean {
		t.Errorf("released block %s, clean %t; want Retired, not clean", b.State, b.RetiredClean)
	}
}

// No block retires before the record's initialization after a transfer is
// committed.
func TestRetireWaitsForInitialization(t *testing.T) {
	tn := newServedNode(t)
	tn.toRow(t, 7)
	tn.api.casErrs = 1
	if err := tn.reconcileStart(t.Context(), tn.record()); err == nil {
		t.Fatal("initialized without its CAS")
	}
	before := tn.localGen(t)
	tn.retireSpec()
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := tn.block(t).State; got != "Quarantined" || tn.localGen(t) != before {
		t.Errorf("block %s at local generation %d, want Quarantined at %d", got, tn.localGen(t), before)
	}
}

// On a row that isolates, every held block that the record retires is
// marked Untrusted, so that none retires clean later.
func TestRetireMarksEachHeldBlock(t *testing.T) {
	tn, blocks, _ := twoServing(t)
	tn.toRow(t, 10)
	tn.api.mu.Lock()
	for i := range tn.api.eo.Spec.Blocks {
		tn.api.eo.Spec.Blocks[i].Retired = true
	}
	tn.api.put(tn.api.eo.Status)
	tn.api.mu.Unlock()
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, block := range blocks {
		if b, _ := tn.stored(t, block); !b.Untrusted || b.State != "Serving" {
			t.Errorf("block %s %s, untrusted %t; want Serving, untrusted", block, b.State, b.Untrusted)
		}
	}
}

// Each Available block marked Untrusted that the record does not retire
// goes to Quarantined, in one round.
func TestUntrustedBlocksQuarantined(t *testing.T) {
	tn, other := startTwo(t)
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		mark := func(b *state.BlockRecord) error { b.Untrusted = true; return nil }
		return errors.Join(tx.ChangeBlock(testRecord, testBlock, mark), tx.ChangeBlock(testRecord, other, mark))
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tn.RetireBlocks(t.Context()); err != nil {
		t.Fatal(err)
	}
	tn.wantStates(t, "untrusted", "Quarantined", testBlock, other)
}
