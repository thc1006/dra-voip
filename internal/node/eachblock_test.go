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

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// Every block past its Cleaning deadline goes to Quarantined in one round.
func TestCleaningDeadlineOfEachBlock(t *testing.T) {
	tn, other := startTwo(t)
	for _, block := range []string{testBlock, other} {
		err := tn.commitBlockState(t.Context(), block, func(*ledgerTx, state.BlockRecord) (string, error) { return "Cleaning", nil })
		if err != nil {
			t.Fatal(err)
		}
	}
	tn.Boottime = func() int64 { return 43 + int64(CleaningDeadline) }
	if err := tn.Clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	tn.wantStates(t, "past the deadline", "Quarantined", testBlock, other)
}

// A block is not added while it takes a port of any block in state.db.
func TestAddBlockCollidesWithAny(t *testing.T) {
	tn, other := startTwo(t)
	for block, k := range map[string]int32{testBlock: 0, other: 1} {
		eo := testEO()
		b := grow(t, &eo, 20768, k) // the gateIngress of block
		if err := tn.addBlock(t.Context(), b); !errors.Is(err, errCollides) {
			t.Errorf("with the gateIngress of %s: %v, want a collision", block, err)
		}
		if _, ok := tn.stored(t, endpoint.DeviceName(b)); ok {
			t.Errorf("with the gateIngress of %s: stored", block)
		}
	}
}

// Isolation takes every block that state.db holds, also when the record
// lists none of them.
func TestIsolateEachUnlistedBlock(t *testing.T) {
	tn, other := startTwo(t)
	eo := tn.record()
	eo.Spec.Blocks = nil
	blocks, err := tn.toIsolate(eo)
	if err = errors.Join(err, tn.isolate(t.Context(), eo, blocks, 10)); err != nil {
		t.Fatal(err)
	}
	tn.wantStates(t, "not listed", "Quarantined", testBlock, other)
}

// twoGrants is startTwo with two grants: an abandoned one of the other
// block to otherUID, and after it the open one of testUID.
func twoGrants(t *testing.T) (*testNode, string) {
	t.Helper()
	tn, other := startTwo(t)
	in := reconcile.Intent{TxnID: ids.TxnID{1}, Kind: reconcile.Grant, TargetGen: 1,
		Body: reconcile.Body{Block: other, ToState: "Prepared", ClaimUID: otherUID, PodUID: testPod}}
	err := tn.Ledger.Update(func(tx reconcile.Tx) error { return errors.Join(tx.WriteIntent(in), tx.Abandon(in.TxnID)) })
	if err != nil {
		t.Fatal(err)
	}
	tn.openGrant(t, reconcile.Sent)
	return tn, other
}

// Unprepare abandons the open grant of its claim behind an abandoned one.
func TestUnprepareAbandonsItsGrant(t *testing.T) {
	tn, _ := twoGrants(t)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if open := tn.openIntents(t); len(open) != 0 {
		t.Errorf("open intents %+v, want none", open)
	}
}

// Isolation abandons the open grant of a block behind an abandoned one, and
// removes its stored files.
func TestIsolateAbandonsGrantBehindAnother(t *testing.T) {
	tn, _ := twoGrants(t)
	if n := tn.storedFiles(t); n != 2 {
		t.Fatalf("%d stored files of the open grant, want 2", n)
	}
	eo := tn.record()
	blocks, err := tn.toIsolate(eo)
	if err = errors.Join(err, tn.isolate(t.Context(), eo, blocks, 10)); err != nil {
		t.Fatal(err)
	}
	if open := tn.openIntents(t); len(open) != 0 {
		t.Errorf("open intents %+v, want none", open)
	}
	if n := tn.storedFiles(t); n != 0 {
		t.Errorf("%d stored files after the isolation, want 0", n)
	}
}

// clear-holder refuses a claim that does not hold the block, unless the
// open grant is of that block to that claim.
func TestHoldRefusalOfOtherGrants(t *testing.T) {
	tn, other := twoGrants(t)
	for _, c := range []struct {
		block, uid string
		refused    bool
	}{
		{testBlock, testUID, false},
		{testBlock, otherUID, true},
		{other, testUID, true},
		{other, otherUID, true}, // its grant is abandoned
	} {
		var refusal string
		err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) (err error) {
			refusal, err = tn.holdRefusal(tx, c.block, c.uid)
			return err
		})
		if err != nil || (refusal != "") != c.refused {
			t.Errorf("claim %s on block %s: refusal %q, %v; want refused %t", c.uid, c.block, refusal, err, c.refused)
		}
	}
}
