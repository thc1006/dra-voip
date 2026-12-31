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
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const (
	member7 = "udp:10.0.0.1:2223"
	first8  = "udp:10.0.0.8:2223"
	second8 = "udp:10.0.0.9:2223"
)

// set8 returns set-8 of member, as add-block creates it.
func set8(member string) *v1alpha1.SetAuthority {
	return &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-8"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 8, Member: member, Revision: 1}}
}

// The set ID of a deleted SetAuthority goes to another member, whose row
// is written only once the first one's is gone.
func TestDropRows(t *testing.T) {
	for _, gap := range []int{0, 1, 3} {
		e, ctl, api := applier(t)
		api.sets["set-8"] = set8(first8)
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctl.hook = func() {
			if len(ctl.db.rows) > 2 {
				t.Errorf("%d ticks after the delete: rows %+v, want one of set 8", gap, ctl.db.rows)
			}
		}
		delete(api.sets, "set-8")
		for range gap {
			_ = e.reconcile(t.Context())
		}
		api.sets["set-8"] = set8(second8)
		for range 2 {
			_ = e.reconcile(t.Context())
		}
		want := []Row{{SetID: 7, URL: member7}, {SetID: 8, URL: second8, Disabled: true}}
		if err := e.reconcile(t.Context()); err != nil || !slices.Equal(ctl.db.rows, want) || api.sets["set-8"].Status.ReadBack != "Matched" {
			t.Errorf("%d ticks after the delete: %v, rows %+v, status %+v; want %+v, Matched", gap, err, ctl.db.rows, api.sets["set-8"].Status, want)
		}
		if !slices.Equal(ctl.nodes, want) {
			t.Errorf("%d ticks after the delete: Kamailio %+v, want %+v", gap, ctl.nodes, want)
		}
	}
}

// A row goes only after two complete lists in a row without its
// SetAuthority, read while the record and the ControlTerm count.
func TestDropRowsKeeps(t *testing.T) {
	ticks := func(t *testing.T, e *Executor, n int) {
		for range n {
			_ = e.reconcile(t.Context())
		}
	}
	for name, do := range map[string]func(*testing.T, *Executor, *fakeCtl, *fakeAPI){
		"one list": func(t *testing.T, e *Executor, _ *fakeCtl, _ *fakeAPI) { ticks(t, e, 1) },
		"listed again": func(t *testing.T, e *Executor, _ *fakeCtl, api *fakeAPI) {
			for range 3 {
				ticks(t, e, 1)
				api.sets["set-8"] = set8(first8)
				ticks(t, e, 1)
				delete(api.sets, "set-8")
			}
		},
		"listed again while the database is down": func(t *testing.T, e *Executor, ctl *fakeCtl, api *fakeAPI) {
			ticks(t, e, 1)
			api.sets["set-8"], ctl.db.down = set8(first8), true
			ticks(t, e, 1)
			delete(api.sets, "set-8")
			ctl.db.down = false
			ticks(t, e, 1)
		},
		"more pages": func(t *testing.T, e *Executor, _ *fakeCtl, api *fakeAPI) {
			api.setsNext = "next"
			ticks(t, e, 3)
		},
		"no list": func(t *testing.T, e *Executor, _ *fakeCtl, api *fakeAPI) {
			ticks(t, e, 1)
			api.setsErr = &binrpc.Fault{Code: 500, Message: "test"}
			ticks(t, e, 3)
		},
		"ControlTerm behind": func(t *testing.T, e *Executor, _ *fakeCtl, api *fakeAPI) {
			api.term.Spec.Term = 2
			ticks(t, e, 3)
		},
		"ControlTerm behind before": func(t *testing.T, e *Executor, _ *fakeCtl, api *fakeAPI) {
			api.term.Spec.Term = 2
			ticks(t, e, 1)
			api.term.Spec.Term = 3
			ticks(t, e, 3)
		},
		"ControlTerm behind since the tick's first read": func(t *testing.T, e *Executor, ctl *fakeCtl, api *fakeAPI) {
			ticks(t, e, 1)
			r, err := e.Load()
			if err != nil {
				t.Fatal(err)
			}
			api.term.Spec.Term = 2
			_, _ = e.dropRows(t.Context(), r, e.unlisted, ctl.db.rows, nil, []v1alpha1.SetAuthority{*api.set})
		},
		"record lost": func(t *testing.T, e *Executor, _ *fakeCtl, _ *fakeAPI) {
			lose(t, e)
			ticks(t, e, 3)
		},
	} {
		e, ctl, api := applier(t)
		api.sets["set-8"] = set8(first8)
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		delete(api.sets, "set-8")
		do(t, e, ctl, api)
		if !slices.Contains(ctl.db.rows, Row{SetID: 8, URL: first8, Disabled: true}) {
			t.Errorf("%s: rows %+v, want set 8's kept", name, ctl.db.rows)
		}
	}
}

// A reload that failed after the row went is made up for.
func TestDropRowsReloadFails(t *testing.T) {
	e, ctl, _ := applier(t)
	extra := Row{SetID: 8, URL: first8}
	ctl.db.rows, ctl.nodes = append(ctl.db.rows, extra), append(ctl.nodes, extra)
	ctl.fail["rtpengine.reload"] = &binrpc.Fault{Code: 500, Message: "Too short reload interval - try later"}
	for range 2 {
		_ = e.reconcile(t.Context())
	}
	if len(ctl.db.rows) != 1 || len(ctl.nodes) != 2 {
		t.Fatalf("rows %+v, Kamailio %+v; want the row gone, the member still there", ctl.db.rows, ctl.nodes)
	}
	delete(ctl.fail, "rtpengine.reload")
	if err := e.reconcile(t.Context()); err != nil || len(ctl.nodes) != 1 {
		t.Errorf("reconcile: %v, Kamailio %+v; want set 7's member alone", err, ctl.nodes)
	}
}

// The member of an available set stays while no SetAuthority has its set,
// for the calls it carries, but takes no new one. It goes once another
// member has the set, which takes over nothing of it.
func TestDropRowsAvailable(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	if err := e.reconcile(t.Context()); err != nil || ctl.tables["cand"]["sets"] != "7" {
		t.Fatalf("reconcile: %v, cand %q; want set 7 a candidate", err, ctl.tables["cand"])
	}
	r, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	r.Ends = map[int32]End{7: {Status: v1alpha1.EndCallsStatus{Result: "InProgress"}}}
	e.mu.Lock()
	err = e.save(r)
	e.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	delete(api.sets, "set-7")
	for range 3 {
		if err := e.reconcile(t.Context()); len(ctl.nodes) != 1 || ctl.nodes[0].Disabled {
			t.Fatalf("reconcile: %v, Kamailio %+v; want set 7's member enabled", err, ctl.nodes)
		}
	}
	if got := ctl.tables["cand"]["sets"]; got != "" {
		t.Errorf("candidates %q without a SetAuthority, want none", got)
	}
	api.sets["set-7"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: second8, Revision: 1}}
	ctl.hook = func() {
		if slices.ContainsFunc(ctl.nodes, func(n Row) bool { return n.URL == member7 && !n.Disabled }) &&
			slices.ContainsFunc(ctl.nodes, func(n Row) bool { return n.URL == second8 }) {
			t.Errorf("Kamailio %+v, want one member of set 7", ctl.nodes)
		}
	}
	for range 3 {
		_ = e.reconcile(t.Context())
	}
	r, _ = e.Load()
	if _, ok := r.Ends[7]; ok {
		t.Errorf("record %+v, want no end of calls of set 7", r.Ends)
	}
	if _, ok := r.Sets[7]; ok || !slices.Equal(ctl.db.rows, []Row{{SetID: 7, URL: second8, Disabled: true}}) ||
		!slices.Equal(ctl.nodes, []Row{{SetID: 7, URL: second8, Disabled: true}}) || api.sets["set-7"].Status.ReadBack != "Matched" {
		t.Errorf("rows %+v, Kamailio %+v, record %+v, status %+v; want %s alone, disabled, acknowledged, not in the record",
			ctl.db.rows, ctl.nodes, r.Sets, api.sets["set-7"].Status, second8)
	}
}

// A candidate whose withdrawal fails keeps its member and its record, also
// once another member has its set ID.
func TestDropRowsNotWithdrawn(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	api.sets["set-7"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: second8, Revision: 1}}
	failOn(ctl, "htable.sets cand", errDB)
	for range 3 {
		_ = e.reconcile(t.Context())
	}
	r, err := e.Load()
	if _, ok := r.Sets[7]; err != nil || !ok || !slices.Equal(ctl.nodes, []Row{{SetID: 7, URL: member7}}) {
		t.Errorf("record %+v, %v, Kamailio %+v; want set 7 with %s", r.Sets, err, ctl.nodes, member7)
	}
}

// The reload after a removal keeps each set whose row the database lost:
// the one of a SetAuthority, and an available one without.
func TestDropRowsDatabaseLost(t *testing.T) {
	for _, listed := range []bool{true, false} {
		for _, rows := range [][]Row{nil, {{SetID: 8, URL: first8}}, {{SetID: 7, URL: second8, Disabled: true}}} {
			e, ctl, api := applier(t)
			api.sets["set-8"] = set8(first8)
			if err := e.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			ctl.db.rows, ctl.db.fail, ctl.calls = slices.Clone(rows), member7, nil
			delete(api.sets, "set-8")
			if !listed {
				delete(api.sets, "set-7")
			}
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			if slices.Contains(ctl.writes(), "rtpengine.reload") {
				t.Errorf("listed %t, rows %+v: writes %q, want no reload while set 7's row is not written", listed, rows, ctl.writes())
			}
			ctl.db.fail = ""
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			if want := []Row{{SetID: 7, URL: member7}}; !slices.Equal(ctl.nodes, want) || !slices.Equal(ctl.db.rows, want) {
				t.Errorf("listed %t, rows %+v: Kamailio %+v, set database %+v; want %+v", listed, rows, ctl.nodes, ctl.db.rows, want)
			}
		}
	}
}

// Kamailio is not reloaded before every row without a SetAuthority went.
// Meanwhile a member that it disabled for a while is enabled again.
func TestDropRowsDeleteFails(t *testing.T) {
	e, ctl, _ := applier(t)
	ctl.db.rows = append(ctl.db.rows, Row{SetID: 8, URL: first8, Disabled: true}, Row{SetID: 9, URL: second8, Disabled: true})
	ctl.nodes, ctl.db.fail = slices.Clone(ctl.db.rows), first8
	for range 3 {
		if err := e.reconcile(t.Context()); slices.Contains(ctl.writes(), "rtpengine.reload") {
			t.Fatalf("reconcile: %v, writes %q; want no reload", err, ctl.writes())
		}
	}
	ctl.idle[member7] = true
	if err := e.reconcile(t.Context()); err == nil || ctl.idle[member7] {
		t.Errorf("reconcile: %v, writes %q; want an error and set 7's member enabled", err, ctl.writes())
	}
	ctl.db.fail = ""
	if err := e.reconcile(t.Context()); err != nil || len(ctl.nodes) != 1 {
		t.Errorf("reconcile: %v, Kamailio %+v; want set 7's member alone", err, ctl.nodes)
	}
}

// The member of an available set without a SetAuthority stays after a
// recovery too, also over a reload, and goes once another member has its
// set. Set 8 is not available, and goes.
func TestDropRowsRecovered(t *testing.T) {
	for _, state := range []string{"behind", "lost"} {
		e, ctl, api := applier(t)
		api.sets["set-8"] = set8(first8)
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		clear(api.sets)
		if state == "lost" {
			lose(t, e)
		} else {
			api.term.Spec.Term = 2
		}
		ticks := func() {
			for range 3 {
				_ = e.reconcile(t.Context())
			}
		}
		ticks()
		api.term.Spec.Recovery = v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
		api.term.Spec.Term = 4
		ticks()
		want := []Row{{SetID: 7, URL: member7}}
		if ctl.shv["auth_ready"] != 1 || !slices.Equal(ctl.nodes, want) || !slices.Equal(ctl.db.rows, want) {
			t.Errorf("%s: auth_ready %d, Kamailio %+v, set database %+v; want 1 and %+v", state, ctl.shv["auth_ready"], ctl.nodes, ctl.db.rows, want)
		}
		if ctl.tables["cand"]["sets"] != "" {
			t.Errorf("%s: candidates %q, want none", state, ctl.tables["cand"]["sets"])
		}
		api.sets["set-7"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"},
			Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: second8, Revision: 5}}
		ticks()
		if want := []Row{{SetID: 7, URL: second8, Disabled: true}}; !slices.Equal(ctl.nodes, want) || !slices.Equal(ctl.db.rows, want) {
			t.Errorf("%s, another member: Kamailio %+v, set database %+v; want %+v", state, ctl.nodes, ctl.db.rows, want)
		}
	}
}

// A relay that was a candidate is not registered after its set left the
// record, also when its RelayEpoch and its SetAuthority are created again.
// The set's next relay is.
func TestRegisterPast(t *testing.T) {
	for name, remove := range map[string]func(*fakeAPI){
		"another member": func(api *fakeAPI) {
			api.sets["set-7"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7"},
				Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: second8, Revision: 1}}
		},
		"a recovery":           func(api *fakeAPI) { api.term.Spec.Term = 2 },
		"another SetAuthority": func(*fakeAPI) {},
	} {
		for _, next := range []bool{false, true} {
			e, ctl, api := applier(t)
			api.set.UID, api.set.Status.Term, api.set.Spec.Candidate = "set-uid-1", 2, true
			if err := e.reconcile(t.Context()); err != nil || !api.epochs[0].Status.Kamailio.Candidate {
				t.Fatalf("%s: reconcile = %v, status.kamailio %+v; want a candidate", name, err, api.epochs[0].Status.Kamailio)
			}
			remove(api)
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			api.term.Spec.Recovery = v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
			api.term.Spec.Term = 4
			api.set.UID, api.set.Status = "set-uid-2", v1alpha1.SetAuthorityStatus{}
			api.set.Spec.Term, api.set.Spec.Revision = 4, 1
			api.epochs[0].CreationTimestamp = metav1.Unix(12, 0)
			api.epochs[0].Status.Kamailio = v1alpha1.RelayKamailioStatus{}
			if next {
				api.set.Spec.Epoch = "f" + epoch[1:]
				api.epochs[0].Spec.Epoch = api.set.Spec.Epoch
			}
			api.sets["set-7"] = api.set
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			if k := api.epochs[0].Status.Kamailio; ctl.tables["cand"]["sets"] != "7" || k.Registered != next || k.Candidate == next {
				t.Errorf("%s, next relay %t: cand sets %q, status.kamailio %+v", name, next, ctl.tables["cand"]["sets"], k)
			}
		}
	}
}

// A relay that was neither registered nor a candidate before its set left
// the record is registered later.
func TestRegisterPastUnregistered(t *testing.T) {
	e, _, api := applier(t)
	epochs := api.epochs
	api.epochs = nil
	_ = e.reconcile(t.Context())
	api.term.Spec.Term = 2
	_ = e.reconcile(t.Context())
	api.term.Spec.Recovery = v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
	api.term.Spec.Term = 4
	api.set.Status = v1alpha1.SetAuthorityStatus{}
	api.set.Spec.Term, api.set.Spec.Revision = 4, 5
	_ = e.reconcile(t.Context())
	api.epochs = epochs
	if err := e.reconcile(t.Context()); err != nil || !api.epochs[0].Status.Kamailio.Registered {
		t.Errorf("reconcile = %v, status.kamailio %+v; want it registered", err, api.epochs[0].Status.Kamailio)
	}
}

// Behind the committed term, the record alone says which sets are
// available. When the record is lost, Kamailio does. Without the list of
// Kamailio's members then, or without the whole list of SetAuthorities,
// there is no recovery.
func TestRecoverUnlisted(t *testing.T) {
	e, ctl, api := applier(t)
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	extra := Row{SetID: 8, URL: first8}
	ctl.db.rows, ctl.nodes = append(ctl.db.rows, extra), []Row{extra}
	api.term.Spec.Term = 2
	_ = e.reconcile(t.Context())
	api.term.Spec.Recovery = v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
	api.term.Spec.Term, api.setsNext = 4, "next"
	if err := e.Recover(t.Context()); err == nil {
		t.Error("Recover without the whole list: no error")
	}
	api.setsNext = ""
	delete(api.sets, "set-7")
	if err := e.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Load(); err != nil || len(r.Sets) != 1 || !available(r, 7, member7) {
		t.Errorf("record %+v, %v; want set 7 alone, available", r, err)
	}
	lose(t, e)
	_ = e.Recover(t.Context())
	api.term.Spec.Recovery = v1alpha1.Recovery{UID: "uid-1", Term: 5, Nonce: "n-2"}
	api.term.Spec.Term, ctl.fail["rtpengine.show"] = 6, errors.New("ctl: i/o timeout")
	if err := e.Recover(t.Context()); err == nil {
		t.Error("Recover of a lost record without the members: no error")
	}
}

// A SetAuthority created again with the same member starts at revision 1
// and is applied, whatever revision the last one reached.
func TestApplyCreatedAgain(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.UID, api.set.Spec.Candidate = "set-uid-1", true
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	spec := api.set.Spec
	api.set.UID, api.set.Status = "set-uid-2", v1alpha1.SetAuthorityStatus{}
	api.set.Spec = v1alpha1.SetAuthoritySpec{SetID: 7, Member: spec.Member, Revision: 1}
	if err := e.reconcile(t.Context()); err != nil || api.set.Status.ReadBack != "Matched" || ctl.tables["cand"]["sets"] != "" || !ctl.nodes[0].Disabled {
		t.Errorf("created again: %v, status %+v, cand %q, Kamailio %+v; want Matched, no candidate, disabled", err, api.set.Status, ctl.tables["cand"], ctl.nodes)
	}
	spec.Revision = 2
	api.set.Spec = spec
	if err := e.reconcile(t.Context()); err != nil || api.set.Status.Revision != 2 || ctl.tables["cand"]["sets"] != "7" || ctl.nodes[0].Disabled {
		t.Errorf("written: %v, status %+v, cand %q, Kamailio %+v; want revision 2, a candidate, enabled", err, api.set.Status, ctl.tables["cand"], ctl.nodes)
	}
}

// A relay that was a candidate under the set's last SetAuthority stays
// registered, or marked for its node, when it is no candidate under the next.
func TestRegisterCreatedAgainDrained(t *testing.T) {
	for _, registered := range []bool{true, false} {
		e, ctl, api := applier(t)
		api.set.UID, api.set.Spec.Candidate = "set-uid-1", true
		if !registered {
			api.set.Status.Term = 2
		}
		if err := e.reconcile(t.Context()); err != nil || ctl.tables["cand"]["sets"] != "7" {
			t.Fatalf("reconcile = %v, cand sets %q; want set 7 a candidate", err, ctl.tables["cand"]["sets"])
		}
		want := api.epochs[0].Status.Kamailio
		api.set.UID, api.set.Status, api.set.CreationTimestamp = "set-uid-2", v1alpha1.SetAuthorityStatus{}, metav1.Unix(9, 0)
		api.set.Spec.Candidate, api.set.Spec.Revision = false, 1
		for range 2 {
			if err := e.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if k := api.epochs[0].Status.Kamailio; ctl.tables["cand"]["sets"] != "" || k != want || k.Registered != registered || k.Candidate == registered {
			t.Errorf("registered %t: cand sets %q, status.kamailio %+v; want no candidate and %+v", registered, ctl.tables["cand"]["sets"], k, want)
		}
	}
}

// The set of a SetAuthority created again is withdrawn also when the record
// says that Kamailio may not hold its last withdrawal.
func TestApplyCreatedAgainPending(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.UID, api.set.Spec.Candidate = "set-uid-1", true
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	a := r.Sets[7]
	a.Candidate, a.Pending = false, true
	r.Sets[7] = a
	store(t, e, r)
	api.set.UID, api.set.Status = "set-uid-2", v1alpha1.SetAuthorityStatus{}
	api.set.Spec = v1alpha1.SetAuthoritySpec{SetID: 7, Member: member7, Revision: 1}
	if err := e.reconcile(t.Context()); err != nil || ctl.tables["cand"]["sets"] != "" {
		t.Errorf("reconcile = %v, cand sets %q; want no candidate", err, ctl.tables["cand"]["sets"])
	}
}

// The set stays a candidate throughout while the record gets the UID of its
// SetAuthority.
func TestApplyNoUID(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	api.set.UID, ctl.calls = "set-uid-1", nil
	if err := e.reconcile(t.Context()); err != nil || ctl.tables["cand"]["sets"] != "7" || slices.Contains(ctl.calls, "htable.sets cand sets") {
		t.Errorf("reconcile = %v, calls %q; want set 7 a candidate throughout", err, ctl.calls)
	}
	if r, err := e.Load(); err != nil || r.Sets[7].UID != "set-uid-1" {
		t.Errorf("record %+v, %v; want set 7 of set-uid-1", r, err)
	}
	ctl.calls = nil
	if err := e.reconcile(t.Context()); err != nil || len(ctl.writes()) != 0 {
		t.Errorf("then reconcile = %v, writes %q; want none", err, ctl.writes())
	}
}

// A set whose member stayed over a recovery is not available once a new
// SetAuthority has the inventory's fields alone, also after the reload for
// set 8.
func TestApplyCreatedAgainRecovered(t *testing.T) {
	e, ctl, api := applier(t)
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	clear(api.sets)
	api.term.Spec.Term = 2
	_ = e.reconcile(t.Context())
	api.term.Spec.Recovery = v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
	api.term.Spec.Term = 4
	_ = e.reconcile(t.Context())
	if len(ctl.nodes) != 1 || ctl.nodes[0].Disabled {
		t.Fatalf("recovered: Kamailio %+v, want set 7's member enabled", ctl.nodes)
	}
	sa := &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-7", UID: "set-uid-2"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 7, Member: member7, Revision: 1}}
	api.sets["set-7"] = sa
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	api.sets["set-8"] = set8(first8)
	for range 2 {
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	want := []Row{{SetID: 7, URL: member7, Disabled: true}, {SetID: 8, URL: first8, Disabled: true}}
	if sa.Status.ReadBack != "Matched" || !slices.Equal(ctl.nodes, want) || !slices.Equal(ctl.db.rows, want) {
		t.Errorf("status %+v, Kamailio %+v, set database %+v; want Matched and %+v", sa.Status, ctl.nodes, ctl.db.rows, want)
	}
}

// After a restore of the API server's data, the SetAuthority can have the
// inventory's fields alone at an older revision. It is refused, and the
// set stays available.
func TestApplyOlderInventory(t *testing.T) {
	e, ctl, api := applier(t)
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	api.set.Spec = v1alpha1.SetAuthoritySpec{SetID: 7, Member: member7, Revision: 1}
	for range 2 {
		if err := e.reconcile(t.Context()); !errors.Is(err, errRefused) {
			t.Errorf("reconcile: %v, want a refusal", err)
		}
	}
	want := []Row{{SetID: 7, URL: member7}}
	if r, err := e.Load(); err != nil || !available(r, 7, member7) || !slices.Equal(ctl.nodes, want) || !slices.Equal(ctl.db.rows, want) {
		t.Errorf("record %+v, %v, Kamailio %+v, set database %+v; want set 7 available and %+v", r, err, ctl.nodes, ctl.db.rows, want)
	}
}
