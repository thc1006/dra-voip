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
	"testing"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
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
		if open := tn.openIntents(t); len(open) != 0 {
			t.Errorf("open intents %+v, want none", open)
		}
	})
}
