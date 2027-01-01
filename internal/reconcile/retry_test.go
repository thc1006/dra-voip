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
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// view is what the reconcile table sees of the node and its record.
func view(t *testing.T, l *fakeLedger, a *fakeAPI) Decision {
	t.Helper()
	rec, st := l.record(), a.latest().Status
	loc := Local{HasRecord: true, MachineUUID: thisMachine, Incarnation: 2, LocalGen: rec.local, AckedGen: rec.acked,
		OpenIntents: rec.intents,
		NonceSeen:   func(n ids.Nonce) bool { return n == thisBoot },
		WriteIDSeen: func(w ids.WriteID) bool { return slices.Contains(rec.writeIDs, w) }}
	ext := External{Exists: true, Generation: uint64(st.Generation), WriterIncarnation: st.WriterIncarnation}
	for _, o := range a.latest().Spec.Owners {
		ext.Owners = append(ext.Owners, Owner{MachineUUID: o.MachineUUID, Incarnation: o.Incarnation})
	}
	ext.TxnID, _ = ids.ParseTxnID(st.TxnID)
	ext.WriteID, _ = ids.ParseWriteID(st.WriteID)
	ext.BootNonce, _ = ids.ParseNonce(st.BootNonce)
	return Evaluate(loc, ext)
}

// failCAS fails every CAS without applying it.
func failCAS(_ context.Context, eo *v1alpha1.EndpointOwnership) error {
	if isCAS(eo) {
		return errors.New("timeout")
	}
	return nil
}

func TestWriteAppliedReplyLost(t *testing.T) {
	// A relaxation falls on row 5, and RetryCAS confirms it without a
	// second CAS.
	r, l, a := withAPI()
	a.loseReply = isCAS
	in, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
	if !errors.Is(err, ErrUnknown) {
		t.Fatalf("relaxation: %v", err)
	}
	if d := view(t, l, a); d.Row != 5 {
		t.Errorf("relaxation: %+v, want row 5", d)
	}
	versions := len(a.history)
	if in, err = r.RetryCAS(t.Context(), in.TxnID); err != nil || in.State != Confirmed || len(a.history) != versions {
		t.Errorf("retry: intent %+v, %d new versions, %v", in, len(a.history)-versions, err)
	}

	// A tightening's sync falls on row 12.
	r, l, a = withAPI()
	a.loseReply = isCAS
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	if err := r.SyncTightenings(t.Context()); err == nil {
		t.Fatal("sync: no error")
	}
	if d := view(t, l, a); d.Row != 12 {
		t.Errorf("sync: %+v, want row 12", d)
	}

	// A relaxation that a tightening abandoned falls on row 11.
	r, l, a = withAPI()
	a.loseReply = isCAS
	if _, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	if err := l.Update(func(tx Tx) error { return r.Tighten(tx, quarantine) }); err != nil {
		t.Fatal(err)
	}
	if d := view(t, l, a); d.Row != 11 || d.Then != 12 {
		t.Errorf("abandoned relaxation: %+v, want row 11 then 12", d)
	}
}

// The sync of the tightenings first settles a CAS whose answer was lost,
// other than a grant's, which waits for its claim's next Prepare. The
// AuthorizeStart's caller still runs.
func TestSyncRetriesUnknownCAS(t *testing.T) {
	for _, c := range []struct {
		kind RelaxKind
		want IntentState
	}{{AuthorizeStart, Confirmed}, {CoolingToAvailable, Confirmed}, {Grant, Sent}} {
		r, l, a := withAPI()
		r.AbandonEnded = func(context.Context, Intent) (bool, error) { return false, nil }
		a.loseReply = isCAS
		if _, err := r.Relax(t.Context(), c.kind, Body{Block: "b"}, nil); !errors.Is(err, ErrUnknown) {
			t.Fatalf("kind %d: %v", c.kind, err)
		}
		a.loseReply = nil
		_ = r.SyncTightenings(t.Context())
		if got := l.record().intents[0].State; got != c.want {
			t.Errorf("kind %d: intent %v after the sync, want %v", c.kind, got, c.want)
		}
	}
}

// An intent whose CAS was never sent, left open when its abandoning failed
// too, is abandoned, and its generation synced.
func TestSyncAbandonsUnsentIntent(t *testing.T) {
	for _, kind := range []RelaxKind{AuthorizeStart, CoolingToAvailable, AddBlock, Grant} {
		r, l, a := withAPI()
		l.rec.local = 6
		l.rec.intents = []Intent{{TxnID: ids.TxnID{1}, Kind: kind, TargetGen: 6, Body: Body{Block: "b"}}}
		err := r.SyncTightenings(t.Context())
		if rec := l.record(); err != nil || !rec.intents[0].Abandoned || rec.acked != 6 || a.latest().Status.Generation != 6 {
			t.Errorf("%v: %v, record %+v at generation %d; want the intent abandoned at 6", kind, err, rec, a.latest().Status.Generation)
		}
	}
}

func TestRetryCAS(t *testing.T) {
	// Not taken: the CAS goes out again on the same base and txnID.
	r, l, a := withAPI()
	a.onUpdate = failCAS
	in, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
	if !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	a.onUpdate = nil
	base := a.latest().ResourceVersion
	got, err := r.RetryCAS(t.Context(), in.TxnID)
	w := l.record().intents[0].Attempts
	if err != nil || got.State != Confirmed || got.BaseRV != base || len(w) != 2 ||
		a.latest().Status.WriteID != w[1].String() || a.latest().Status.TxnID != in.TxnID.String() {
		t.Errorf("intent %+v, attempts %v: %v", got, w, err)
	}
	if _, err := r.RetryCAS(t.Context(), in.TxnID); err == nil || len(l.record().intents[0].Attempts) != 2 {
		t.Errorf("retry of a confirmed intent: %v", err)
	}

	// Past its base under another txnID: it never will be taken.
	r, l, a = withAPI()
	a.onUpdate = failCAS
	if in, err = r.Relax(t.Context(), Grant, Body{Block: "b"}, nil); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	st := a.latest().Status
	st.Conflicts = []v1alpha1.Conflict{{Reason: "Row3"}}
	a.put(st)
	if _, err := r.RetryCAS(t.Context(), in.TxnID); !errors.Is(err, ErrRetry) || !l.record().intents[0].Abandoned ||
		len(l.record().intents[0].Attempts) != 1 {
		t.Errorf("past the base: %v", err)
	}

	// Its txnID under a writeID it never sent is for the table.
	r, l, a = withAPI()
	a.onUpdate = failCAS
	if in, err = r.Relax(t.Context(), Grant, Body{Block: "b"}, nil); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	st = a.latest().Status
	st.TxnID, st.WriteID = in.TxnID.String(), ids.WriteID{7: 9}.String()
	a.put(st)
	if _, err := r.RetryCAS(t.Context(), in.TxnID); !errors.Is(err, ErrTable) || l.record().intents[0].Abandoned {
		t.Errorf("foreign writeID: %v", err)
	}
}

// A CAS that took effect without an answer is confirmed on a record that is
// still this machine's, at the incarnation that wrote it, and has no unacked
// conflict. On any other it is abandoned, except an initialization's.
func TestRetryChecksOwner(t *testing.T) {
	conflict := func(eo *v1alpha1.EndpointOwnership) {
		eo.Status.Conflicts = []v1alpha1.Conflict{{Reason: "ForeignMachine"}}
	}
	owner := func(machine string) func(*v1alpha1.EndpointOwnership) {
		return func(eo *v1alpha1.EndpointOwnership) {
			eo.Spec.Owners = append(eo.Spec.Owners, v1alpha1.Owner{MachineUUID: machine, Incarnation: 3})
		}
	}
	for _, c := range []struct {
		name   string
		kind   RelaxKind
		change func(*v1alpha1.EndpointOwnership)
		want   bool // confirmed
	}{
		{"conflict", Grant, conflict, false},
		{"acked conflict", Grant, func(eo *v1alpha1.EndpointOwnership) { conflict(eo); eo.Spec.ConflictAck = 1 }, true},
		{"another machine", AuthorizeStart, owner(otherMachine), false},
		{"another incarnation", CoolingToAvailable, owner(thisMachine), false},
		{"initialization", Init7, conflict, true},
	} {
		r, l, a := withAPI()
		if c.kind == Init7 {
			a.latest().Status.WriterIncarnation = 1
		}
		a.loseReply = isCAS
		in, err := r.Relax(t.Context(), c.kind, Body{Block: "b"}, nil)
		if !errors.Is(err, ErrUnknown) {
			t.Fatalf("%s: relaxation: %v", c.name, err)
		}
		c.change(a.latest())
		a.put(a.latest().Status)
		in, err = r.RetryCAS(t.Context(), in.TxnID)
		if (err == nil) != c.want || (in.State == Confirmed) != c.want || l.record().intents[0].Abandoned == c.want {
			t.Errorf("%s: %v, intent %+v; want confirmed %t, else abandoned", c.name, err, l.record().intents[0], c.want)
		}
		if err != nil && !errors.Is(err, ErrRetry) {
			t.Errorf("%s: %v, want ErrRetry", c.name, err)
		}
	}
}

func TestKubeletCancelDoesNotCancelRetry(t *testing.T) {
	r, _, a := withAPI()
	a.onUpdate = failCAS
	in, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
	if !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	a.onUpdate = nil
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// kubelet gives up after the retry has read the record.
	a.afterGet = cancel
	if in, err = r.RetryCAS(ctx, in.TxnID); err != nil || in.State != Confirmed {
		t.Errorf("intent %+v: %v", in, err)
	}
}

func TestRetryConflictAfterFirstAttemptLands(t *testing.T) {
	for _, kind := range []RelaxKind{Grant, Init6} {
		r, l, a := withAPI()
		if kind == Init6 {
			l.rec = fakeRecord{}
			a.history[0].Spec.Owners = a.history[0].Spec.Owners[1:]
			a.history[0].Status = v1alpha1.EndpointOwnershipStatus{}
		}
		// The first CAS times out but is still in the API server.
		var first v1alpha1.EndpointOwnershipStatus
		a.onUpdate = func(_ context.Context, eo *v1alpha1.EndpointOwnership) error {
			if eo.Status.TxnID == "" {
				return nil
			}
			first = eo.Status
			return errors.New("timeout")
		}
		in, err := r.Relax(t.Context(), kind, Body{Block: "b"}, nil)
		if !errors.Is(err, ErrUnknown) {
			t.Fatal(err)
		}
		// It takes effect right after the retry has read the base.
		a.onUpdate = nil
		a.afterGet = func() {
			a.afterGet = nil
			a.put(first)
		}
		if _, err := r.RetryCAS(t.Context(), in.TxnID); !errors.Is(err, ErrUnknown) || l.record().intents[0].Abandoned {
			t.Errorf("kind %d, conflict on the retry: %v, intent %+v", kind, err, l.record().intents[0])
		}
		if got, err := r.RetryCAS(t.Context(), in.TxnID); err != nil || got.State != Confirmed {
			t.Errorf("kind %d, next retry: intent %+v, %v", kind, got, err)
		}
	}
}

// SyncTightenings settles the open intent behind an abandoned one: the CAS
// of an AuthorizeStart goes out again only while its caller lives, and a
// Confirmed intent is the caller's to commit.
func TestSyncSettlesOpenIntent(t *testing.T) {
	failed := errors.New("state.db is closed")
	for _, c := range []struct {
		name      string
		state     IntentState
		ended     bool
		err       error
		abandoned bool
		attempts  int
	}{
		{"never sent", Written, false, nil, true, 0},
		{"caller lives", Sent, false, nil, false, 1},
		{"caller ended", Sent, true, nil, false, 0},
		{"caller unknown", Sent, false, failed, false, 0},
		{"confirmed", Confirmed, false, nil, false, 0},
	} {
		r, l, a := withAPI()
		in := Intent{TxnID: ids.TxnID{2}, Kind: AuthorizeStart, TargetGen: 6, State: c.state, BaseRV: a.latest().ResourceVersion}
		l.rec.local, l.rec.intents = 6, []Intent{{TxnID: ids.TxnID{1}, Abandoned: true}, in}
		r.AbandonEnded = func(_ context.Context, got Intent) (bool, error) {
			if got.TxnID != in.TxnID {
				t.Errorf("%s: asked for intent %v", c.name, got.TxnID)
			}
			return c.ended, c.err
		}
		err := r.SyncTightenings(t.Context())
		got := l.record().intents[1]
		if !errors.Is(err, c.err) || got.Abandoned != c.abandoned || len(got.Attempts) != c.attempts {
			t.Errorf("%s: intent %+v, %v; want abandoned %t, %d attempts, %v", c.name, got, err, c.abandoned, c.attempts, c.err)
		}
	}
}
