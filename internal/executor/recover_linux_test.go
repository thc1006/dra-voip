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
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// lostCandidate returns applier's executor after set 7 became a candidate
// and admitted calls, with the record then lost at term 3.
func lostCandidate(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
	t.Helper()
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	ctl.tables["admb"]["7"], ctl.tables["adme"]["7"] = "5", "4"
	lose(t, e)
	if err := e.Apply(t.Context(), 7); !errors.Is(err, ErrRecordLost) {
		t.Fatalf("Apply: %v, want ErrRecordLost", err)
	}
	return e, ctl, api
}

func TestRecoverRecordLost(t *testing.T) {
	e, ctl, api := lostCandidate(t)
	api.term.Spec.Recovery = v1alpha1.Recovery{UID: string(api.term.UID), Term: 3, Nonce: "n-1"}
	if err := e.Recover(t.Context()); err == nil {
		t.Error("Recover at the request's term 3")
	}
	// voip-controller raises the term for the request.
	api.term.Spec.Term = 4
	ctl.calls = nil
	if err := e.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{"pv.shvSet auth_ready int 0", "htable.sets cand sets", "htable.flush cand"}
	if w := ctl.writes(); !slices.Equal(w, want) || len(ctl.tables["cand"]) != 0 || ctl.shv["auth_ready"] != 0 {
		t.Errorf("writes %q, cand %q, auth_ready %d; want %q, no candidate, closed", w, ctl.tables["cand"], ctl.shv["auth_ready"], want)
	}
	if r, err := e.Load(); err != nil || r.Term != 4 || r.Incarnation != "tok-1" || !r.Closed || len(r.Sets) != 0 {
		t.Errorf("record %+v, %v; want term 4 of tok-1, closed, no sets", r, err)
	}

	// The new leader writes set 7 again; it is applied and opened, and the
	// counters stay.
	api.set.Spec.Term, api.set.Spec.Revision = 4, 5
	if err := e.Reopen(t.Context()); err == nil || ctl.shv["auth_ready"] != 0 {
		t.Errorf("Reopen before the fence: %v, auth_ready %d; want it closed", err, ctl.shv["auth_ready"])
	}
	if err := errors.Join(e.Fence(t.Context()), e.Reopen(t.Context())); err != nil {
		t.Fatal(err)
	}
	if ctl.shv["auth_ready"] != 1 || ctl.tables["cand"]["sets"] != "7" || ctl.tables["admb"]["7"] != "5" || ctl.tables["adme"]["7"] != "4" {
		t.Errorf("auth_ready %d, tables %q; want open with set 7 and counters 5 and 4", ctl.shv["auth_ready"], ctl.tables)
	}
	if api.term.Status.Admission != "Open" || api.term.Status.FenceAck.Term != 4 || api.set.Status.Term != 4 {
		t.Errorf("ControlTerm status %+v, SetAuthority status %+v; want Open at term 4", api.term.Status, api.set.Status)
	}
}

// A record lost again after a recovery opened Kamailio is said again.
func TestRecoverThenLostAgain(t *testing.T) {
	e, _, api := lostCandidate(t)
	api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: string(api.term.UID), Term: 3, Nonce: "n-1"}
	api.set.Spec.Term, api.set.Spec.Revision = 4, 5
	if err := errors.Join(e.Recover(t.Context()), e.Fence(t.Context()), e.Reopen(t.Context())); err != nil {
		t.Fatal(err)
	}
	lose(t, e)
	if err := e.Apply(t.Context(), 7); !errors.Is(err, ErrRecordLost) {
		t.Fatalf("Apply: %v, want ErrRecordLost", err)
	}
	if st := api.term.Status; st.Admission != "Closed" || !slices.Equal(api.warnings, []string{"RecordLost", "RecordLost"}) {
		t.Errorf("ControlTerm status %+v, warnings %q; want Closed and a second RecordLost", st, api.warnings)
	}
}

// A request is accepted when voip-controller raised the term before the
// executor first read it, also by an executor restarted meanwhile.
func TestRecoverLater(t *testing.T) {
	for _, restart := range []bool{false, true} {
		e, ctl, api := lostCandidate(t)
		api.term.Spec.Recovery = v1alpha1.Recovery{UID: string(api.term.UID), Term: 3, Nonce: "n-1"}
		api.term.Spec.Term = 4
		if restart {
			e = reopen(t, e, ctl)
		}
		if err := e.Recover(t.Context()); err != nil {
			t.Errorf("executor restarted %t: %v", restart, err)
		}
		if r, err := e.Load(); err != nil || r.Term != 4 || !r.Closed {
			t.Errorf("executor restarted %t: record %+v, %v; want term 4, closed", restart, r, err)
		}
	}
}

// Another ControlTerm may hold a request that names the record's one.
// Only a request that names it ends the state, and then neither the term
// the state began at nor the committed one counts.
func TestRecoverOtherControlTerm(t *testing.T) {
	behind := func(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
		e, ctl, api := applier(t)
		api.term = controlTerm("uid-2", 3)
		_ = e.reconcile(t.Context())
		return e, ctl, api
	}
	for _, c := range []struct {
		name      string
		state     func(*testing.T) (*Executor, *fakeCtl, *fakeAPI)
		term, old int64
		restart   bool
	}{
		{"record lost", lostCandidate, 1, 1, false},
		{"record lost, old request below the term", lostCandidate, 3, 1, false},
		{"record lost, old request at the term", lostCandidate, 3, 3, true},
		{"behind", behind, 1, 1, true},
		{"behind, old request below the term", behind, 3, 1, false},
		{"behind, old request at the term", behind, 3, 3, true},
	} {
		e, ctl, api := c.state(t)
		api.term = controlTerm("uid-3", c.term)
		api.term.Spec.Recovery = v1alpha1.Recovery{UID: "uid-1", Term: c.old, Nonce: "n-0"}
		if c.restart {
			e = reopen(t, e, ctl)
		}
		step := func(term int64, open bool) {
			t.Helper()
			api.term.Spec.Term, api.set.Spec.Term = term, term
			api.set.Spec.Revision++
			_ = e.reconcile(t.Context())
			if (ctl.shv["auth_ready"] == 1) != open {
				t.Errorf("%s, term %d: auth_ready %d; want it open: %t", c.name, term, ctl.shv["auth_ready"], open)
			}
		}
		step(c.term, false)
		// A new leader raises the term, with the old request there.
		step(c.term+1, false)
		api.term.Spec.Recovery = v1alpha1.Recovery{UID: "uid-3", Term: c.term + 1, Nonce: "n-1"}
		step(c.term+1, false)
		api.term.Spec.Term = c.term + 2
		if err := e.Recover(t.Context()); err != nil {
			t.Errorf("%s: Recover: %v", c.name, err)
		}
		if r, err := e.Load(); err != nil || r.TermUID != "uid-3" {
			t.Errorf("%s, recovered: record %+v, %v; want uid-3", c.name, r, err)
		}
		step(c.term+2, true)
		if r, err := e.Load(); err != nil || r.Term != c.term+2 || r.TermUID != "uid-3" || r.TermBehind || r.Closed {
			t.Errorf("%s: record %+v, %v; want term %d of uid-3", c.name, r, err, c.term+2)
		}
	}
}

// TestRecoverNonce asks for a recovery with the nonce that the ControlTerm
// had when the state began, and then with another. Only the second ends it.
func TestRecoverNonce(t *testing.T) {
	for _, c := range []struct {
		name    string
		term    int64       // when the state begins
		mode    os.FileMode // of the record's directory
		restart bool
	}{
		{"record lost", 3, 0o700, false},
		{"record lost, executor restarted", 3, 0o700, true},
		{"record lost, not saved", 3, 0o500, false},
		{"behind", 2, 0o700, false},
		{"behind, executor restarted", 2, 0o700, true},
		{"behind, not saved", 2, 0o500, false},
	} {
		for nonce, open := range map[string]bool{"n-0": false, "n-1": true} {
			e, ctl, api := applier(t)
			if c.term == 3 {
				lose(t, e)
			}
			if err := os.Chmod(e.dir, c.mode); err != nil {
				t.Fatal(err)
			}
			api.term.Spec.Term = c.term
			api.term.Spec.Recovery = v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-0"}
			_ = e.reconcile(t.Context())
			api.term.Spec.Recovery.Nonce = nonce
			_ = e.reconcile(t.Context())
			if err := os.Chmod(e.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if c.restart {
				e = reopen(t, e, ctl)
			}
			_ = e.reconcile(t.Context())
			api.term.Spec.Term, api.set.Spec.Term, api.set.Spec.Revision = 4, 4, 5
			_ = e.reconcile(t.Context())
			if (ctl.shv["auth_ready"] == 1) != open {
				t.Errorf("%s, request %s: auth_ready %d; want it open: %t", c.name, nonce, ctl.shv["auth_ready"], open)
			}
		}
	}
}

// TestRecoverNonceLostAgain loses the record twice. The nonce kept is the
// one of the second loss.
func TestRecoverNonceLostAgain(t *testing.T) {
	e, ctl, api := applier(t)
	lose(t, e)
	if err := os.Chmod(e.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	_ = e.reconcile(t.Context())
	if err := os.Chmod(e.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	restart(ctl)
	_ = e.reconcile(t.Context())
	step := func(term int64) {
		api.term.Spec.Term, api.set.Spec.Term = term, term
		api.set.Spec.Revision++
		for range 2 {
			_ = e.reconcile(t.Context())
		}
	}
	step(4)
	if ctl.shv["auth_ready"] != 1 {
		t.Fatalf("Kamailio restarted: auth_ready %d, want 1", ctl.shv["auth_ready"])
	}
	api.term.Spec.Recovery = v1alpha1.Recovery{UID: "uid-1", Term: 4, Nonce: "n-1"}
	lose(t, e)
	_ = e.reconcile(t.Context())
	step(5)
	if ctl.shv["auth_ready"] != 0 {
		t.Errorf("recovery with the nonce of the second loss: auth_ready %d, want 0", ctl.shv["auth_ready"])
	}
}

func TestRecoverRefused(t *testing.T) {
	behind := func(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
		e, ctl, api := applier(t)
		api.term.Spec.Term = 2
		if err := e.Fence(t.Context()); err == nil {
			t.Fatal("Fence at term 2 below the committed 3")
		}
		return e, ctl, api
	}
	for _, c := range []struct {
		name  string
		state func(*testing.T) (*Executor, *fakeCtl, *fakeAPI)
		term  int64
		req   v1alpha1.Recovery
	}{
		{"no request", lostCandidate, 5, v1alpha1.Recovery{}},
		{"stale request", lostCandidate, 3, v1alpha1.Recovery{UID: "uid-1", Term: 2, Nonce: "n-0"}},
		{"term not above the request's", lostCandidate, 3, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}},
		{"request for another ControlTerm", lostCandidate, 4, v1alpha1.Recovery{UID: "uid-0", Term: 3, Nonce: "n-1"}},
		{"request without a UID", lostCandidate, 4, v1alpha1.Recovery{Term: 3, Nonce: "n-1"}},
		{"behind, stale request", behind, 4, v1alpha1.Recovery{UID: "uid-1", Term: 1, Nonce: "n-0"}},
		{"behind, term not above the committed", behind, 3, v1alpha1.Recovery{UID: "uid-1", Term: 2, Nonce: "n-1"}},
	} {
		e, ctl, api := c.state(t)
		// The state began at the ControlTerm's term 3 or 2.
		if err := e.Recover(t.Context()); err != nil && c.req.Nonce == "" {
			t.Fatal(err)
		}
		api.term.Spec.Term, api.term.Spec.Recovery = c.term, c.req
		ctl.calls = nil
		err := e.Recover(t.Context())
		w := ctl.writes()
		if (err == nil) != (c.req.Nonce == "") || slices.ContainsFunc(w, func(c string) bool { return c != "pv.shvSet auth_ready int 0" }) {
			t.Errorf("%s: Recover %v, writes %q; want it refused, Kamailio only closed", c.name, err, w)
		}
		if r, _ := e.Load(); r.Closed || e.lost == nil && !r.TermBehind {
			t.Errorf("%s: record %+v, lost %v; want the state kept", c.name, r, e.lost)
		}
	}
}

// The record stays lost until the candidates read back cleared and the new
// record is saved.
func TestRecoverNotDone(t *testing.T) {
	for name, fail := range map[string]func(*Executor, *fakeCtl){
		"list kept":  func(_ *Executor, c *fakeCtl) { c.lose = true },
		"flush lost": func(_ *Executor, c *fakeCtl) { c.reply["htable.flush"] = nil },
		"record not saved": func(e *Executor, _ *fakeCtl) {
			_ = os.Chmod(e.dir, 0o500)
			t.Cleanup(func() { _ = os.Chmod(e.dir, 0o700) })
		},
	} {
		e, ctl, api := lostCandidate(t)
		api.term.Spec.Recovery = v1alpha1.Recovery{UID: string(api.term.UID), Term: 3, Nonce: "n-1"}
		_ = e.Recover(t.Context())
		api.term.Spec.Term = 4
		fail(e, ctl)
		if err := e.Recover(t.Context()); err == nil {
			t.Errorf("%s: Recover gave no error", name)
		}
		if r, err := e.Load(); err != nil || !r.Lost || !errors.Is(e.Apply(t.Context(), 7), ErrRecordLost) {
			t.Errorf("%s: record %+v, %v; want it still lost", name, r, err)
		}
	}
}

// A crash after the new record goes on from it, with Kamailio closed until
// every set is applied again.
func TestRecoverAfterCrash(t *testing.T) {
	e, ctl, api := applier(t)
	api.term.Spec.Term = 2
	_ = e.Fence(t.Context())
	api.term.Spec.Recovery = v1alpha1.Recovery{UID: string(api.term.UID), Term: 2, Nonce: "n-1"}
	api.term.Spec.Term = 4
	if err := e.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	e = reopen(t, e, ctl)
	api.set.Spec.Term, api.set.Spec.Revision = 4, 5
	if err := e.Reopen(t.Context()); err == nil || ctl.shv["auth_ready"] != 0 {
		t.Errorf("Reopen before the fence: %v, auth_ready %d; want it closed", err, ctl.shv["auth_ready"])
	}
	if err := errors.Join(e.Fence(t.Context()), e.Reopen(t.Context())); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Load(); err != nil || r.Term != 4 || r.Closed || r.TermBehind || ctl.shv["auth_ready"] != 1 || api.term.Status.CommittedTerm != 0 {
		t.Errorf("record %+v, %v, auth_ready %d, ControlTerm status %+v; want term 4 open, no committed term shown",
			r, err, ctl.shv["auth_ready"], api.term.Status)
	}
}

// unlistedSets has each available set of the record without a SetAuthority,
// and no other.
func TestUnlistedSetsEach(t *testing.T) {
	e, _, api := applier(t)
	api.sets["set-8"] = set8("udp:10.0.0.2:2223")
	r := Record{Sets: map[int32]Applied{5: {Content: `{"setID":5,"member":"udp:10.0.0.5:2223"}`}}}
	for _, id := range []int32{7, 8, 9, 10} {
		r.Sets[id] = Applied{Content: fmt.Sprintf(`{"setID":%d,"member":"udp:10.0.1.%d:2223","available":true}`, id, id)}
	}
	got, err := e.unlistedSets(t.Context(), r)
	if want := []int32{9, 10}; err != nil || !slices.Equal(slices.Sorted(maps.Keys(got)), want) {
		t.Errorf("sets %v, %v; want %v", got, err, want)
	}
}
