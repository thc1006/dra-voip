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
	"time"

	clocktesting "k8s.io/utils/clock/testing"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func TestRelaxDeadlineR(t *testing.T) {
	// No witness by R: the CAS never goes out and the intent is abandoned.
	r, l, a := withAPI()
	clk := r.Clock.(*clocktesting.FakeClock)
	a.controller = ""
	a.onUpdate = func(context.Context, *v1alpha1.EndpointOwnership) error {
		clk.Step(R)
		return nil
	}
	_, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
	in := l.record().intents[0]
	if !errors.Is(err, ErrRetry) || errors.Is(err, ErrUnknown) || !in.Abandoned || len(in.Attempts) != 0 {
		t.Errorf("no witness: %v, intent %+v", err, in)
	}

	// R passes after the base read: the CAS does not go out.
	r, l, a = withAPI()
	clk = r.Clock.(*clocktesting.FakeClock)
	gets := 0
	a.afterGet = func() {
		if gets++; gets == 2 {
			clk.Step(R)
		}
	}
	_, err = r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
	in = l.record().intents[0]
	if !errors.Is(err, ErrRetry) || !in.Abandoned || len(in.Attempts) != 0 {
		t.Errorf("R after the base read: %v, intent %+v", err, in)
	}
}

// The CAS waits for its answer until TAPI or R has passed, whichever comes
// first. Without an answer, the outcome is unknown and the intent stays,
// to be retried.
func TestRelaxDeadlineCASAnswer(t *testing.T) {
	for _, c := range []struct {
		name         string
		witness, cas time.Duration
		confirmed    bool
	}{
		{"one tick before TAPI", 0, TAPI - time.Nanosecond, true},
		{"at TAPI", 0, TAPI, false},
		{"one tick before R", R - time.Second, time.Second - time.Nanosecond, true},
		{"at R", R - time.Second, time.Second, false},
		{"one tick after R", R - time.Second, time.Second + time.Nanosecond, false},
	} {
		r, l, a := withAPI()
		clk := r.Clock.(*clocktesting.FakeClock)
		a.onUpdate = func(ctx context.Context, eo *v1alpha1.EndpointOwnership) error {
			if isCAS(eo) {
				clk.Step(c.cas)
				return ctx.Err()
			}
			clk.Step(c.witness)
			return nil
		}
		_, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
		in := l.record().intents[0]
		if c.confirmed && (err != nil || in.State != Confirmed) ||
			!c.confirmed && (!errors.Is(err, ErrUnknown) || !errors.Is(err, ErrRetry) || in.Abandoned || in.State != Sent || len(in.Attempts) != 1) {
			t.Errorf("answer %s: %v, intent %+v", c.name, err, in)
		}
	}
}

// The Sent write takes the rest of R, or one tick less: the CAS goes out
// only while R lasts.
func TestRelaxDeadlineSentWrite(t *testing.T) {
	for _, c := range []struct {
		step time.Duration
		sent bool
	}{{R - time.Nanosecond, true}, {R, false}, {R + time.Nanosecond, false}} {
		r, l, a := withAPI()
		clk := r.Clock.(*clocktesting.FakeClock)
		l.committed = func(rec fakeRecord) {
			if len(rec.intents) == 1 && rec.intents[0].State == Sent {
				l.committed = nil
				clk.Step(c.step)
			}
		}
		_, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
		in, gen := l.record().intents[0], a.latest().Status.Generation
		if c.sent && (err != nil || in.State != Confirmed || gen != 6) ||
			!c.sent && (!errors.Is(err, ErrRetry) || errors.Is(err, ErrUnknown) || !in.Abandoned || gen != 5) {
			t.Errorf("Sent write of %v: %v, intent %+v, generation %d", c.step, err, in, gen)
		}
	}
}

func TestRelaxDeadlineConfirmedCASCompletes(t *testing.T) {
	r, l, a := withAPI()
	clk := r.Clock.(*clocktesting.FakeClock)
	// The CAS is answered one tick before R, and the Confirmed write ends
	// after R: R does not cut the tail.
	a.onUpdate = func(ctx context.Context, eo *v1alpha1.EndpointOwnership) error {
		if isCAS(eo) {
			clk.Step(time.Second - time.Nanosecond)
			return ctx.Err()
		}
		clk.Step(R - time.Second)
		return nil
	}
	l.committed = func(rec fakeRecord) {
		if len(rec.intents) == 1 && rec.intents[0].State == Confirmed {
			l.committed = nil
			clk.Step(TPost)
		}
	}
	in, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
	if err != nil || in.State != Confirmed {
		t.Fatalf("intent %+v: %v", in, err)
	}
	// A tightening of another block meanwhile is not synced by the commit.
	if err := l.Update(func(tx Tx) error { return tx.SetGens(7, 5) }); err != nil {
		t.Fatal(err)
	}
	if err := l.Update(func(tx Tx) error { return r.Commit(tx, in.TxnID) }); err != nil {
		t.Fatal(err)
	}
	rec, st := l.record(), a.latest().Status
	if rec.local != 7 || rec.acked != 6 || len(rec.intents) != 0 {
		t.Errorf("record %+v", rec)
	}
	if st.Generation != 6 || st.TxnID != in.TxnID.String() || st.WriteID != rec.writeIDs[len(rec.writeIDs)-1].String() {
		t.Errorf("status %+v", st)
	}
}

func TestKubeletCancelDoesNotCancelCAS(t *testing.T) {
	r, _, a := withAPI()
	ctx, cancel := context.WithCancel(t.Context())
	a.onUpdate = func(context.Context, *v1alpha1.EndpointOwnership) error {
		cancel()
		return nil
	}
	if in, err := r.Relax(ctx, Grant, Body{Block: "b"}, nil); err != nil || in.State != Confirmed || a.latest().Status.Generation != 6 {
		t.Errorf("intent %+v: %v", in, err)
	}
}

func TestRelaxRemainingTime(t *testing.T) {
	for _, c := range []struct {
		name string
		left time.Duration
		ok   bool
	}{
		{"enough", R + TPost, true},
		{"short", R + TPost - time.Nanosecond, false},
		{"canceled", -1, false},
	} {
		r, l, _ := withAPI()
		ctx, cancel := context.WithDeadline(t.Context(), r.Clock.Now().Add(c.left))
		if c.left < 0 {
			cancel()
		}
		_, err := r.Relax(ctx, Grant, Body{Block: "b"}, nil)
		cancel()
		if (err == nil) != c.ok || !c.ok && len(l.record().intents) != 0 {
			t.Errorf("%s: %v, %d intents", c.name, err, len(l.record().intents))
		}
		if c.left < 0 && errors.Is(err, ErrRetry) {
			t.Errorf("canceled: %v, want no ErrRetry", err)
		}
	}
}

func TestRelaxWaitsForTheLock(t *testing.T) {
	r, l, _ := withAPI()
	clk := r.Clock.(*clocktesting.FakeClock)
	// Another relaxation holds the external lock.
	if _, _, err := locks.Acquire(t.Context(), locks.External, r.ext, 0); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil)
		done <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); clk.Waiters() < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("Relax does not wait")
		}
	}
	clk.Step(R - 8*TAPI - Ww - time.Nanosecond)
	select {
	case err := <-done:
		t.Fatalf("gave up before its share of R: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	clk.Step(time.Nanosecond)
	select {
	case err := <-done:
		if !errors.Is(err, ErrRetry) || len(l.record().intents) != 0 {
			t.Errorf("%v, %d intents", err, len(l.record().intents))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting for the lock")
	}
}

// The check gets the base under the external lock; its error abandons the
// intent before the CAS.
func TestRelaxCheck(t *testing.T) {
	r, l, _ := withAPI()
	refused := errors.New("refused")
	var rv string
	_, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, func(eo *v1alpha1.EndpointOwnership) error {
		rv = eo.ResourceVersion
		if _, _, err := locks.Acquire(t.Context(), locks.External, r.ext, time.Millisecond); !errors.Is(err, locks.ErrLockTimeout) {
			t.Errorf("external lock in the check: %v, want it held", err)
		}
		return refused
	})
	in := l.record().intents[0]
	if !errors.Is(err, refused) || !in.Abandoned || len(in.Attempts) != 0 || rv == "" || rv != in.BaseRV {
		t.Errorf("%v, intent %+v, check saw resourceVersion %q", err, in, rv)
	}
}

// The external lock comes first (decision 21): a holder of a per-UID
// lock that takes it panics in a test.
func TestExternalLockAfterPerUID(t *testing.T) {
	r, _, _ := withAPI()
	ctx, release, err := locks.Acquire(t.Context(), locks.PerUID, locks.NewLock(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, c := range []struct {
		name string
		f    func()
	}{
		{"Relax", func() { _, _ = r.Relax(ctx, Grant, Body{Block: "b"}, nil) }},
		{"SyncTightenings", func() { _ = r.SyncTightenings(ctx) }},
		{"RetryCAS", func() { _, _ = r.RetryCAS(ctx, ids.TxnID{1}) }},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s took the external lock under a per-UID lock without a panic", c.name)
				}
			}()
			c.f()
		}()
	}
}

// TestRelaxKeepsLockRank takes the external lock again below the witness
// request of a relaxation: the rank check refuses it.
func TestRelaxKeepsLockRank(t *testing.T) {
	r, _, a := withAPI()
	var nested []any
	a.onUpdate = func(ctx context.Context, eo *v1alpha1.EndpointOwnership) error {
		if isCAS(eo) {
			return nil
		}
		defer func() { nested = append(nested, recover()) }()
		if _, unlock, err := locks.Acquire(ctx, locks.External, locks.NewLock(), 0); err == nil {
			unlock()
		}
		return nil
	}
	if _, err := r.Relax(t.Context(), Grant, Body{Block: "b"}, nil); err != nil {
		t.Fatal(err)
	}
	if len(nested) == 0 || slices.Contains(nested, nil) {
		t.Errorf("nested takes of the external lock: %v, want each refused", nested)
	}
}

// A transfer to this machine while the node runs: row 7's CAS writes the
// new owner's incarnation, and the relaxations after it pass their base
// check.
func TestInit7TakesNewIncarnation(t *testing.T) {
	r, l, a := withAPI()
	a.history[0].Spec.Owners = append(a.history[0].Spec.Owners, v1alpha1.Owner{MachineUUID: thisMachine, Incarnation: 3})
	l.rec.local, l.rec.acked = 0, 0
	in, err := r.Relax(t.Context(), Init7, Body{}, nil)
	if err == nil {
		err = l.Update(func(tx Tx) error { return r.Commit(tx, in.TxnID) })
	}
	if err != nil {
		t.Fatalf("row 7: %v", err)
	}
	if got := a.latest().Status.WriterIncarnation; got != 3 {
		t.Errorf("writerIncarnation %d after row 7, want 3", got)
	}
	if _, err := r.Relax(t.Context(), AddBlock, Body{Block: "b"}, nil); err != nil {
		t.Errorf("relaxation after row 7: %v", err)
	}
}
