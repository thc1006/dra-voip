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
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// A call the witness shows on the block of a Prepare quarantines the
// block, also while the node runs.
func TestRunQuarantinesWitnessedBlock(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.waitTaint(t, "Available")
	tn.api.mu.Lock()
	tn.api.counts = []v1alpha1.WitnessCount{{SetID: 1, ClaimUID: testUID, Epoch: ids.EpochID{3}.String(), Dialogs: 1, Established: 1}}
	tn.api.mu.Unlock()
	if _, err := tn.prepare(t); err == nil {
		t.Error("Prepare granted a block the witness shows a call on")
	}
	if got := r.waitTaint(t, "Quarantined"); got != "Quarantined" {
		t.Errorf("block %s, want Quarantined", got)
	}
}

// A start without an answer to its CAS is abandoned by a round of the node
// once its caller has ended.
func TestRunAbandonsStartOfEndedCaller(t *testing.T) {
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	var ended atomic.Bool
	tn.Alive = func(proc.Identity) (bool, error) { return !ended.Load(), nil }
	inode := ownSocket(t) // before the node reads procRoot
	r := startRun(t, tn)
	r.waitTaint(t, "Available")
	tn.mustPrepare(t)
	tn.setDumps(map[sockdiag.Proto]sockdiag.Dump{sockdiag.UDP: gateDump("10.77.0.11:25001", inode)})
	tn.api.mu.Lock()
	tn.api.casErrs, tn.api.onCAS = 1, func() { ended.Store(true) }
	tn.api.mu.Unlock()
	if r := tn.authorize(t); r.Result != authority.Unavailable {
		t.Fatalf("reply %+v, want Unavailable", r)
	}
	for deadline := time.Now().Add(publishWait); len(tn.openIntents(t)) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("intents %+v, want none", tn.openIntents(t))
		}
	}
	if b := tn.block(t); b.State != "Prepared" || b.Epoch != (ids.EpochID{}) {
		t.Errorf("block %s under epoch %v, want Prepared with none", b.State, b.Epoch)
	}
}

// A claim that gains a second consumer quarantines its block, also in the
// last of the node's namespaces.
func TestRunQuarantinesSharedClaimOfLastNamespace(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	c := testClaim(testUID)
	c.Name = "relay-1-endpoint"
	tn.Namespaces = []string{"other", c.Namespace}
	r := startRun(t, tn)
	r.devices(t, 1)
	tn.mustPrepare(t)
	c.Status.ReservedFor = append(c.Status.ReservedFor, second)
	if _, err := r.kube.ResourceV1().ResourceClaims(c.Namespace).Create(t.Context(), c, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := r.waitTaint(t, "Quarantined"); got != "Quarantined" {
		t.Errorf("claim with a second consumer: block shows %s, want Quarantined", got)
	}
}

// A claim that gained a second consumer while the node was down quarantines
// its block at the start, not a period later.
func TestRunQuarantinesSharedClaimAtStart(t *testing.T) {
	setVar(t, &period, time.Hour)
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	dir := t.TempDir()
	r := startRunIn(t, tn, dir)
	r.devices(t, 1)
	tn.mustPrepare(t)
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	c := testClaim(testUID)
	c.Name = "relay-1-endpoint"
	c.Status.ReservedFor = append(c.Status.ReservedFor, second)
	r = startRunIn(t, tn, dir, func(cfg *Config) {
		if _, err := cfg.Kube.ResourceV1().ResourceClaims(c.Namespace).Create(t.Context(), c, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	r.devices(t, 1)
	for deadline := time.Now().Add(publishWait); tn.block(t).State != "Quarantined"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("claim with a second consumer: block %s, want Quarantined", tn.block(t).State)
		}
	}
}

// A running node publishes the taint of an Unprepare before its next round.
func TestRunPublishesUnprepareAtOnce(t *testing.T) {
	setVar(t, &period, time.Hour)
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	tn.mustPrepare(t)
	if err := tn.unprepare(t, testUID); err != nil {
		t.Fatal(err)
	}
	if got := r.waitTaint(t, "Cleaning"); got != "Cleaning" {
		t.Errorf("after Unprepare: block shows %s, want Cleaning", got)
	}
}

// Every record of state.db whose last owner is another machine is found.
func TestOwnedElsewhereFindsEach(t *testing.T) {
	tn := newTestNode(t)
	var all []v1alpha1.EndpointOwnership
	var want []string
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		for _, ip := range []string{"10.77.0.21", "10.77.0.22"} {
			eo := testEO()
			eo.Name = "lab." + ip
			eo.Spec.Owners = append(eo.Spec.Owners, v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 2})
			all, want = append(all, eo), append(want, eo.Name)
			if err := tx.CreateRecord(eo.Name, state.Gen{Incarnation: 1, LocalGen: 1, AckedGen: 1, FirstSeq: 1, NextSeq: 1}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	eos, err := ownedElsewhere(tn.Ledger.DB, all, "worker-a", testMachine)
	var got []string
	for _, eo := range eos {
		got = append(got, eo.Name)
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("found %q, %v; want %q", got, err, want)
	}
}

// A node refuses each record that another machine's node now owns before it
// serves its own.
func TestRunRefusesEachRecordBesideItsOwn(t *testing.T) {
	third := testEO()
	s := startBesideOwn(t, func(tn *testNode, runDir string) {
		third.Name = "lab.10.77.0.13"
		third.Spec.Owners = append(third.Spec.Owners, v1alpha1.Owner{MachineUUID: testUID, NodeName: "worker-b", Incarnation: 2})
		tn.api.others = append(tn.api.others, &third)
		db, err := state.OpenDB(filepath.Join(filepath.Dir(runDir), state.DBName))
		if err != nil {
			t.Fatal(err)
		}
		err = state.Update(db, func(tx *state.LocalTx) error {
			return tx.CreateRecord(third.Name, state.Gen{Incarnation: 1, LocalGen: 1, AckedGen: 1, FirstSeq: 1, NextSeq: 1})
		})
		if err = errors.Join(err, db.Close()); err != nil {
			t.Fatal(err)
		}
	})
	s.r.devices(t, 1)
	s.tn.api.mu.Lock()
	for _, eo := range []*v1alpha1.EndpointOwnership{s.moved, &third} {
		if c := eo.Status.Conflicts; len(c) != 1 || c[0].Reason != "ForeignMachine" {
			t.Errorf("conflicts of %s %+v at the publish, want one ForeignMachine", eo.Name, c)
		}
	}
	s.tn.api.mu.Unlock()
	if err := s.r.stop(); err != nil {
		t.Errorf("Run: %v", err)
	}
}
