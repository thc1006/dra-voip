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
	"os"
	"slices"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// syncedStatus runs SyncEpochStatus and returns its error and the node
// status of epoch's RelayEpoch then.
func (tn *testNode) syncedStatus(t *testing.T, epoch ids.EpochID) (v1alpha1.RelayNodeStatus, error) {
	t.Helper()
	err := tn.SyncEpochStatus(t.Context())
	re, gerr := tn.res.Get(t.Context(), tn.recorded(t, epoch))
	if gerr != nil {
		t.Fatal(gerr)
	}
	return re.Status.Node, err
}

// setPhase writes phase to the RelayEpoch name, as another writer would.
func (tn *testNode) setPhase(name, phase string) {
	tn.res.mu.Lock()
	defer tn.res.mu.Unlock()
	re := tn.res.objs[name]
	re.Status.Node.Phase = phase
	re.ResourceVersion += "w"
}

// Each fact state.db records gives its phase (decision 2).
func TestEpochPhase(t *testing.T) {
	confirmed := func(e *state.Epoch) { e.Confirmed = true }
	ready := func(e *state.Epoch) { e.Confirmed, e.ReadyToRegister = true, true }
	draining := func(e *state.Epoch) { ready(e); e.Draining.Source = "ReportDraining" }
	drained := func(e *state.Epoch) { draining(e); e.DrainReport.Seq = 7 }
	ended := func(e *state.Epoch) { drained(e); e.End = "PlannedEnd" }
	held := func(*state.BlockRecord) {}
	quarantined := func(b *state.BlockRecord) { b.State = "Quarantined" }
	for _, c := range []struct {
		name          string
		epoch         func(*state.Epoch)
		block         func(*state.BlockRecord)
		revoke        bool
		phase, reason string
	}{
		{"authorized", func(*state.Epoch) {}, held, false, "Starting", ""},
		{"confirmed", confirmed, held, false, "Serving", ""},
		{"ready", ready, held, false, "Registrable", ""},
		{"ready, revoked", ready, held, true, "Serving", ""},
		{"ready, holder cleared", ready, func(b *state.BlockRecord) { b.ClaimUID = "" }, false, "Serving", ""},
		{"draining", draining, held, false, "Draining", ""},
		{"drain report", drained, held, false, "DrainComplete", ""},
		{"quarantined", drained, quarantined, false, "Quarantined", ""},
		{"ended", ended, quarantined, false, "Ended", "PlannedEnd"},
	} {
		tn := newTestNode(t)
		alive := true
		epoch := tn.started(t, &alive)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) (err error) {
			if c.revoke {
				_, err = tx.AddClaim(state.Revoked, testUID, state.ClaimEntry{Record: testRecord, Block: testBlock, Source: state.SourceUnprepare})
			}
			return errors.Join(err, tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error { c.block(b); return nil }),
				tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error { c.epoch(e); return nil }))
		})
		if err != nil {
			t.Fatal(err)
		}
		var phase, reason string
		err = tn.Ledger.view(func(tx *ledgerTx) (err error) { phase, reason, err = tn.phase(tx, epoch); return err })
		if err != nil || phase != c.phase || reason != c.reason {
			t.Errorf("%s: phase %q, reason %q, %v; want %q, %q", c.name, phase, reason, err, c.phase, c.reason)
		}
	}
}

// An Unprepare that commits while the round reads the RelayEpoch counts:
// the revoked claim's epoch is not written Registrable. Its end is.
func TestEpochStatusRacesUnprepare(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := tn.readyToRegister(t.Context(), os.Getpid(), epoch); r.Result != authority.OK {
		t.Fatalf("ReadyToRegister: %+v", r)
	}
	tn.res.onGet = func() {
		tn.res.onGet = nil
		if err := tn.unprepare(t, testUID); err != nil {
			t.Error(err)
		}
	}
	if got, err := tn.syncedStatus(t, epoch); err != nil || got.Phase != "Serving" {
		t.Errorf("status %+v, %v; want Serving", got, err)
	}
	// The epoch of the released claim still reaches Ended.
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeEpoch(testRecord, epoch, func(e *state.Epoch) error { e.End = "UnplannedEnd"; return nil })
	})
	if got, serr := tn.syncedStatus(t, epoch); err != nil || serr != nil || got.Phase != "Ended" || got.EndReason != "UnplannedEnd" {
		t.Errorf("after the end: status %+v, %v, %v; want Ended, UnplannedEnd", got, err, serr)
	}
}

// A phase never moves back: not below the object's, nor over a phase
// written after the read. Another epoch's object of the name is left.
func TestEpochStatusNeverBack(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	name := tn.recorded(t, epoch)
	tn.setPhase(name, "Draining")
	if got, err := tn.syncedStatus(t, epoch); err != nil || got.Phase != "Draining" || tn.res.updates != 0 {
		t.Errorf("over Draining: status %+v, %v, %d updates; want Draining, none", got, err, tn.res.updates)
	}
	tn.setPhase(name, "Starting")
	tn.res.onGet = func() {
		tn.res.onGet = nil
		tn.setPhase(name, "Ended")
	}
	if got, err := tn.syncedStatus(t, epoch); !apierrors.IsConflict(err) || got.Phase != "Ended" {
		t.Errorf("Ended after the read: status %+v, %v; want Ended, a conflict", got, err)
	}
	tn.setPhase(name, "")
	tn.res.objs[name].Spec.Epoch = ids.EpochID{1}.String()
	if got, err := tn.syncedStatus(t, epoch); err != nil || got.Phase != "" {
		t.Errorf("another epoch's object: status %+v, %v; want none", got, err)
	}
}

// Each write of status.node is recorded once it succeeds.
func TestEpochStatusEvent(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.serving(t, &alive)
	name := tn.recorded(t, epoch)
	count := func() int { return strings.Count(tn.log.String(), `"kind":"epoch-status"`) }
	tn.res.onGet = func() {
		tn.res.onGet = nil
		tn.setPhase(name, "")
	}
	if _, err := tn.syncedStatus(t, epoch); !apierrors.IsConflict(err) || count() != 0 {
		t.Fatalf("%v, %d epoch-status events; want a conflict, none", err, count())
	}
	if got, err := tn.syncedStatus(t, epoch); err != nil || got.Phase != "Serving" || count() != 1 {
		t.Fatalf("status %+v, %v, %d epoch-status events; want Serving, one", got, err, count())
	}
	if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r := tn.readyToRegister(t.Context(), os.Getpid(), epoch); r.Result != authority.OK {
		t.Fatalf("ReadyToRegister: %+v", r)
	}
	for range 2 {
		if got, err := tn.syncedStatus(t, epoch); err != nil || got.Phase != "Registrable" {
			t.Fatalf("status %+v, %v; want Registrable", got, err)
		}
	}
	want := `"kind":"epoch-status","data":{"epoch":"` + epoch.String() + `","from":"Serving","relayEpoch":"` + name + `","to":"Registrable"}`
	if !strings.Contains(tn.log.String(), want) || count() != 2 {
		t.Errorf("%d epoch-status events, want two, the last %s", count(), want)
	}
}

// A write that took effect but returned an error is recorded once, when the
// next round reads it, also when the phase moved on since. It is forgotten
// once the block has a new claim.
func TestEpochStatusEventLate(t *testing.T) {
	for _, name := range []string{"same phase", "next phase", "new claim"} {
		tn := newTestNode(t)
		alive := true
		epoch := tn.serving(t, &alive)
		if err := tn.Reconcile.SyncTightenings(t.Context()); err != nil {
			t.Fatal(err)
		}
		re := tn.recorded(t, epoch)
		tn.res.late = true
		if got, err := tn.syncedStatus(t, epoch); !errors.Is(err, context.DeadlineExceeded) || got.Phase != "Serving" {
			t.Fatalf("%s: status %+v, %v; want Serving and the write's error", name, got, err)
		}
		want := []string{`{"epoch":"` + epoch.String() + `","from":"","relayEpoch":"` + re + `","to":"Serving"}`}
		switch name {
		case "next phase":
			if r := tn.readyToRegister(t.Context(), os.Getpid(), epoch); r.Result != authority.OK {
				t.Fatalf("%s: ReadyToRegister: %+v", name, r)
			}
			want = append(want, `{"epoch":"`+epoch.String()+`","from":"Serving","relayEpoch":"`+re+`","to":"Registrable"}`)
		case "new claim":
			tn.addEpoch(t, "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d")
			want = nil
		}
		for range 2 {
			if _, err := tn.syncedStatus(t, epoch); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		var got []string
		for l := range strings.Lines(tn.log.String()) {
			if _, data, ok := strings.Cut(l, `"kind":"epoch-status","data":`); ok {
				got = append(got, strings.TrimSuffix(data, "}\n"))
			}
		}
		if !slices.Equal(got, want) || len(tn.lateStatus) != 0 {
			t.Errorf("%s: epoch-status events %q, %d writes kept; want %q, none", name, got, len(tn.lateStatus), want)
		}
	}
}
