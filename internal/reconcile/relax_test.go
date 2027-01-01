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

package reconcile

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const recordName = "lab.10.77.0.10"

var (
	thisBoot  = ids.Nonce{0xb0, 1}
	lastWrite = ids.WriteID{7: 4, 8: 0xaa}
)

// base is a record this node wrote last: generation 5, after one transfer.
func base() *v1alpha1.EndpointOwnership {
	return &v1alpha1.EndpointOwnership{
		ObjectMeta: metav1.ObjectMeta{Name: recordName, ResourceVersion: "41"},
		Spec: v1alpha1.EndpointOwnershipSpec{
			Blocks: []v1alpha1.BlockEntry{{KamailioSetID: 3}, {KamailioSetID: 1}, {KamailioSetID: 3}},
			Owners: []v1alpha1.Owner{{MachineUUID: otherMachine, Incarnation: 1}, {MachineUUID: thisMachine, Incarnation: 2}},
		},
		Status: v1alpha1.EndpointOwnershipStatus{Generation: 5, WriterIncarnation: 2, BootNonce: thisBoot.String(), WriteID: lastWrite.String()},
	}
}

func TestBeginWritesIntent(t *testing.T) {
	l := &fakeLedger{rec: fakeRecord{local: 5, acked: 5}}
	r := New(Config{Ledger: l})
	body := Body{Block: "b-10-77-0-10-20000-20255", ToState: "Prepared", ClaimUID: "0d8a5f4e-1b2c-4d3e-8f9a-0b1c2d3e4f5a"}
	in, err := r.begin(AddBlock, body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.begin(AuthorizeStart, body); err == nil {
		t.Fatal("a second intent while one is open")
	}
	rec := l.record()
	if in.TxnID == (ids.TxnID{}) || in.TargetGen != 6 || in.State != Written || in.Kind != AddBlock || in.Init || in.Body != body {
		t.Errorf("intent %+v", in)
	}
	if rec.local != 6 || rec.acked != 5 || len(rec.intents) != 1 || !reflect.DeepEqual(rec.intents[0], in) {
		t.Errorf("record %+v, want intent %+v", rec, in)
	}
	l = &fakeLedger{}
	if in, err := New(Config{Ledger: l}).begin(Init6, Body{}); err != nil || !in.Init || in.TargetGen != 1 {
		t.Errorf("init6: intent %+v, %v", in, err)
	}
}

func TestBeginRefuses(t *testing.T) {
	open := Intent{TxnID: ids.TxnID{9}, Kind: Grant, TargetGen: 6, Body: Body{Block: "c", ClaimUID: "claim-x"}}
	add := Intent{TxnID: ids.TxnID{8}, Kind: AddBlock, TargetGen: 6, Body: Body{Block: "c"}}
	initial := Intent{TxnID: ids.TxnID{7}, Kind: Init6, Init: true, TargetGen: 6}
	for _, c := range []struct {
		name string
		rec  fakeRecord
		want string
	}{
		{"tightening not synced", fakeRecord{local: 6, acked: 5}, "generation 6 is not synced"},
		{"open intent", fakeRecord{local: 6, acked: 5, intents: []Intent{open}}, `is open: Grant of block "c" for claim "claim-x"`},
		{"open offer", fakeRecord{local: 6, acked: 5, intents: []Intent{add}}, `is open: AddBlock or CoolingToAvailable of block "c"`},
		{"open initialization", fakeRecord{local: 6, acked: 5, intents: []Intent{initial}}, "is open: an initialization"},
	} {
		l := &fakeLedger{rec: c.rec}
		_, err := New(Config{Ledger: l}).begin(AddBlock, Body{Block: "b"})
		if !errors.Is(err, ErrRetry) || !strings.HasSuffix(err.Error(), c.want) {
			t.Errorf("%s: %v, want ErrRetry with %q", c.name, err, c.want)
		}
		if rec := l.record(); rec.local != c.rec.local || len(rec.intents) != len(c.rec.intents) {
			t.Errorf("%s: record changed to %+v", c.name, rec)
		}
	}
	// An abandoned intent no longer stands in the way.
	open.Abandoned = true
	l := &fakeLedger{rec: fakeRecord{local: 6, acked: 6, intents: []Intent{open}}}
	if _, err := New(Config{Ledger: l}).begin(AddBlock, Body{Block: "b"}); err != nil {
		t.Errorf("after an abandoned intent: %v", err)
	}
}

func TestCheckBase(t *testing.T) {
	for _, c := range []struct {
		name string
		kind RelaxKind
		edit func(*v1alpha1.EndpointOwnership)
		ok   bool
	}{
		{"as written", Grant, func(*v1alpha1.EndpointOwnership) {}, true},
		{"other machine", Grant, func(eo *v1alpha1.EndpointOwnership) { eo.Spec.Owners[1].MachineUUID = otherMachine }, false},
		{"newer incarnation", AddBlock, func(eo *v1alpha1.EndpointOwnership) { eo.Spec.Owners[1].Incarnation = 3 }, false},
		{"written by the newer incarnation", Grant, func(eo *v1alpha1.EndpointOwnership) {
			eo.Spec.Owners[1].Incarnation, eo.Status.WriterIncarnation = 3, 3
		}, false},
		{"no owner", Grant, func(eo *v1alpha1.EndpointOwnership) { eo.Spec.Owners = nil }, false},
		{"older writer", AddBlock, func(eo *v1alpha1.EndpointOwnership) { eo.Status.WriterIncarnation = 1 }, false},
		{"older boot", AuthorizeStart, func(eo *v1alpha1.EndpointOwnership) { eo.Status.BootNonce = ids.Nonce{1}.String() }, false},
		{"generation ahead", Grant, func(eo *v1alpha1.EndpointOwnership) { eo.Status.Generation = 6 }, false},
		{"generation behind", Grant, func(eo *v1alpha1.EndpointOwnership) { eo.Status.Generation = 4 }, false},
		{"foreign writeID", CoolingToAvailable, func(eo *v1alpha1.EndpointOwnership) { eo.Status.WriteID = ids.WriteID{7: 4, 8: 0xab}.String() }, false},
		{"no writeID", Grant, func(eo *v1alpha1.EndpointOwnership) { eo.Status.WriteID = "" }, false},
		{"unacked conflict", Grant, func(eo *v1alpha1.EndpointOwnership) {
			eo.Status.Conflicts = []v1alpha1.Conflict{{Reason: "Row10"}}
		}, false},
		{"acked conflict", Grant, func(eo *v1alpha1.EndpointOwnership) {
			eo.Status.Conflicts, eo.Spec.ConflictAck = []v1alpha1.Conflict{{Reason: "Row10"}}, 1
		}, true},
		{"init6", Init6, func(eo *v1alpha1.EndpointOwnership) { eo.Status = v1alpha1.EndpointOwnershipStatus{} }, true},
		{"init6 written before", Init6, func(*v1alpha1.EndpointOwnership) {}, false},
		{"init7", Init7, func(eo *v1alpha1.EndpointOwnership) {
			eo.Status.WriterIncarnation, eo.Status.BootNonce, eo.Status.WriteID = 1, ids.Nonce{1}.String(), ids.WriteID{3}.String()
		}, true},
		{"init7 written before", Init7, func(*v1alpha1.EndpointOwnership) {}, false},
	} {
		l := &fakeLedger{rec: fakeRecord{local: 5, acked: 5, writeIDs: []ids.WriteID{{7: 3}, lastWrite}}}
		r := New(Config{MachineUUID: thisMachine, Incarnation: 2, BootNonce: thisBoot, Ledger: l})
		eo := base()
		c.edit(eo)
		err := l.Update(func(tx Tx) error { return r.checkBase(tx, c.kind, eo) })
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrTable) {
			t.Errorf("%s: %v, want ok %v", c.name, err, c.ok)
		}
	}
}
