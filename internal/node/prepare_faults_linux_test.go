//go:build dravoip_faults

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
	"syscall"
	"testing"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
)

// A Prepare call that fails at prepare/before-reply has handled each of
// its claims and committed the grant, so kubelet's next call gets the
// same CDI device without an API request.
func TestPrepareBeforeReplyFault(t *testing.T) {
	tn := newTestNode(t)
	failOnce(t, fault.PrepareBeforeReply)
	claims := []*resourceapi.ResourceClaim{testClaim(testUID), testClaim("not-a-uid")}
	if _, err := tn.PrepareResourceClaims(t.Context(), claims); !errors.Is(err, syscall.EIO) {
		t.Fatalf("Prepare = %v, want EIO", err)
	}
	if n := strings.Count(tn.log.String(), `"kind":"prepare-result"`); n != len(claims) {
		t.Errorf("%d prepare results before the fault, want %d", n, len(claims))
	}
	tn.checkGranted(t, "first Prepare")
	requests := tn.api.requests
	if ids, err := tn.prepare(t); err != nil || !slices.Equal(ids, []string{files.CDIID(testUID)}) || tn.api.requests != requests {
		t.Errorf("second Prepare: CDI IDs %v, %v, %d API requests; want %s and none", ids, err, tn.api.requests-requests, files.CDIID(testUID))
	}
}

// A Prepare that finishes its grant while the record is ahead of
// state.db publishes every block of the record tainted, and fails.
func TestPrepareChecksRecordBeforePublishing(t *testing.T) {
	tn, other := grantBehindRecord(t)
	taints := tn.publishing()
	tn.publishTaints = func(ctx context.Context) error { return tn.publishTainted(ctx, testBlock) }
	if _, err := tn.prepare(t); err == nil || errors.Is(err, reconcile.ErrRetry) || !strings.Contains(err.Error(), "is Quarantined") {
		t.Errorf("second Prepare = %v, want a Quarantined block, not a retry", err)
	}
	for _, b := range []string{testBlock, other} {
		if got, want := taints[b], "Quarantined"; got != want {
			t.Errorf("%s published with taint %q, want %q", b, got, want)
		}
	}
}

// A Prepare whose record check quarantines the blocks and then fails
// publishes them tainted and returns the error.
func TestPrepareIsolateErrorPublishes(t *testing.T) {
	tn, other := grantBehindRecord(t)
	refused := errors.New("refused")
	tn.bqs.err = refused
	taints := tn.publishing()
	tn.publishTaints = func(ctx context.Context) error { return tn.publishTainted(ctx, testBlock) }
	if _, err := tn.prepare(t); !errors.Is(err, refused) {
		t.Errorf("second Prepare = %v, want %v", err, refused)
	}
	for _, b := range []string{testBlock, other} {
		if got, want := taints[b], "Quarantined"; got != want {
			t.Errorf("%s published with taint %q, want %q", b, got, want)
		}
	}
}

// grantBehindRecord starts a node with two blocks, leaves a grant of
// testBlock whose CAS took effect without a commit, and moves the
// record ahead of state.db.
func grantBehindRecord(t *testing.T) (*testNode, string) {
	t.Helper()
	tn, other := startTwo(t)
	failOnce(t, fault.PrepareAfterCAS)
	if _, err := tn.prepare(t); !errors.Is(err, syscall.EIO) {
		t.Fatalf("Prepare = %v, want EIO", err)
	}
	st := tn.api.eo.Status
	st.Generation, st.TxnID, st.WriteID = st.Generation+3, ids.TxnID{8}.String(), ids.WriteID{6}.String()
	tn.api.put(st)
	return tn, other
}

// A round that isolates a block whose grant took effect but is not
// committed abandons the grant first (design L377): the block stays
// Quarantined and the next Prepare is refused.
func TestIsolateAbandonsOpenGrant(t *testing.T) {
	tn, _ := grantBehindRecord(t)
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatalf("round: %v", err)
	}
	if _, err := tn.prepare(t); err == nil || !strings.Contains(err.Error(), BlockNotAvailable) {
		t.Errorf("Prepare after the round = %v, want %s", err, BlockNotAvailable)
	}
	if b := tn.block(t); b.State != "Quarantined" || b.ClaimUID != "" {
		t.Errorf("block %s held by %q, want Quarantined without a holder", b.State, b.ClaimUID)
	}
}

// A grant whose files row 5 fails to write keeps its intent open, and
// the next round commits it.
func TestRow5FilesFaultKeepsIntent(t *testing.T) {
	tn := newTestNode(t)
	in := tn.openGrant(t, reconcile.Confirmed)
	failOnce(t, fault.ReconcileRow5Files)
	if err := tn.complete(t.Context(), in); !errors.Is(err, syscall.EIO) {
		t.Fatalf("row 5 = %v, want EIO", err)
	}
	err := tn.Ledger.update(t.Context(), func(tx *ledgerTx) error {
		all, err := tx.Intents()
		if !slices.ContainsFunc(all, func(o reconcile.Intent) bool { return o.TxnID == in.TxnID && !o.Abandoned }) {
			t.Errorf("intents %+v, want the grant open", all)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tn.complete(t.Context(), in); err != nil {
		t.Fatalf("next round: %v", err)
	}
	tn.checkGranted(t, "next round")
}

// Row 5 calls reconcile/row5-files only for a grant: an initialization
// whose CAS took effect commits.
func TestRow5FilesOnlyForGrants(t *testing.T) {
	tn := newTestNode(t)
	in := reconcile.Intent{TxnID: ids.TxnID{8}, Kind: reconcile.Init6, Init: true, TargetGen: 1}
	err := tn.Ledger.Update(func(tx reconcile.Tx) error {
		if err := tx.SetGens(1, 0); err != nil {
			return err
		}
		if err := tx.WriteIntent(in); err != nil {
			return err
		}
		in.State = reconcile.Confirmed
		return tx.ChangeIntent(in)
	})
	if err != nil {
		t.Fatal(err)
	}
	failOnce(t, fault.ReconcileRow5Files)
	if err := tn.complete(t.Context(), in); err != nil {
		t.Errorf("row 5 of an initialization = %v, want no error", err)
	}
}
