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
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	clocktesting "k8s.io/utils/clock/testing"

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
		WitnessSource: v1alpha1.WitnessSourceNone, External: a, Ledger: l, Clock: clocktesting.NewFakeClock(time.Now())})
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
		{v1alpha1.WitnessSourceNone, v1alpha1.WitnessSourceNone, true},
		{v1alpha1.WitnessSourceNone, v1alpha1.WitnessSourceKamailio, false},
		{v1alpha1.WitnessSourceKamailio, v1alpha1.WitnessSourceNone, false},
		{v1alpha1.WitnessSourceKamailio, v1alpha1.WitnessSourceKamailio, true},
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

func TestRelaxWritesIntentBeforeWitness(t *testing.T) {
	r, l, a := withAPI()
	var at []fakeRecord
	a.onUpdate = func(context.Context, *v1alpha1.EndpointOwnership) error {
		at = append(at, l.record())
		return nil
	}
	in, eo, err := r.toBase(t.Context(), Grant, Body{Block: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(at) != 1 || len(at[0].intents) != 1 || at[0].intents[0].TxnID != in.TxnID || at[0].local != 6 {
		t.Fatalf("at the witness request: %+v", at)
	}
	if req := a.history[1].Status.WitnessRequest; req.Nonce != in.Witness.String() {
		t.Errorf("request %+v, intent %+v", req, in)
	}
	if eo.ResourceVersion != a.latest().ResourceVersion || in.BaseRV != eo.ResourceVersion {
		t.Errorf("base %s, intent %+v", eo.ResourceVersion, in)
	}
	if got := l.record().intents[0]; !reflect.DeepEqual(got, in) || got.State != Written {
		t.Errorf("stored %+v, want %+v", got, in)
	}

	// An intent abandoned while the witness is awaited gets no base.
	r, l, a = withAPI()
	a.onUpdate = func(context.Context, *v1alpha1.EndpointOwnership) error {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.rec.intents[0].Abandoned = true
		return nil
	}
	if in, _, err := r.toBase(t.Context(), Grant, Body{Block: "b"}); !errors.Is(err, ErrRetry) || l.record().intents[0].BaseRV != "" {
		t.Errorf("abandoned intent %+v: %v", in, err)
	}
}

func TestWitnessStaleAfter5s(t *testing.T) {
	for _, c := range []struct {
		read time.Duration // before the Date of the base read
		ok   bool
	}{
		{0, true},
		{4 * time.Second, true},
		{4*time.Second + time.Nanosecond, false},
		{-time.Second, true},
		{-time.Second - time.Nanosecond, false}, // the clocks disagree
	} {
		r, _, a := withAPI()
		a.readTime = date.Add(-c.read)
		_, _, err := r.toBase(t.Context(), Grant, Body{Block: "b"})
		if (err == nil) != c.ok {
			t.Errorf("witness read %v before Date: %v, want ok %v", c.read, err, c.ok)
		}
	}
	// A transfer's initialization has no witness to be stale.
	r, l, a := withAPI()
	l.rec = fakeRecord{}
	a.history[0].Spec.Owners[1].Incarnation, r.Incarnation = 3, 3
	a.readTime = date.Add(-time.Hour)
	if _, _, err := r.toBase(t.Context(), Init7, Body{}); err != nil || a.requests != 0 {
		t.Errorf("init7: %d requests, %v", a.requests, err)
	}
}
