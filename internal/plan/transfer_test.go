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

package plan

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const fencing = "virsh destroy lab-w1 at 2026-12-09T13:00:00Z"

// transferCluster is labCluster with recA's blocks and two unacknowledged
// conflicts, and worker-b on machine uuidB.
func transferCluster(t *testing.T) *fakeClient {
	out, f := labCluster(t)
	// worker-b, which recA goes to, may own no other record.
	delete(f.records, recB)
	r := f.records[recA]
	r.Blocks, r.Conflicts = out.Records[0].Blocks, 2
	f.system["worker-a"], f.system["worker-b"] = uuidA, uuidB
	return f
}

func toB(ref string) TransferOptions {
	return TransferOptions{Realm: "lab", LocalIP: "10.77.0.11", Node: "worker-b", MachineUUID: uuidB, FencingRef: ref, Statement: "no other copy"}
}

func TestTransferCollectsRetiredClaimUIDs(t *testing.T) {
	f := transferCluster(t)
	f.uids = []string{"c-1", "c-2"}
	a, err := Transfer(t.Context(), f, toB(fencing))
	if err != nil || a != (Ack{Appended: true, From: 0, To: 2}) {
		t.Fatalf("Transfer = %+v, %v; want appended, conflictAck 0 to 2", a, err)
	}
	r := f.records[recA]
	got := r.Owners[1]
	got.At = ""
	want := Owner{MachineUUID: uuidB, NodeName: "worker-b", Incarnation: 2, Reason: "transfer", FencingRef: fencing, RetiredClaimUIDs: []string{"c-1", "c-2"}}
	if !reflect.DeepEqual(got, want) || r.ConflictAck != 2 {
		t.Errorf("owner %+v, conflictAck %d; want %+v, 2", got, r.ConflictAck, want)
	}
	if len(f.claimsOf) != 1 || !strings.HasPrefix(f.claimsOf[0], "worker-a "+labA1+",") {
		t.Errorf("claims read for %q, want worker-a and recA's blocks", f.claimsOf)
	}
	if a, err := Transfer(t.Context(), f, toB(fencing)); err != nil || a.Appended || f.updates != 1 {
		t.Errorf("again: %+v, %v, %d updates; want nothing written", a, err, f.updates)
	}
}

func TestTransferRefuses(t *testing.T) {
	var many []string
	for i := range maxRetiredClaims + 1 {
		many = append(many, fmt.Sprintf("c-%d", i))
	}
	for name, tc := range map[string]struct {
		uids, pods []string
		o          TransferOptions
		want       string
	}{
		"Pods bound":          {nil, []string{"ns/relay-0"}, toB(fencing), "Pods still use the claims of node worker-a: ns/relay-0"},
		"257 claims":          {many, nil, toB(fencing), "257 claims to retire, more than 256: c-0, c-1, "},
		"no fencing":          {nil, nil, toB(""), "needs the reference of the old machine's fencing"},
		"no statement":        {nil, nil, TransferOptions{Realm: "lab", LocalIP: "10.77.0.11", Node: "worker-b", MachineUUID: uuidB, FencingRef: fencing}, "needs the statement"},
		"another node's UUID": {nil, nil, TransferOptions{Realm: "lab", LocalIP: "10.77.0.11", Node: "worker-b", MachineUUID: uuidA, FencingRef: fencing, Statement: "s"}, "systemUUID"},
	} {
		f := transferCluster(t)
		f.uids, f.pods = tc.uids, tc.pods
		_, err := Transfer(t.Context(), f, tc.o)
		if err == nil || !strings.Contains(err.Error(), tc.want) || f.updates != 0 {
			t.Errorf("%s: %v after %d updates; want nothing written and an error with %q", name, err, f.updates, tc.want)
		}
	}
}

// TestTransferRetiresManyClaims transfers a record whose first owner holds
// 3840 retired claims: 256 more reach the 4096 of all owners.
func TestTransferRetiresManyClaims(t *testing.T) {
	var uids []string
	for i := range 256 {
		uids = append(uids, fmt.Sprintf("c-%d", i))
	}
	for held, want := range map[int]string{3840: "", 3841: "256 claims to retire besides the 3841 its owners hold, more than 4096 in all"} {
		f := transferCluster(t)
		f.uids = uids
		f.records[recA].Owners[0].RetiredClaimUIDs = make([]string, held)
		_, err := Transfer(t.Context(), f, toB(fencing))
		if want == "" {
			if o := f.records[recA].Owners; err != nil || len(o) != 2 || !slices.Equal(o[1].RetiredClaimUIDs, uids) {
				t.Errorf("%d held: %v, %d owners; want a second owner with the 256 claims", held, err, len(o))
			}
		} else if err == nil || !strings.Contains(err.Error(), want) || f.updates != 0 {
			t.Errorf("%d held: %v after %d updates; want nothing written and an error with %q", held, err, f.updates, want)
		}
	}
}

func TestTransferSameMachineNeedsStatement(t *testing.T) {
	f := transferCluster(t)
	o := TransferOptions{Realm: "lab", LocalIP: "10.77.0.11", Node: "worker-a", MachineUUID: uuidA, Statement: "row 9: no other copy"}
	if _, err := Transfer(t.Context(), f, o); err != nil {
		t.Fatal(err)
	}
	if got := f.records[recA].Owners[1]; got.FencingRef != o.Statement || got.Incarnation != 2 {
		t.Errorf("owner %+v, want the statement as fencingRef at incarnation 2", got)
	}
}

func TestTransferRerunAcksNothingNew(t *testing.T) {
	f := transferCluster(t)
	if _, err := Transfer(t.Context(), f, toB(fencing)); err != nil {
		t.Fatal(err)
	}
	// A conflict after the transfer, as one from an old machine not fenced.
	f.records[recA].Conflicts = 3
	if a, err := Transfer(t.Context(), f, toB(fencing)); err == nil || !strings.Contains(err.Error(), "1 conflicts since") ||
		f.updates != 1 || f.records[recA].ConflictAck != 2 {
		t.Errorf("rerun: %+v, %v, %d updates, conflictAck %d; want an error, 1 update, conflictAck 2", a, err, f.updates, f.records[recA].ConflictAck)
	}
}

func TestTransferAgainNeedsNewReference(t *testing.T) {
	f := transferCluster(t)
	o := TransferOptions{Realm: "lab", LocalIP: "10.77.0.11", Node: "worker-a", MachineUUID: uuidA, Statement: "no other copy"}
	if _, err := Transfer(t.Context(), f, o); err != nil {
		t.Fatal(err)
	}
	// The machine lands in row 10 again, and the node writes a conflict.
	f.records[recA].Conflicts = 3
	if _, err := Transfer(t.Context(), f, o); err == nil || !strings.Contains(err.Error(), "new -fencing-ref") {
		t.Errorf("same statement again: %v, want an error asking for a new -fencing-ref", err)
	}
	o.FencingRef = "virsh destroy lab-w1-copy at 2026-12-09T21:00:00Z"
	a, err := Transfer(t.Context(), f, o)
	if got := f.records[recA].Owners; err != nil || !a.Appended || len(got) != 3 || got[2].Incarnation != 3 || a.To != 3 {
		t.Errorf("new reference: %+v, %v, owners %+v; want a third owner at incarnation 3 and conflictAck 3", a, err, got)
	}
}

// Only a transfer to the same node and machine counts as an earlier run.
func TestTransferSameReference(t *testing.T) {
	for name, edit := range map[string]func(*Owner){
		"another machine": func(o *Owner) { o.MachineUUID = uuidA },
		"another node":    func(o *Owner) { o.NodeName = "worker-a" },
		"a reenroll":      func(o *Owner) { o.Reason = "reenroll" },
	} {
		f := transferCluster(t)
		last := Owner{MachineUUID: uuidB, NodeName: "worker-b", Incarnation: 2, Reason: "transfer", FencingRef: fencing}
		edit(&last)
		f.records[recA].Owners = append(f.records[recA].Owners, last)
		a, err := Transfer(t.Context(), f, toB(fencing))
		if got := f.records[recA].Owners; err != nil || !a.Appended || len(got) != 3 || got[2].Incarnation != 3 {
			t.Errorf("after %s: %+v, %v, owners %+v; want a third owner at incarnation 3", name, a, err, got)
		}
	}
}

// A transfer writes nothing while an OlderOwner conflict is not acknowledged.
func TestTransferOlderOwner(t *testing.T) {
	f := transferCluster(t)
	f.records[recA].OlderOwner = []v1alpha1.Conflict{{NodeName: "worker-c"}}
	want := "OlderOwner conflict of node worker-c"
	if _, err := Transfer(t.Context(), f, toB(fencing)); err == nil || !strings.Contains(err.Error(), want) || f.updates != 0 {
		t.Errorf("Transfer: %v, %d updates; want nothing written and an error with %q", err, f.updates, want)
	}
	f.records[recA].OlderOwner = nil
	if a, err := Transfer(t.Context(), f, toB(fencing)); err != nil || !a.Appended {
		t.Errorf("once acknowledged: %+v, %v; want it appended", a, err)
	}
}

func TestTransferRefusesConflictWhileWriting(t *testing.T) {
	f := transferCluster(t)
	f.meddle = func(f *fakeClient) {
		f.records[recA].Conflicts++
		f.put(f.records[recA])
	}
	if _, err := Transfer(t.Context(), f, toB(fencing)); err == nil || !strings.Contains(err.Error(), "1 more conflicts") {
		t.Errorf("a conflict while writing: %v, want an error", err)
	}
	if n := len(f.records[recA].Owners); n != 1 {
		t.Errorf("%d owners, want 1", n)
	}
}
