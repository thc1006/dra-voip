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

// started gives ctl the state of a Kamailio that just started.
func started(ctl *fakeCtl) {
	delete(ctl.tables["tok"], "boot")
	delete(ctl.tables["tok"], "token")
	ctl.shv["auth_ready"] = 0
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
