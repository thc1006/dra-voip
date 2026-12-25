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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// isCAS tells a CAS from a witness request, which keeps the writeID.
func isCAS(eo *v1alpha1.EndpointOwnership) bool { return eo.Status.WriteID != lastWrite.String() }

func toCAS(t *testing.T, r *Reconciler, kind RelaxKind) (Intent, error) {
	t.Helper()
	in, base, err := r.toBase(t.Context(), kind, Body{Block: "b"})
	if err != nil {
		t.Fatal(err)
	}
	return r.cas(t.Context(), in, base)
}

func TestRelaxInit6(t *testing.T) {
	r, l, a := withAPI()
	l.rec = fakeRecord{}
	a.history[0].Spec.Owners = a.history[0].Spec.Owners[1:]
	a.history[0].Status = v1alpha1.EndpointOwnershipStatus{}
	in, err := toCAS(t, r, Init6)
	if err == nil {
		err = l.Update(func(tx Tx) error { return r.Commit(tx, in.TxnID) })
	}
	st := a.latest().Status
	if err != nil || l.record().acked != 1 || st.Generation != 1 || st.WriterIncarnation != 2 ||
		st.BootNonce != thisBoot.String() || st.TxnID != in.TxnID.String() || a.requests != 1 {
		t.Errorf("%v, status %+v", err, st)
	}
}

func TestRelaxCASConflict(t *testing.T) {
	r, l, a := withAPI()
	var log bytes.Buffer
	r.Events = events.New(&log, "", 0, func() (int64, int64) { return 0, 0 })
	a.onUpdate = func(_ context.Context, eo *v1alpha1.EndpointOwnership) error {
		if isCAS(eo) {
			return apierrors.NewConflict(schema.GroupResource{Resource: "endpointownerships"}, eo.Name, nil)
		}
		return nil
	}
	_, err := toCAS(t, r, Grant)
	if in := l.record().intents[0]; !errors.Is(err, ErrRetry) || errors.Is(err, ErrUnknown) || !in.Abandoned {
		t.Errorf("%v, intent %+v", err, in)
	}
	if want := `{"conflict":true,"kind":"Grant","ok":false,`; !strings.Contains(log.String(), want) {
		t.Errorf("events %s, want a cas with %s", log.String(), want)
	}
}

// A CAS without an answer is recorded as no conflict: it may have taken
// effect.
func TestCASUnanswered(t *testing.T) {
	r, _, a := withAPI()
	var log bytes.Buffer
	r.Events = events.New(&log, "", 0, func() (int64, int64) { return 0, 0 })
	a.onUpdate = func(_ context.Context, eo *v1alpha1.EndpointOwnership) error {
		if isCAS(eo) {
			return syscall.ECONNRESET
		}
		return nil
	}
	_, err := toCAS(t, r, Grant)
	if want := `{"conflict":false,"kind":"Grant","ok":false,`; !errors.Is(err, ErrUnknown) || !strings.Contains(log.String(), want) {
		t.Errorf("%v, events %s, want an unknown outcome and a cas with %s", err, log.String(), want)
	}
}

func TestCASSkipsAbandonedIntent(t *testing.T) {
	// Abandoned after the base read: no CAS goes out.
	r, l, a := withAPI()
	in, base, err := r.toBase(t.Context(), Grant, Body{Block: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Update(func(tx Tx) error { return tx.Abandon(in.TxnID) }); err != nil {
		t.Fatal(err)
	}
	versions := len(a.history)
	if _, err := r.cas(t.Context(), in, base); !errors.Is(err, ErrRetry) || len(a.history) != versions {
		t.Errorf("CAS of an abandoned intent: %v, %d versions, want %d", err, len(a.history), versions)
	}

	// Abandoned while its CAS is in flight: the CAS took effect, which is
	// for the table, not a success.
	r, l, a = withAPI()
	a.onUpdate = func(_ context.Context, eo *v1alpha1.EndpointOwnership) error {
		if isCAS(eo) {
			return l.Update(func(tx Tx) error { return tx.Abandon(l.rec.intents[0].TxnID) })
		}
		return nil
	}
	if _, err := toCAS(t, r, Grant); !errors.Is(err, ErrTable) || errors.Is(err, ErrRetry) || a.latest().Status.Generation != 6 {
		t.Errorf("CAS took effect after abandon: %v", err)
	}
}

func TestCASConfirmedNotStored(t *testing.T) {
	r, l, a := withAPI()
	l.failConfirm = true
	_, err := toCAS(t, r, Grant)
	if in := l.record().intents[0]; !errors.Is(err, ErrUnknown) || !errors.Is(err, ErrRetry) || in.State != Sent || a.latest().Status.Generation != 6 {
		t.Errorf("%v, intent %+v", err, in)
	}
}

func TestCommitNeedsConfirmed(t *testing.T) {
	for _, c := range []struct {
		name      string
		state     IntentState
		abandoned bool
	}{
		{"written", Written, false},
		{"sent", Sent, false},
		{"abandoned", Confirmed, true},
	} {
		in := Intent{TxnID: ids.TxnID{4}, Kind: Grant, TargetGen: 6, State: c.state, Abandoned: c.abandoned}
		l := &fakeLedger{rec: fakeRecord{local: 6, acked: 5, intents: []Intent{in}}}
		r := New(Config{Ledger: l})
		if err := l.Update(func(tx Tx) error { return r.Commit(tx, in.TxnID) }); err == nil || l.record().acked != 5 {
			t.Errorf("%s: committed, %v", c.name, err)
		}
	}
}

func TestRelaxRecordsCASAndExternalLock(t *testing.T) {
	r, _, a := withAPI()
	var log bytes.Buffer
	r.Events = events.New(&log, "", 0, func() (int64, int64) { return 0, 0 })
	a.onUpdate = func(_ context.Context, eo *v1alpha1.EndpointOwnership) error {
		if isCAS(eo) {
			r.Clock.(*clocktesting.FakeClock).Step(time.Second)
		}
		return nil
	}
	in, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for l := range strings.Lines(log.String()) {
		var e events.Event
		if err := json.Unmarshal([]byte(strings.TrimPrefix(l, events.Prefix)), &e); err != nil {
			t.Fatalf("event %q: %v", l, err)
		}
		got = append(got, e.Kind+" "+string(e.Data))
	}
	want := []string{
		`cas {"conflict":false,"kind":"Grant","ok":true,"tookNs":1000000000,"txn":"` + in.TxnID.String() + `"}`,
		`external-lock {"heldNs":1000000000,"holder":"Grant","waitNs":0}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
