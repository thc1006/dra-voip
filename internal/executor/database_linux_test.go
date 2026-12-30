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
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestShow(t *testing.T) {
	e, ctl, _ := applier(t)
	ctl.nodes = []Row{{SetID: 7, URL: "udp:10.0.0.1:2223"}, {SetID: 8, URL: "udp:10.0.0.8:2223", Disabled: true},
		{SetID: 7, URL: "udp:10.0.0.9:2223"}}
	ctl.idle["udp:10.0.0.9:2223"] = true
	want := []node{{Row: ctl.nodes[0], Active: true}, {Row: ctl.nodes[1]}, {Row: ctl.nodes[2]}}
	if nodes, err := e.show(t.Context()); err != nil || !slices.Equal(nodes, want) {
		t.Errorf("show: %+v, %v; want every node %+v", nodes, err, want)
	}
}

// TestReloadKeepsDisabled reloads Kamailio after a step of the executor:
// only the member that the record makes available is enabled.
func TestReloadKeepsDisabled(t *testing.T) {
	const one, two = "udp:10.0.0.1:2223", "udp:10.0.0.2:2223"
	for name, c := range map[string]struct {
		change func(*Record, *fakeAPI, *fakeDB)
		want   []Row
	}{
		"available":   {func(*Record, *fakeAPI, *fakeDB) {}, []Row{{SetID: 7, URL: one}}},
		"unavailable": {func(r *Record, _ *fakeAPI, _ *fakeDB) { r.Sets = nil }, []Row{{SetID: 7, URL: one, Disabled: true}}},
		"available again": {func(_ *Record, _ *fakeAPI, db *fakeDB) { db.rows[0].Disabled = true },
			[]Row{{SetID: 7, URL: one}}},
		"retired":  {func(_ *Record, api *fakeAPI, _ *fakeDB) { api.set.Spec.Disabled = true }, []Row{{SetID: 7, URL: one, Disabled: true}}},
		"row lost": {func(_ *Record, _ *fakeAPI, db *fakeDB) { db.rows = nil }, []Row{{SetID: 7, URL: one}}},
		"another member": {func(_ *Record, api *fakeAPI, db *fakeDB) { api.set.Spec.Member, db.rows = two, nil },
			[]Row{{SetID: 7, URL: two, Disabled: true}}},
		"no SetAuthority": {func(_ *Record, _ *fakeAPI, db *fakeDB) { db.rows = append(db.rows, Row{SetID: 8, URL: two}) },
			[]Row{{SetID: 7, URL: one}, {SetID: 8, URL: two, Disabled: true}}},
		"retired, no SetAuthority": {func(r *Record, api *fakeAPI, _ *fakeDB) {
			r.Sets[7] = Applied{Content: `{"member":"` + one + `","available":true,"disabled":true}`}
			clear(api.sets)
		}, []Row{{SetID: 7, URL: one, Disabled: true}}},
	} {
		t.Run(name, func(t *testing.T) {
			e, ctl, api := applier(t)
			rec := Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Sets: map[int32]Applied{7: serving(one)}}
			c.change(&rec, api, ctl.db)
			store(t, e, rec)
			if err := e.Ping(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := e.Reenable(t.Context(), sets(t, api)); err != nil {
				t.Fatal(err)
			}
			if _, err := ctl.Call(t.Context(), "rtpengine.reload"); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(ctl.nodes, c.want) {
				t.Errorf("nodes %+v, want %+v", ctl.nodes, c.want)
			}
		})
	}
	// Without the record no set is known to be available.
	e, ctl, api := applier(t)
	lose(t, e)
	if err := e.Reenable(t.Context(), sets(t, api)); !errors.Is(err, ErrRecordLost) || !ctl.db.rows[0].Disabled {
		t.Errorf("Reenable without the record: %v, set database %+v; want ErrRecordLost and the row disabled", err, ctl.db.rows)
	}
}

// TestReenableWithoutDatabase enables a member that Kamailio disabled for
// a while also when the rows cannot be written.
func TestReenableWithoutDatabase(t *testing.T) {
	e, ctl, api := applier(t)
	store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Sets: map[int32]Applied{7: serving("udp:10.0.0.1:2223")}})
	ctl.db.rows, ctl.db.fail = nil, "udp:10.0.0.1:2223"
	ctl.idle["udp:10.0.0.1:2223"] = true
	if err := e.Reenable(t.Context(), sets(t, api)); err == nil || !slices.Equal(ctl.writes(), []string{enable7}) {
		t.Errorf("Reenable: %v, writes %q; want an error and %q", err, ctl.writes(), enable7)
	}
}

// silenced returns applier's executor after the relay of set 7, which is
// available, missed three rounds and Kamailio reloaded its sets.
func silenced(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
	t.Helper()
	e, ctl, api := applier(t)
	runTick(t, e)
	ctl.down = map[string]bool{member7: true}
	for range 3 {
		runTick(t, e)
		if ctl.db.rows[0].Disabled {
			t.Fatal("the row is disabled before the relay is silent")
		}
	}
	runTick(t, e)
	if _, err := ctl.Call(t.Context(), "rtpengine.reload"); err != nil {
		t.Fatal(err)
	}
	if want := []Row{{SetID: 7, URL: member7, Disabled: true}}; !slices.Equal(ctl.db.rows, want) || !slices.Equal(ctl.nodes, want) {
		t.Fatalf("rows %+v, nodes %+v; want %+v", ctl.db.rows, ctl.nodes, want)
	}
	ctl.calls = nil
	return e, ctl, api
}

func runTick(t *testing.T, e *Executor) {
	t.Helper()
	if err := e.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// The member of a silent relay is enabled once that answers, and then its
// row, but not while its set is not available.
func TestSilentRow(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*testing.T, *Executor, *fakeCtl, *fakeAPI)
		off    bool
	}{
		"available": {func(*testing.T, *Executor, *fakeCtl, *fakeAPI) {}, false},
		"not available": {func(_ *testing.T, _ *Executor, _ *fakeCtl, api *fakeAPI) {
			off(&api.set.Spec)
			api.set.Spec.Revision = 5
		}, true},
		"retired": {func(_ *testing.T, _ *Executor, _ *fakeCtl, api *fakeAPI) {
			api.set.Spec.Disabled, api.set.Spec.Revision = true, 5
		}, true},
		"no SetAuthority": {func(t *testing.T, e *Executor, _ *fakeCtl, api *fakeAPI) {
			clear(api.sets)
			_ = e.reconcile(t.Context())
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			e, ctl, api := silenced(t)
			c.change(t, e, ctl, api)
			_ = e.reconcile(t.Context())
			if len(ctl.writes()) != 0 && !c.off || !ctl.nodes[0].Disabled || !ctl.db.rows[0].Disabled {
				t.Errorf("silent: writes %q, nodes %+v, rows %+v; want both disabled", ctl.writes(), ctl.nodes, ctl.db.rows)
			}
			delete(ctl.down, member7)
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			if ctl.nodes[0].Disabled != c.off || ctl.db.rows[0].Disabled != c.off || slices.Contains(ctl.writes(), enable7) == c.off {
				t.Errorf("once it answers: writes %q, nodes %+v, rows %+v; want both disabled %t", ctl.writes(), ctl.nodes, ctl.db.rows, c.off)
			}
		})
	}
}

// A set that its SetAuthority makes unavailable stays disabled also while
// the record cannot be written and still has it as available.
func TestSilentRowRecordStale(t *testing.T) {
	e, ctl, api := silenced(t)
	off(&api.set.Spec)
	api.set.Spec.Revision = 5
	delete(ctl.down, member7)
	if err := e.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(e.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.dir, 0o700) })
	for range 2 {
		if err := e.reconcile(t.Context()); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("reconcile: %v, want the record's write to fail", err)
		}
	}
	if slices.Contains(ctl.writes(), enable7) || !ctl.nodes[0].Disabled {
		t.Errorf("writes %q, nodes %+v; want the member disabled", ctl.writes(), ctl.nodes)
	}
}

// The row that the executor added itself counts too when the set database
// fails after that.
func TestSilentRowAdded(t *testing.T) {
	e, ctl, _ := silenced(t)
	ctl.db.rows = nil
	runTick(t, e)
	if want := []Row{{SetID: 7, URL: member7, Disabled: true}}; !slices.Equal(ctl.db.rows, want) {
		t.Fatalf("rows %+v, want %+v", ctl.db.rows, want)
	}
	ctl.db.down = true
	delete(ctl.down, member7)
	for range 2 {
		_ = e.reconcile(t.Context())
	}
	if ctl.nodes[0].Disabled {
		t.Errorf("nodes %+v, want the member enabled", ctl.nodes)
	}
}

// A change of disabled asks for no reload: one would drop the member if the
// set database lost its row and does not take it again.
func TestSilentRowLost(t *testing.T) {
	e, ctl, _ := applier(t)
	runTick(t, e)
	e.loaded, ctl.down = "tok-1", map[string]bool{member7: true}
	for range 4 {
		runTick(t, e)
	}
	if !ctl.db.rows[0].Disabled {
		t.Fatal("the row of a silent relay is enabled")
	}
	ctl.db.rows, ctl.db.fail = []Row{{SetID: 7, URL: "udp:10.0.0.2:2223", Disabled: true}}, member7
	for range 3 {
		_ = e.reconcile(t.Context())
	}
	if slices.Contains(ctl.writes(), "rtpengine.reload") || ctl.nodes[0].URL != member7 {
		t.Errorf("writes %q, nodes %+v; want no reload", ctl.writes(), ctl.nodes)
	}
}

// The member of a set that is retired after the executor reloaded Kamailio is
// disabled without another reload, and the set is no candidate any more.
func TestRetireAfterReload(t *testing.T) {
	for name, c := range map[string]struct{ silent, candidate bool }{
		"answers": {}, "silent before": {silent: true}, "candidate": {candidate: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, ctl, api := applier(t)
			api.set.Spec.Candidate = c.candidate
			api.sets["set-8"] = set8(first8)
			for range 3 {
				runTick(t, e)
			}
			if e.loaded != "tok-1" || (ctl.tables["cand"]["sets"] != "") != c.candidate {
				t.Fatalf("loaded %q, cand %q; want tok-1 and set 7 in sets %t", e.loaded, ctl.tables["cand"], c.candidate)
			}
			if c.silent {
				ctl.down = map[string]bool{member7: true}
				for range 4 {
					runTick(t, e)
				}
			}
			api.set.Spec.Disabled, api.set.Spec.Candidate, api.set.Spec.Revision, ctl.calls = true, false, 5, nil
			runTick(t, e)
			checkAck(t, api, 5, "Matched")
			if slices.Contains(ctl.writes(), "rtpengine.reload") || !ctl.nodes[0].Disabled || !ctl.db.rows[0].Disabled || ctl.tables["cand"]["sets"] != "" {
				t.Errorf("writes %q, nodes %+v, rows %+v, cand %q; want both disabled, no candidate and no reload", ctl.writes(), ctl.nodes, ctl.db.rows, ctl.tables["cand"])
			}
		})
	}
}

// The member is enabled also when the set database fails.
func TestSilentRowWithoutDatabase(t *testing.T) {
	for name, fail := range map[string]func(*fakeDB){
		"writes": func(d *fakeDB) { d.fail = member7 },
		"all":    func(d *fakeDB) { d.down = true },
	} {
		t.Run(name, func(t *testing.T) {
			e, ctl, _ := silenced(t)
			fail(ctl.db)
			delete(ctl.down, member7)
			for range 3 {
				_ = e.reconcile(t.Context())
			}
			if ctl.nodes[0].Disabled || !ctl.db.rows[0].Disabled {
				t.Errorf("nodes %+v, rows %+v; want the member enabled and its row as it was", ctl.nodes, ctl.db.rows)
			}
			ctl.db.fail, ctl.db.down = "", false
			runTick(t, e)
			if ctl.db.rows[0].Disabled {
				t.Error("the row stays disabled once the database answers")
			}
		})
	}
}

// A row stays disabled while an enable of its member fails: only the row
// says that the executor is to enable it.
func TestSilentRowEnableFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, _ := silenced(t)
		delete(ctl.down, member7)
		ctl.fail["rtpengine.enable"] = errors.New("ctl: i/o timeout")
		for range 3 {
			_ = e.reconcile(t.Context())
		}
		if !ctl.db.rows[0].Disabled {
			t.Error("the row is enabled before the member")
		}
		delete(ctl.fail, "rtpengine.enable")
		time.Sleep(firstRetry)
		runTick(t, e)
		runTick(t, e)
		if ctl.nodes[0].Disabled || ctl.db.rows[0].Disabled {
			t.Errorf("nodes %+v, rows %+v; want both enabled", ctl.nodes, ctl.db.rows)
		}
	})
}

// A new executor leaves the row and the member as they are until the relay
// has answered it.
func TestSilentRowRestart(t *testing.T) {
	e, ctl, _ := silenced(t)
	e.relays, e.rows = map[string]heard{}, nil
	runTick(t, e)
	if !ctl.nodes[0].Disabled || !ctl.db.rows[0].Disabled || len(ctl.writes()) != 0 {
		t.Errorf("before a pong: nodes %+v, rows %+v, writes %q; want both disabled and no write", ctl.nodes, ctl.db.rows, ctl.writes())
	}
	delete(ctl.down, member7)
	for range 3 {
		runTick(t, e)
	}
	if ctl.nodes[0].Disabled || ctl.db.rows[0].Disabled {
		t.Errorf("after a pong: nodes %+v, rows %+v; want both enabled", ctl.nodes, ctl.db.rows)
	}
}

// A member that an administrator disabled in Kamailio, whose row is
// enabled, stays disabled while its relay answers.
func TestDisabledByHand(t *testing.T) {
	e, ctl, _ := applier(t)
	runTick(t, e)
	ctl.nodes[0].Disabled = true
	for range 3 {
		runTick(t, e)
	}
	if !ctl.nodes[0].Disabled || ctl.db.rows[0].Disabled {
		t.Errorf("nodes %+v, rows %+v; want the member disabled and its row enabled", ctl.nodes, ctl.db.rows)
	}
}

// A set becomes available while its relay does not answer: its member is
// enabled once it does, also when only Kamailio has it disabled and when the
// set database fails.
func TestAvailableUnanswered(t *testing.T) {
	for name, row := range map[string]bool{"row disabled": true, "row enabled": false} {
		t.Run(name, func(t *testing.T) {
			e, ctl, api := unavailable(t, off)
			api.set.Spec.Available, api.set.Spec.Revision = true, 6
			ctl.db.rows[0].Disabled = row
			ctl.calls, ctl.down = nil, map[string]bool{member7: true}
			if err := e.Apply(t.Context(), 7); err != nil {
				t.Fatal(err)
			}
			checkAck(t, api, 6, "Matched")
			runTick(t, e)
			if slices.Contains(ctl.writes(), enable7) || !ctl.nodes[0].Disabled || !ctl.db.rows[0].Disabled {
				t.Errorf("no answer: writes %q, nodes %+v, rows %+v; want both disabled", ctl.writes(), ctl.nodes, ctl.db.rows)
			}
			delete(ctl.down, member7)
			for range 3 {
				runTick(t, e)
			}
			if ctl.nodes[0].Disabled || ctl.db.rows[0].Disabled {
				t.Errorf("once it answers: nodes %+v, rows %+v; want both enabled", ctl.nodes, ctl.db.rows)
			}
		})
	}
	e, ctl, api := unavailable(t, off)
	api.set.Spec.Available, api.set.Spec.Revision, ctl.db.down = true, 6, true
	if err := e.Apply(t.Context(), 7); err != nil || ctl.nodes[0].Disabled {
		t.Errorf("Apply without the database: %v, nodes %+v; want the member enabled", err, ctl.nodes)
	}
	ctl.db.down = false
	runTick(t, e)
	if ctl.db.rows[0].Disabled {
		t.Error("the row stays disabled once the database answers")
	}
}

// Apply does not ping a silent relay: the next round does.
func TestAvailableSilent(t *testing.T) {
	e, ctl, api := silenced(t)
	e.ping = func(context.Context, string) error {
		t.Error("Apply pings the relay")
		return nil
	}
	api.set.Spec.Revision = 5
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	checkAck(t, api, 5, "Matched")
	if !ctl.nodes[0].Disabled || !ctl.db.rows[0].Disabled {
		t.Errorf("nodes %+v, rows %+v; want both disabled", ctl.nodes, ctl.db.rows)
	}
}
