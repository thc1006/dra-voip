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
