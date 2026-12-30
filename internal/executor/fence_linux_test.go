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

package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// ackTerms counts the fenceAck updates of the ControlTerm and checks that
// the record holds each acknowledged term before its update.
type ackTerms struct {
	fakeTerms
	t    *testing.T
	e    *Executor
	acks int
}

func (a *ackTerms) UpdateStatus(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	if ct.Status.FenceAck == a.term.Status.FenceAck {
		return a.fakeTerms.UpdateStatus(ctx, ct)
	}
	a.acks++
	// Fence holds the lock.
	if r, err := a.e.load(); err != nil || r.Term != ct.Status.FenceAck.Term {
		a.t.Errorf("record %+v, %v at the fenceAck of term %d", r, err, ct.Status.FenceAck.Term)
	}
	return a.fakeTerms.UpdateStatus(ctx, ct)
}

// reopen closes e and opens an executor on its directory, as after a crash.
func reopen(t *testing.T, e *Executor, ctl *fakeCtl) *Executor {
	t.Helper()
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	n, err := Open(e.dir, ctl, e.db, e.kube)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close() })
	n.ping = e.ping
	if a, ok := n.kube.ControlTerms.(*ackTerms); ok {
		a.e = n
	}
	return n
}

// fencer returns applier's executor, with its ControlTerm's status
// updates counted and checked by the returned ackTerms.
func fencer(t *testing.T) (*Executor, *fakeCtl, *fakeAPI, *ackTerms) {
	e, ctl, api := applier(t)
	acks := &ackTerms{fakeTerms: fakeTerms{api}, t: t, e: e}
	e.kube.ControlTerms = acks
	return e, ctl, api, acks
}

func TestFence(t *testing.T) {
	e, ctl, api, acks := fencer(t)
	api.term.Spec.Term = 4
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := api.term.Status.FenceAck; a.Term != 4 || a.Incarnation != "tok-1" || a.Time == "" || acks.acks != 1 {
		t.Errorf("fenceAck %+v after %d updates, want term 4 and tok-1 once", a, acks.acks)
	}
	// The older leader's set is refused, the new leader's applied.
	if err := e.Apply(t.Context(), 7); err == nil || len(ctl.writes()) != 0 {
		t.Errorf("Apply of term 3 after the fence: %v, writes %q; want a refusal", err, ctl.writes())
	}
	api.set.Spec.Term = 4
	if err := e.Apply(t.Context(), 7); err != nil || api.set.Status.Term != 4 {
		t.Errorf("Apply of term 4: %v, status %+v", err, api.set.Status)
	}
	// The same term is not acknowledged again, nor the record written.
	saved, err := os.Stat(filepath.Join(e.dir, recordFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Fence(t.Context()); err != nil || acks.acks != 1 {
		t.Errorf("Fence again: %v after %d updates, want none more", err, acks.acks)
	}
	if fi, err := os.Stat(filepath.Join(e.dir, recordFile)); err != nil || !os.SameFile(saved, fi) {
		t.Errorf("Fence again wrote the record: %v", err)
	}
}

func TestFenceOlderTerm(t *testing.T) {
	e, ctl, api, acks := fencer(t)
	api.term.Status.FenceAck = v1alpha1.FenceAck{Term: 2, Incarnation: "tok-1", Time: "2026-12-12T00:00:00Z"}
	// After a restore of the API to term 2, a new leader raises it to 3
	// again: Kamailio stays closed, also for an executor restarted then.
	for i, term := range []int64{2, 3, 3} {
		if i == 2 {
			e = reopen(t, e, ctl)
			ctl.shv["auth_ready"] = 1
		}
		api.term.Spec.Term = term
		if err := e.Fence(t.Context()); err == nil {
			t.Errorf("term %d: Fence accepted it", term)
		}
		if err := e.Apply(t.Context(), 7); err == nil {
			t.Errorf("term %d: Apply accepted it", term)
		}
		r, err := e.Load()
		st := api.term.Status
		if err != nil || r.Term != 3 || !r.TermBehind || r.BehindTerm != 2 || ctl.shv["auth_ready"] != 0 || st.Admission != "Closed" || st.CommittedTerm != 3 {
			t.Errorf("term %d: record %+v, %v, auth_ready %d, ControlTerm status %+v; want term 3 behind at 2, 0, Closed, committed 3",
				term, r, err, ctl.shv["auth_ready"], st)
		}
	}
	if w := ctl.writes(); slices.ContainsFunc(w, func(c string) bool { return c != "pv.shvSet auth_ready int 0" }) ||
		acks.acks != 0 || api.set.Status != (v1alpha1.SetAuthorityStatus{}) {
		t.Errorf("writes %q, %d fenceAcks, SetAuthority status %+v; want only auth_ready 0", w, acks.acks, api.set.Status)
	}
	if len(api.messages) != 2 || !strings.Contains(api.messages[0], "committed 3; it is 2 now") || !slices.Equal(api.warnings, []string{"TermBehind", "TermBehind"}) {
		t.Errorf("warnings %q %q; want TermBehind naming terms 3 and 2, once for each executor", api.warnings, api.messages)
	}
}

// controlTerm is the ControlTerm of uid at term, without a status.
func controlTerm(uid types.UID, term int64) v1alpha1.ControlTerm {
	return v1alpha1.ControlTerm{ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0", UID: uid}, Spec: v1alpha1.ControlTermSpec{Term: term}}
}

// Another ControlTerm keeps Kamailio closed unless its term is higher than
// the committed one, also for an executor restarted then.
func TestFenceOtherControlTerm(t *testing.T) {
	for _, c := range []struct {
		name    string
		terms   []v1alpha1.ControlTerm // as the executor reads them
		restart bool
		closed  bool
	}{
		{"not higher", []v1alpha1.ControlTerm{controlTerm("uid-2", 3)}, false, true},
		{"not higher, restarted", []v1alpha1.ControlTerm{controlTerm("uid-2", 3)}, true, true},
		{"lower, then higher", []v1alpha1.ControlTerm{controlTerm("uid-2", 0), controlTerm("uid-2", 9)}, true, true},
		{"higher", []v1alpha1.ControlTerm{controlTerm("uid-2", 4)}, true, false},
		{"higher, then not", []v1alpha1.ControlTerm{controlTerm("uid-2", 4), controlTerm("uid-3", 4)}, true, true},
		{"higher, then lower", []v1alpha1.ControlTerm{controlTerm("uid-2", 4), controlTerm("uid-3", 3)}, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api, _ := fencer(t)
			if err := errors.Join(e.Fence(t.Context()), e.Apply(t.Context(), 7)); err != nil {
				t.Fatal(err)
			}
			for _, ct := range c.terms {
				api.term = ct
				if c.restart {
					e = reopen(t, e, ctl)
				}
				_ = e.reconcile(t.Context())
			}
			api.set.Spec.Revision, api.set.Spec.Candidate = 20, true
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			last, st := c.terms[len(c.terms)-1], api.term.Status
			if strings.HasPrefix(ctl.tables["cand"]["7"], "20:") {
				t.Errorf("cand %q; want term 3's revision 20 not applied", ctl.tables["cand"])
			}
			if c.closed && (ctl.shv["auth_ready"] != 0 || st.FenceAck.Term != 0 || !strings.HasPrefix(st.AdmissionReason, "the ControlTerm is not the one of the committed term")) {
				t.Errorf("auth_ready %d, ControlTerm status %+v; want closed with no fenceAck", ctl.shv["auth_ready"], st)
			}
			if r, err := e.Load(); err != nil || r.TermBehind != c.closed || !c.closed && (r.TermUID != last.UID || st.FenceAck.Term != last.Spec.Term) {
				t.Errorf("record %+v, %v, ControlTerm status %+v; want closed %t", r, err, st, c.closed)
			}
		})
	}
}

// A record without a UID takes the UID of a ControlTerm whose term is not
// lower, with and without the fenceAck.
func TestFenceNoUID(t *testing.T) {
	for _, c := range []struct {
		term, ack int64
		restarted bool // Kamailio
	}{{3, 3, false}, {3, 2, false}, {3, 2, true}, {4, 3, false}, {2, 0, false}} {
		e, ctl, api, _ := fencer(t)
		store(t, e, Record{Term: 3, Incarnation: "tok-1"})
		api.term.Spec.Term, api.term.Status.FenceAck = c.term, v1alpha1.FenceAck{Term: c.ack, Incarnation: "tok-1"}
		if c.restarted {
			ctl.tables["tok"], ctl.shv["auth_ready"] = map[string]string{}, 0
		}
		for range 3 {
			_ = e.reconcile(t.Context())
		}
		r, err := e.Load()
		if ok := c.term >= 3; err != nil || r.TermBehind == ok || (r.TermUID == "uid-1") != ok || ok && api.term.Status.FenceAck.Term != c.term {
			t.Errorf("%+v: record %+v, %v, ControlTerm status %+v; want it accepted: %t", c, r, err, api.term.Status, ok)
		}
	}
}

func TestFenceOlderTermUnconfirmed(t *testing.T) {
	e, ctl, api, _ := fencer(t)
	api.term.Spec.Term = 2
	ctl.lose = true
	_ = e.Fence(t.Context())
	if api.term.Status.Admission != "ClosedUnconfirmed" || !slices.Equal(api.warnings, []string{"TermBehind"}) {
		t.Errorf("ControlTerm status %+v, warnings %q; want ClosedUnconfirmed and one TermBehind", api.term.Status, api.warnings)
	}
}

// A ControlTerm behind the committed term closes Kamailio, and its status
// says so once it can be written.
func TestFenceBehindNotWritten(t *testing.T) {
	for _, ct := range []v1alpha1.ControlTerm{controlTerm("uid-1", 2), controlTerm("uid-2", 3)} {
		for _, unsaved := range []bool{false, true} {
			e, ctl, api := applier(t)
			if err := e.reconcile(t.Context()); err != nil || ctl.shv["auth_ready"] != 1 {
				t.Fatalf("reconcile: %v, auth_ready %d; want it open", err, ctl.shv["auth_ready"])
			}
			api.term = ct
			fail := 100
			e.kube.ControlTerms = failedStatus{fakeTerms{api}, &fail, errDenied}
			if unsaved {
				if err := os.Chmod(e.dir, 0o500); err != nil {
					t.Fatal(err)
				}
			}
			for range 3 {
				_ = e.reconcile(t.Context())
				if ctl.shv["auth_ready"] != 0 {
					t.Errorf("term %d of %s, unsaved %t: auth_ready 1, want 0", ct.Spec.Term, ct.UID, unsaved)
				}
			}
			if err := os.Chmod(e.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			e.kube.ControlTerms = fakeTerms{api}
			_ = e.reconcile(t.Context())
			if st := api.term.Status; st.CommittedTerm != 3 || st.Admission != "Closed" || ctl.shv["auth_ready"] != 0 {
				t.Errorf("term %d of %s, unsaved %t: auth_ready %d, status %+v; want 0, Closed, committed 3", ct.Spec.Term, ct.UID, unsaved, ctl.shv["auth_ready"], st)
			}
		}
	}
}

// TestFenceBehindUnsaved checks that a term above the committed one again
// does not open Kamailio, and that a recovery does.
func TestFenceBehindUnsaved(t *testing.T) {
	for _, recovered := range []v1alpha1.ControlTerm{controlTerm("uid-1", 5), controlTerm("uid-2", 3)} {
		e, ctl, api := applier(t)
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(e.dir, 0o500); err != nil {
			t.Fatal(err)
		}
		for _, term := range []int64{2, 1, 4} {
			api.term.Spec.Term = term
			if err := e.reconcile(t.Context()); !errors.Is(err, os.ErrPermission) {
				t.Errorf("term %d: %v, want the error of the write", term, err)
			}
		}
		if err := os.Chmod(e.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = e.reconcile(t.Context())
		if r, err := e.Load(); err != nil || !r.TermBehind || r.BehindTerm != 2 || r.Term != 3 || ctl.shv["auth_ready"] != 0 {
			t.Fatalf("record %+v, %v, auth_ready %d; want it behind the committed 3 since term 2, and 0", r, err, ctl.shv["auth_ready"])
		}
		api.term = recovered
		api.term.Spec.Recovery = v1alpha1.Recovery{UID: string(recovered.UID), Term: recovered.Spec.Term - 1, Nonce: "n-1"}
		for range 2 {
			_ = e.reconcile(t.Context())
		}
		if err := e.reconcile(t.Context()); err != nil || ctl.shv["auth_ready"] != 1 || api.term.Status.Admission != "Open" {
			t.Errorf("recovered at term %d of %s: %v, auth_ready %d, status %+v; want 1, Open",
				recovered.Spec.Term, recovered.UID, err, ctl.shv["auth_ready"], api.term.Status)
		}
	}
}

// TestFenceBehindRestart checks the admission after a restart of the
// executor, and then of Kamailio.
func TestFenceBehindRestart(t *testing.T) {
	e, ctl, api := applier(t)
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(e.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	api.term.Spec.Term = 2
	_ = e.reconcile(t.Context())
	if err := os.Chmod(e.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	e = reopen(t, e, ctl)
	for _, term := range []int64{3, 4, 4} {
		api.term.Spec.Term = term
		_ = e.reconcile(t.Context())
		if st := api.term.Status; ctl.shv["auth_ready"] != 0 || st.Admission != "Closed" || !strings.HasSuffix(st.AdmissionReason, "restart Kamailio's container") {
			t.Errorf("term %d: auth_ready %d, status %+v; want 0, Closed, with what to do", term, ctl.shv["auth_ready"], st)
		}
	}
	restart(ctl)
	for range 3 {
		_ = e.reconcile(t.Context())
	}
	if ctl.shv["auth_ready"] != 1 || api.term.Status.Admission != "Open" {
		t.Errorf("Kamailio restarted: auth_ready %d, status %+v; want 1, Open", ctl.shv["auth_ready"], api.term.Status)
	}
}

// TestFenceBehindLost loses the record while the ControlTerm is behind, and
// checks that a restart of Kamailio or a recovery, with a higher term, opens
// Kamailio.
func TestFenceBehindLost(t *testing.T) {
	for _, c := range []struct{ unsaved, restarted bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		e, ctl, api := applier(t)
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		if c.unsaved {
			if err := os.Chmod(e.dir, 0o500); err != nil {
				t.Fatal(err)
			}
		}
		api.term.Spec.Term = 2
		_ = e.reconcile(t.Context())
		if err := os.Chmod(e.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		lose(t, e)
		if c.restarted {
			restart(ctl)
		} else {
			api.term.Spec.Recovery = v1alpha1.Recovery{UID: string(api.term.UID), Term: 2, Nonce: "n-1"}
		}
		_ = e.reconcile(t.Context())
		api.term.Spec.Term = 3
		for range 3 {
			_ = e.reconcile(t.Context())
		}
		if err := e.reconcile(t.Context()); err != nil || ctl.shv["auth_ready"] != 1 || api.term.Status.Admission != "Open" {
			t.Errorf("%+v: %v, auth_ready %d, status %+v; want 1, Open", c, err, ctl.shv["auth_ready"], api.term.Status)
		}
	}
}

func TestFenceRecordLost(t *testing.T) {
	e, _, api := applier(t)
	lose(t, e)
	api.term.Spec.Term = 4
	if err := e.Fence(t.Context()); !errors.Is(err, ErrRecordLost) {
		t.Errorf("Fence: %v, want ErrRecordLost", err)
	}
	if r, err := e.Load(); err != nil || r.Term != 0 || api.term.Status.FenceAck.Term != 0 || api.term.Status.Admission != "Closed" {
		t.Errorf("record %+v, %v, ControlTerm status %+v; want no term, no fenceAck, Closed", r, err, api.term.Status)
	}
}

func TestFenceAckAfterCrash(t *testing.T) {
	e, ctl, api, acks := fencer(t)
	api.term.Spec.Term = 4
	// The crash comes after the record and before the fenceAck.
	api.term.Status.FenceAck = v1alpha1.FenceAck{Term: 3, Incarnation: "tok-1", Time: "2026-12-12T00:00:00Z"}
	r, _ := e.Load()
	r.Term = 4
	store(t, e, r)
	e = reopen(t, e, ctl)
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := api.term.Status.FenceAck; a.Term != 4 || a.Incarnation != "tok-1" || acks.acks != 1 {
		t.Errorf("fenceAck %+v after %d updates, want term 4 once", a, acks.acks)
	}
}

// A ControlTerm at the committed term without the fenceAck written for it gets
// none, and keeps Kamailio closed until a recovery.
func TestFenceTermAgain(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(*testing.T, *Executor, *fakeCtl) *Executor
	}{
		{"running", func(_ *testing.T, e *Executor, _ *fakeCtl) *Executor { return e }},
		{"executor restarted", reopen},
		{"Kamailio restarted", func(_ *testing.T, e *Executor, ctl *fakeCtl) *Executor {
			restart(ctl)
			return e
		}},
		{"record of an older executor", func(t *testing.T, e *Executor, _ *fakeCtl) *Executor {
			r, err := e.Load()
			r.Acked = false
			store(t, e, r)
			if err := errors.Join(err, e.reconcile(t.Context())); err != nil {
				t.Fatal(err)
			}
			return e
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api, acks := fencer(t)
			before := api.term
			before.Status.FenceAck = v1alpha1.FenceAck{Term: 2, Incarnation: "tok-1"}
			if err := e.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			e = c.setup(t, e, ctl)
			api.term, acks.acks = before, 0
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			st := api.term.Status
			if r, err := e.Load(); err != nil || !r.TermBehind || acks.acks != 0 || ctl.shv["auth_ready"] != 0 || st.Admission != "Closed" || st.CommittedTerm != 3 {
				t.Errorf("record %+v, %v, %d fenceAcks, auth_ready %d, status %+v; want it behind, none, 0, Closed, committed 3", r, err, acks.acks, ctl.shv["auth_ready"], st)
			}
			api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: string(api.term.UID), Term: 3, Nonce: "n-1"}
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			if st := api.term.Status; st.FenceAck.Term != 4 || ctl.shv["auth_ready"] != 1 || st.Admission != "Open" {
				t.Errorf("recovered at term 4: auth_ready %d, status %+v; want 1, Open", ctl.shv["auth_ready"], st)
			}
		})
	}
}

// A fenceAck that could not be written is written later, also when the one of
// the term before was.
func TestFenceAckNotWritten(t *testing.T) {
	e, ctl, api := applier(t)
	fail := 0
	e.kube.ControlTerms = failedStatus{fakeTerms{api}, &fail, errDenied}
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	api.term.Spec.Term, fail = 4, 1
	if err := e.Fence(t.Context()); !errors.Is(err, errDenied) {
		t.Errorf("Fence: %v, want %v", err, errDenied)
	}
	err := e.Fence(t.Context())
	if r, rerr := e.Load(); err != nil || rerr != nil || !r.Acked || r.TermBehind || api.term.Status.FenceAck.Term != 4 || ctl.shv["auth_ready"] != 1 {
		t.Errorf("Fence again: %v, record %+v, %v, status %+v; want term 4 acknowledged and Kamailio open", err, r, rerr, api.term.Status)
	}
}

// The executor knows the fenceAck that it wrote while the record cannot be
// saved, and saves it once it can.
func TestFenceAckedNotSaved(t *testing.T) {
	for _, back := range []bool{false, true} {
		e, ctl, api, acks := fencer(t)
		before := api.term
		before.Status.FenceAck = v1alpha1.FenceAck{Term: 2, Incarnation: "tok-1"}
		if err := os.Chmod(e.dir, 0o500); err != nil {
			t.Fatal(err)
		}
		if err := e.Fence(t.Context()); !errors.Is(err, os.ErrPermission) || acks.acks != 1 {
			t.Errorf("Fence: %v, %d fenceAcks; want the error of the save and 1", err, acks.acks)
		}
		if back {
			api.term = before
			_ = e.Fence(t.Context())
		}
		if err := os.Chmod(e.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = e.Fence(t.Context())
		r, err := ReadRecord(e.dir)
		if err != nil || !r.Acked || r.TermBehind != back || acks.acks != 1 || (ctl.shv["auth_ready"] == 0) != back {
			t.Errorf("ControlTerm back %t: record %+v, %v, %d fenceAcks, auth_ready %d; want 1 fenceAck, behind %t", back, r, err, acks.acks, ctl.shv["auth_ready"], back)
		}
	}
}
