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
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// emptied returns the executor of an empty Kamailio with an empty set
// database. The API has sets 7 to 9, the record sets 9 to 11 as available.
func emptied(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
	t.Helper()
	e, ctl, api := applier(t)
	url := func(id int32) string { return fmt.Sprintf("udp:10.0.0.%d:2223", id) }
	for id := int32(7); id < 10; id++ {
		name := fmt.Sprintf("set-%d", id)
		api.sets[name] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.SetAuthoritySpec{SetID: id, Member: url(id),
			Revision: 2, Term: 3, Available: id == 9}}
	}
	store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Sets: map[int32]Applied{9: serving(url(9)), 10: serving(url(10)), 11: serving(url(11))}})
	ctl.db.rows, ctl.nodes = nil, nil
	return e, ctl, api
}

// Each reload adds one set to Kamailio, the available ones first, and the
// ticks between two reloads write no more than the next row. A row that
// Kamailio does not load holds up no other.
func TestRestoreRows(t *testing.T) {
	for bad, want := range map[string][]int{"": {1, 2, 3, 4, 5, 5}, "udp:10.0.0.7:2223": {1, 2, 3, 3, 4, 4}} {
		e, ctl, _ := emptied(t)
		ctl.bad, ctl.once = bad, true
		for i, n := range want {
			delete(ctl.fail, "rtpengine.reload")
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			if len(ctl.nodes) != n || len(ctl.db.rows) != min(i+2, 5) {
				t.Fatalf("bad %q, reload %d: Kamailio %+v, set database %+v; want %d sets and %d rows", bad, i+1, ctl.nodes, ctl.db.rows, n, min(i+2, 5))
			}
			if off := slices.ContainsFunc(ctl.nodes, func(n Row) bool { return n.Disabled }); off != (n > 3) {
				t.Errorf("bad %q, reload %d: Kamailio %+v, want the three available sets first", bad, i+1, ctl.nodes)
			}
		}
	}
}

// The available sets without a SetAuthority are restored too when Kamailio
// lacks no other, but not while the ControlTerm is behind.
func TestRestoreRowsUnlisted(t *testing.T) {
	for _, behind := range []bool{false, true} {
		e, ctl, api := emptied(t)
		for id := int32(7); id < 10; id++ {
			ctl.nodes = append(ctl.nodes, Row{SetID: id, URL: fmt.Sprintf("udp:10.0.0.%d:2223", id)})
		}
		want := 5
		if behind {
			api.term.Spec.Term = 2
			want = 3
		}
		for range 3 {
			_ = e.reconcile(t.Context())
		}
		if len(ctl.nodes) != want {
			t.Errorf("behind %t: Kamailio %+v, want %d sets", behind, ctl.nodes, want)
		}
	}
}

// A row that waits for its reload is written again once its set changes.
func TestRestoreRowsRetired(t *testing.T) {
	e, ctl, api := emptied(t)
	ctl.db.rows = []Row{{SetID: 9, URL: "udp:10.0.0.9:2223"}}
	ctl.fail["rtpengine.reload"] = errDB
	api.sets["set-9"].Spec.Disabled = true
	if _ = e.Reenable(t.Context(), sets(t, api)); len(ctl.db.rows) != 1 || !ctl.db.rows[0].Disabled {
		t.Errorf("set database %+v, want set 9's row alone, disabled", ctl.db.rows)
	}
}

// started gives ctl the state of a Kamailio that just started.
func started(ctl *fakeCtl) {
	delete(ctl.tables["tok"], "boot")
	delete(ctl.tables["tok"], "token")
	ctl.shv["auth_ready"] = 0
}

// A Kamailio without a dialog loads its 32 sets in one reload after a start
// and opens, also when it refuses every later reload, and the ones before
// its sweep for deletes is done. It lacks only the set whose URL is cut.
func TestRestoreRowsNew(t *testing.T) {
	for want, cut := range map[int]string{32: "", 31: "udp:10.0.0.9:2223"} {
		e, ctl, api := emptied(t)
		for id := int32(12); id < 39; id++ {
			name := fmt.Sprintf("set-%d", id)
			api.sets[name] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: name},
				Spec: v1alpha1.SetAuthoritySpec{SetID: id, Member: fmt.Sprintf("udp:10.0.0.%d:2223", id), Revision: 1}}
		}
		started(ctl)
		ctl.cut = map[string]bool{cut: true}
		ctl.shv["swept"], ctl.fail["rtpengine.reload"] = 0, errDB
		_ = e.reconcile(t.Context())
		ctl.shv["swept"], ctl.calls, ctl.once = 1, nil, true
		delete(ctl.fail, "rtpengine.reload")
		for range 3 {
			_ = e.reconcile(t.Context())
		}
		if n := reloads(ctl); len(ctl.nodes) != want || n != 1 || ctl.shv["auth_ready"] != 1 {
			t.Errorf("cut %q: %d sets after %d reloads, auth_ready %d; want %d after one, and 1", cut, len(ctl.nodes), n, ctl.shv["auth_ready"], want)
		}
	}
}

// reloads counts the reloads among ctl's calls.
func reloads(ctl *fakeCtl) (n int) {
	for _, c := range ctl.calls {
		if c == "rtpengine.reload" {
			n++
		}
	}
	return n
}

// Reenable reloads once at most, also when it removes a row and adds one,
// and then enables no member of the list it read before.
func TestReenableReloadsOnce(t *testing.T) {
	e, ctl, api := emptied(t)
	for _, id := range []int32{7, 8, 9, 20} {
		ctl.nodes = append(ctl.nodes, Row{SetID: id, URL: fmt.Sprintf("udp:10.0.0.%d:2223", id)})
	}
	ctl.db.rows = slices.Clone(ctl.nodes)
	ctl.idle["udp:10.0.0.9:2223"] = true
	for range 2 {
		ctl.calls = nil
		_ = e.Reenable(t.Context(), sets(t, api))
		enables := slices.Contains(ctl.calls, "rtpengine.enable udp:10.0.0.9:2223 1")
		if n := reloads(ctl); n != 1 || enables {
			t.Errorf("%d reloads, enables %t in %q; want one reload and no enable", n, enables, ctl.calls)
		}
	}
	if len(ctl.nodes) != 5 || slices.ContainsFunc(ctl.nodes, func(n Row) bool { return n.SetID == 20 }) {
		t.Errorf("Kamailio %+v, want sets 7 to 11", ctl.nodes)
	}
}

// Kamailio opens only once it has every row written before, also those of
// sets whose SetAuthority is refused.
func TestReopenLoadsWritten(t *testing.T) {
	e, ctl, api := emptied(t)
	rec := Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Sets: map[int32]Applied{}}
	for id := int32(7); id < 10; id++ {
		row := Row{SetID: id, URL: fmt.Sprintf("udp:10.0.0.%d:2223", id), Disabled: id < 9}
		ctl.db.rows = append(ctl.db.rows, row)
		if id == 9 {
			ctl.nodes = []Row{row}
			rec.Sets[id] = serving(row.URL)
			continue
		}
		rec.Sets[id] = Applied{Term: 3, Revision: 5}
	}
	store(t, e, rec)
	started(ctl)
	held := 0 // the sets of Kamailio as it opens
	onCall(ctl, "pv.shvSet auth_ready int 1", func() { held = len(ctl.nodes) })
	for range 3 {
		_ = e.reconcile(t.Context())
	}
	if held != 3 || api.sets["set-7"].Status.ReadBack == "Matched" {
		t.Errorf("opened with %d sets, set-7's status %+v; want 3 sets, set 7 refused", held, api.sets["set-7"].Status)
	}
}

// The rows of the sets that Kamailio holds are written back in one tick,
// before it is reloaded, also while the record is lost.
func TestRestoreHeldRows(t *testing.T) {
	for _, lost := range []bool{false, true} {
		e, ctl, api := emptied(t)
		for id := int32(7); id < 12; id++ {
			ctl.nodes = append(ctl.nodes, Row{SetID: id, URL: fmt.Sprintf("udp:10.0.0.%d:2223", id)})
		}
		want := 5
		if lost {
			lose(t, e)
			want = 3 // no record says that sets 10 and 11 are available
		}
		_ = e.Reenable(t.Context(), sets(t, api))
		if len(ctl.db.rows) != want || slices.Contains(ctl.writes(), "rtpengine.reload") {
			t.Errorf("record lost %t: set database %+v, writes %q; want %d rows and no reload", lost, ctl.db.rows, ctl.writes(), want)
		}
	}
}

// While no reload can load it, one row is written and no other.
func TestRestoreRowsWithoutReload(t *testing.T) {
	for name, do := range map[string]func(*Executor, *fakeCtl){
		"record lost": func(e *Executor, _ *fakeCtl) { lose(t, e) },
		"no list":     func(_ *Executor, ctl *fakeCtl) { ctl.fail["rtpengine.show"] = errors.New("ctl: i/o timeout") },
	} {
		e, ctl, _ := emptied(t)
		do(e, ctl)
		for range 3 {
			_ = e.reconcile(t.Context())
		}
		if len(ctl.db.rows) != 1 || slices.Contains(ctl.writes(), "rtpengine.reload") {
			t.Errorf("%s: set database %+v, writes %q; want one row and no reload", name, ctl.db.rows, ctl.writes())
		}
	}
}
