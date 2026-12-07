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
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// date is the Date of the API server's responses.
var date = time.Date(2026, 12, 8, 1, 2, 3, 0, time.UTC)

// withAPI is a node at generation 5 whose record is as written last.
func withAPI() (*Reconciler, *fakeLedger, *fakeAPI) {
	l := &fakeLedger{rec: fakeRecord{local: 5, acked: 5, writeIDs: []ids.WriteID{lastWrite}}}
	a := newFakeAPI(base())
	a.date, a.readTime = date, date
	r := New(Config{Name: recordName, MachineUUID: thisMachine, Incarnation: 2, BootNonce: thisBoot,
		WitnessSource: SourceNone, External: a, Ledger: l})
	return r, l, a
}

func TestWitnessRequestRewrittenOnce(t *testing.T) {
	for replaced, ok := range []bool{true, true, false} {
		r, _, a := withAPI()
		a.replace = replaced
		_, err := r.witness(t.Context(), Grant, ids.Nonce{5})
		if (err == nil) != ok || a.requests != min(replaced+1, 2) {
			t.Errorf("replaced %d times: %d requests, %v", replaced, a.requests, err)
		}
	}
	r, _, a := withAPI()
	if _, err := r.witness(t.Context(), Grant, ids.Nonce{5}); err != nil {
		t.Fatal(err)
	}
	if req := a.history[1].Status.WitnessRequest; req.Nonce != (ids.Nonce{5}).String() || len(req.SetIDs) != 2 || req.SetIDs[0] != 1 || req.SetIDs[1] != 3 {
		t.Errorf("request %+v, want nonce 05... and sets 1, 3", req)
	}
}

func TestWitnessNoneMode(t *testing.T) {
	for _, c := range []struct {
		node, controller string
		ok               bool
	}{
		{SourceNone, SourceNone, true},
		{SourceNone, SourceKamailio, false},
		{SourceKamailio, SourceNone, false},
		{SourceKamailio, SourceKamailio, true},
	} {
		r, _, a := withAPI()
		r.WitnessSource, a.controller = c.node, c.controller
		// An ignored answer is followed by a replaced request, which
		// ends the wait after one rewrite.
		a.replaceAnswered = !c.ok
		_, err := r.witness(t.Context(), AddBlock, ids.Nonce{5})
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrRetry) {
			t.Errorf("node %s, controller %s: %v", c.node, c.controller, err)
		}
	}
}

func TestWitnessShowsDialogs(t *testing.T) {
	for _, c := range []struct {
		name         string
		counts       []v1alpha1.WitnessCount
		unattributed int64
	}{
		{"on a set of the record", []v1alpha1.WitnessCount{{SetID: 1, ClaimUID: "c", Epoch: "e", Dialogs: 1}}, 0},
		{"unattributed", nil, 1},
	} {
		r, _, a := withAPI()
		a.counts, a.unattributed = c.counts, c.unattributed
		if _, err := r.witness(t.Context(), Grant, ids.Nonce{5}); !errors.Is(err, ErrRetry) {
			t.Errorf("%s: %v, want ErrRetry", c.name, err)
		}
	}
}

func TestWitnessRequestChecksBase(t *testing.T) {
	r, _, a := withAPI()
	a.history[0].Spec.Owners[1].MachineUUID = otherMachine
	if _, err := r.witness(t.Context(), Grant, ids.Nonce{5}); !errors.Is(err, ErrTable) || a.requests != 0 {
		t.Errorf("%d requests, %v", a.requests, err)
	}
}
