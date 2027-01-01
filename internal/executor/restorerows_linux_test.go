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

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// emptied returns the executor of an empty Kamailio with an empty set
// database. The API has sets 7 to 9, the record sets 9 to 11 as available.
// A reload fails the test unless the sets are listed right before it.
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
	listed := false
	ctl.db.wrote = func() { listed = false }
	ctl.hook = func() {
		switch c := ctl.calls[len(ctl.calls)-1]; {
		case c == "rtpengine.show all":
			listed = true
		case c == "rtpengine.reload" && !listed:
			t.Error("a reload without rtpengine.show all since the last write or reload")
		case c == "rtpengine.reload":
			listed = false
		}
	}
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

// Kamailio is unused until it opened or has a dialog or a delete to send.
func TestUnused(t *testing.T) {
	dialog := []binrpc.Value{{Kind: binrpc.Struct, Members: []binrpc.Value{{Kind: binrpc.Int, Name: "state", Int: 5}}}}
	for name, c := range map[string]struct {
		set  func(*fakeCtl)
		want bool
	}{
		"new":          {func(*fakeCtl) {}, true},
		"no token":     {func(ctl *fakeCtl) { failOn(ctl, "htable.get tok token", errDB) }, false},
		"no gate":      {func(ctl *fakeCtl) { failOn(ctl, "pv.shvGet auth_ready", errDB) }, false},
		"opened":       {func(ctl *fakeCtl) { ctl.tables["tok"]["token"] = "tok-1" }, false},
		"auth_ready 1": {func(ctl *fakeCtl) { ctl.shv["auth_ready"] = 1 }, false},
		"dialog":       {func(ctl *fakeCtl) { ctl.reply["dlg.list"] = dialog }, false},
		"no dlg.list":  {func(ctl *fakeCtl) { ctl.fail["dlg.list"] = errDB }, false},
		"no sweep yet": {func(ctl *fakeCtl) { ctl.shv["swept"] = 0 }, false},
		"new delete":   {func(ctl *fakeCtl) { ctl.tables["dels"]["a"] = "1" }, false},
		"sent again":   {func(ctl *fakeCtl) { ctl.tables["dels"]["a"] = "13" }, false},
		"old deletes":  {func(ctl *fakeCtl) { ctl.tables["dels"]["a"], ctl.tables["dels"]["b"] = "11", "20" }, true},
		"one new delete of many": {func(ctl *fakeCtl) {
			for i := range 50 {
				ctl.tables["dels"][fmt.Sprint(i)] = "11"
			}
			ctl.tables["dels"]["a"] = "1"
		}, false},
		"no dels": {func(ctl *fakeCtl) { ctl.fail["htable.dump"] = errDB }, false},
	} {
		e, ctl, _ := emptied(t)
		started(ctl)
		c.set(ctl)
		if got := e.unused(t.Context(), Record{Incarnation: "tok-1"}); got != c.want {
			t.Errorf("%s: unused %t, want %t", name, got, c.want)
		}
	}
}

// Kamailio opens only once it has every row written before, also that of a
// set whose SetAuthority is refused, and not when a reload fails.
func TestReopenLoadsWritten(t *testing.T) {
	e, ctl, api := emptied(t)
	rec := Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Sets: map[int32]Applied{}}
	for id := int32(7); id < 10; id++ {
		row := Row{SetID: id, URL: fmt.Sprintf("udp:10.0.0.%d:2223", id), Disabled: id < 9}
		ctl.db.rows = append(ctl.db.rows, row)
		if id == 9 {
			rec.Sets[id] = serving(row.URL)
			continue
		}
		rec.Sets[id] = Applied{Term: 3, Revision: 5}
	}
	ctl.nodes = slices.Clone(ctl.db.rows[1:])
	store(t, e, rec)
	started(ctl)
	held := 0 // the sets of Kamailio as it opens
	onCall(ctl, "pv.shvSet auth_ready int 1", func() { held = len(ctl.nodes) })
	ctl.fail["rtpengine.reload"] = errDB
	_ = e.reconcile(t.Context())
	delete(ctl.fail, "rtpengine.reload")
	for range 3 {
		_ = e.reconcile(t.Context())
	}
	if held != 3 || api.sets["set-7"].Status.ReadBack == "Matched" {
		t.Errorf("opened with %d sets, set-7's status %+v; want 3 sets, set 7 refused", held, api.sets["set-7"].Status)
	}
}

// A Kamailio that has a dialog after a start loads one set in each reload,
// and opens once it holds every set but the one whose URL is cut.
func TestRestoreRowsClosed(t *testing.T) {
	for cut, want := range map[string]int{"": 5, "set-9": 4, "set-8": 4} {
		e, ctl, api := emptied(t)
		started(ctl)
		ctl.reply["dlg.list"] = []binrpc.Value{{Kind: binrpc.Struct, Members: []binrpc.Value{{Kind: binrpc.Int, Name: "state", Int: 4}}}}
		ctl.once = true
		if cut != "" {
			ctl.cut = map[string]bool{api.sets[cut].Spec.Member: true}
		}
		for i := range want {
			if len(ctl.nodes) != i || i > 0 && ctl.shv["auth_ready"] == 1 {
				t.Fatalf("cut %q, %d reloads: Kamailio %+v, auth_ready %d", cut, i, ctl.nodes, ctl.shv["auth_ready"])
			}
			delete(ctl.fail, "rtpengine.reload")
			for range 3 {
				_ = e.reconcile(t.Context())
			}
		}
		for name, sa := range api.sets {
			if ctl.shv["auth_ready"] != 1 || (sa.Status.ReadBack == "Matched") != (name != cut) {
				t.Errorf("cut %q: auth_ready %d, %s's status %+v; want it open and each other set Matched", cut, ctl.shv["auth_ready"], name, sa.Status)
			}
		}
	}
}

// A Kamailio that holds set 8, whose URL is cut, opens after a start with
// one row at most that waits for a reload, and stays closed with two. Once
// the URL is not cut, each reload adds one set to an open Kamailio.
func TestReopenHeldCut(t *testing.T) {
	for written, next := range map[int]int{2: 3, 3: 3, 4: 5} { // next is the number of sets after the first reload
		e, ctl, api := emptied(t)
		for id := int32(7); id < 7+int32(written); id++ { //nolint:gosec // 4 at most
			ctl.db.rows = append(ctl.db.rows, Row{SetID: id, URL: fmt.Sprintf("udp:10.0.0.%d:2223", id), Disabled: id < 9})
		}
		ctl.nodes = slices.Clone(ctl.db.rows[:2])
		started(ctl)
		ctl.cut = map[string]bool{api.sets["set-8"].Spec.Member: true}
		for range 3 {
			_ = e.reconcile(t.Context())
		}
		if opened := ctl.shv["auth_ready"] == 1; opened != (written < 4) || len(ctl.nodes) != 2 || len(ctl.db.rows) != max(written, 3) {
			t.Fatalf("%d rows before: opened %t with Kamailio %+v, set database %+v; want 2 sets and %d rows, open below 4", written, opened, ctl.nodes, ctl.db.rows, max(written, 3))
		}

		ctl.cut, ctl.once = nil, true
		for want := next; want <= 5; want++ {
			delete(ctl.fail, "rtpengine.reload")
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			if len(ctl.nodes) != want || ctl.shv["auth_ready"] != 1 {
				t.Errorf("%d rows before: Kamailio %+v, auth_ready %d; want it open with %d sets", written, ctl.nodes, ctl.shv["auth_ready"], want)
			}
		}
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
