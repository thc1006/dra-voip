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
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// grownEO is testEO with a second block after testBlock: the next media,
// gateIngress and relayBackend ports and set ID 2. It returns the block.
func grownEO(t *testing.T) (v1alpha1.EndpointOwnership, endpoint.Block) {
	t.Helper()
	eo := testEO()
	e := eo.Spec.Blocks[0]
	e.MediaFirst, e.MediaLast, e.GateIngress.Port, e.RelayBackend.Port, e.KamailioSetID = 20256, 20511, 25002, 26002, 2
	b, _ := endpoint.ParseBlockEntry(eo.Spec, e)
	e.Name = endpoint.DeviceName(b)
	if _, err := endpoint.ParseBlockEntry(eo.Spec, e); err != nil {
		t.Fatal(err)
	}
	eo.Spec.Blocks = append(eo.Spec.Blocks, e)
	return eo, b
}

// stored reads block name of testRecord.
func (tn *testNode) stored(t *testing.T, name string) (state.BlockRecord, bool) {
	t.Helper()
	var b state.BlockRecord
	var ok bool
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) {
		b, ok, err = tx.Block(testRecord, name)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b, ok
}

// A block the record gains is Available after a relaxation, once.
func TestAddBlocksAddsListedBlock(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t)
	name := endpoint.DeviceName(b)
	tn.api.eo.Spec = eo.Spec
	if err := tn.AddBlocks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, ok := tn.stored(t, name); !ok || got.State != "Available" || got.StateBootID != testUID {
		t.Errorf("block %s: %+v, stored %v; want Available in boot %s", name, got, ok, testUID)
	}
	if st := tn.api.eo.Status; st.Generation != 1 || st.TxnID == "" {
		t.Errorf("record at generation %d, txnID %q; want 1 with the relaxation's", st.Generation, st.TxnID)
	}
	want := `"kind":"block-state","data":{"block":"` + name + `","from":"","to":"Available"}`
	if !strings.Contains(tn.log.String(), want) {
		t.Errorf("events %q, want %s", tn.log.String(), want)
	}
	tn.noIntent(t, "after the block was added")
	writes := len(tn.api.history)
	if err := tn.AddBlocks(context.Background()); err != nil || len(tn.api.history) != writes {
		t.Errorf("second round: %v, %d status writes; want none", err, len(tn.api.history)-writes)
	}
}

// A block retired by the time its base is read again is not added.
func TestAddBlockRetiredAtBase(t *testing.T) {
	tn := newTestNode(t)
	eo, b := grownEO(t)
	eo.Spec.Blocks[1].Retired = true
	tn.api.eo.Spec = eo.Spec
	err := tn.addBlock(context.Background(), b)
	if err == nil || !strings.Contains(err.Error(), "unretired") {
		t.Errorf("addBlock = %v, want refused as retired", err)
	}
	if _, ok := tn.stored(t, endpoint.DeviceName(b)); ok || tn.api.eo.Status.Generation != 0 {
		t.Errorf("block stored %v, record at generation %d; want neither", ok, tn.api.eo.Status.Generation)
	}
	err = tn.Ledger.update(context.Background(), func(tx *ledgerTx) error {
		all, err := tx.Intents()
		if slices.ContainsFunc(all, func(in reconcile.Intent) bool { return !in.Abandoned }) {
			t.Errorf("intents %+v after the refused relaxation, want it abandoned", all)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
