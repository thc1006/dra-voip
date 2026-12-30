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
	"time"

	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// second is a second consumer of a claim.
var second = resourceapi.ResourceClaimConsumerReference{Resource: "pods", Name: "second", UID: "0b6f3c2e-8d4a-4e1f-9c7b-2a5d6e8f9a0b"}

// nodeEvents returns the messages of the Events with reason about
// worker-a, sorted.
func nodeEvents(t *testing.T, kube kubernetes.Interface, reason string) []string {
	t.Helper()
	list, err := kube.CoreV1().Events(metav1.NamespaceDefault).List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ev := range list.Items {
		if ev.Reason == reason && ev.InvolvedObject.Kind == "Node" && ev.InvolvedObject.Name == "worker-a" {
			got = append(got, ev.Message)
		}
	}
	slices.Sort(got)
	return got
}

func TestQuarantineShared(t *testing.T) {
	for _, c := range []struct {
		name   string
		uid    string // of the claim
		holder string // of the block, testUID if empty
		state  string // of the block
		more   bool   // the claim has a second consumer
		want   string
	}{
		{"one consumer", testUID, "", "Prepared", false, "Prepared"},
		{"second consumer", testUID, "", "Prepared", true, "Quarantined"},
		{"second consumer while starting", testUID, "", "Starting", true, "Quarantined"},
		{"second consumer while serving", testUID, "", "Serving", true, "Quarantined"},
		{"second consumer while draining", testUID, "", "Draining", true, "Quarantined"},
		{"second consumer while cleaning", testUID, "", "Cleaning", true, "Quarantined"},
		{"second consumer while cooling", testUID, "", "Cooling", true, "Quarantined"},
		{"other claim", "2c9d1e0f-3a4b-4c5d-8e6f-7a8b9c0d1e2f", "", "Prepared", true, "Prepared"},
		{"hold released, block held again", testUID, "2c9d1e0f-3a4b-4c5d-8e6f-7a8b9c0d1e2f", "Prepared", true, "Prepared"},
		{"quarantined before", testUID, "", "Quarantined", true, "Quarantined"},
	} {
		tn := newTestNode(t)
		tn.prepared(t)
		tn.setBlock(t, c.state, false)
		if c.holder != "" {
			err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
				return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
					b.ClaimUID = c.holder
					return nil
				})
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		claim := testClaim(c.uid)
		if c.more {
			claim.Status.ReservedFor = append(claim.Status.ReservedFor, second)
		}
		if err := tn.quarantineShared(context.Background(), claim); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := tn.block(t).State; got != c.want {
			t.Errorf("%s: block %s, want %s", c.name, got, c.want)
		}
		n := 0
		if c.want != c.state {
			n = 1
		}
		if len(tn.bqs.objs) != n {
			t.Errorf("%s: %d BlockQuarantines, want %d", c.name, len(tn.bqs.objs), n)
		}
		if got := nodeEvents(t, tn.kube, "BlockQuarantined"); len(got) != n || n == 1 && !strings.Contains(got[0], testBlock+" went from "+c.state+" to Quarantined (SharedClaim)") {
			t.Errorf("%s: Events %q, want %d naming %s from %s", c.name, got, n, testBlock, c.state)
		}
		for _, bq := range tn.bqs.objs {
			if s := bq.Spec; s.Reason != "SharedClaim" || s.BlockState != c.state {
				t.Errorf("%s: spec %+v, want SharedClaim from %s", c.name, s, c.state)
			}
		}
	}
}

// The Event of a move whose BlockQuarantine Create failed goes out with
// the BlockQuarantine when a later sync creates it, and names its event.
func TestSharedClaimEventAfterFailedCreate(t *testing.T) {
	tn := newTestNode(t)
	tn.prepared(t)
	refused := errors.New("refused")
	tn.bqs.err = refused
	claim := testClaim(testUID)
	claim.Status.ReservedFor = append(claim.Status.ReservedFor, second)
	if err := tn.quarantineShared(t.Context(), claim); !errors.Is(err, refused) || tn.block(t).State != "Quarantined" {
		t.Fatalf("quarantineShared = %v, block %s; want %v and Quarantined", err, tn.block(t).State, refused)
	}
	if got := nodeEvents(t, tn.kube, "BlockQuarantined"); len(got) != 0 {
		t.Errorf("Events %q before the BlockQuarantine exists, want none", got)
	}
	tn.bqs.err = nil
	if err := tn.SyncBlockQuarantines(t.Context()); err != nil || len(tn.bqs.objs) != 1 {
		t.Fatalf("sync = %v, %d BlockQuarantines; want 1", err, len(tn.bqs.objs))
	}
	for _, bq := range tn.bqs.objs {
		if got := nodeEvents(t, tn.kube, "BlockQuarantined"); len(got) != 1 || !strings.Contains(got[0], "event "+bq.Spec.EventID) {
			t.Errorf("Events %q, want one naming event %s", got, bq.Spec.EventID)
		}
	}
}

// The node watches its namespaces' claims: a claim it prepared that gains
// a second consumer quarantines the block (design L251).
func TestRunQuarantinesSharedClaim(t *testing.T) {
	t.Parallel()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	r := startRun(t, tn)
	r.devices(t, 1)
	if _, err := tn.prepare(t); err != nil {
		t.Fatal(err)
	}
	c := testClaim(testUID)
	c.Name = "relay-1-endpoint"
	claims := r.kube.ResourceV1().ResourceClaims(c.Namespace)
	if _, err := claims.Create(t.Context(), c, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.Status.ReservedFor = append(c.Status.ReservedFor, second)
	if _, err := claims.UpdateStatus(t.Context(), c, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := r.waitTaint(t, "Quarantined"); got != "Quarantined" {
		t.Errorf("claim with a second consumer: block shows %s, want Quarantined", got)
	}
	// The Event follows the BlockQuarantine.
	for deadline := time.Now().Add(10 * time.Second); len(nodeEvents(t, r.kube, "BlockQuarantined")) == 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if got := nodeEvents(t, r.kube, "BlockQuarantined"); len(got) != 1 || !strings.Contains(got[0], "(SharedClaim)") {
		t.Errorf("Events %q, want one for SharedClaim", got)
	}
}
