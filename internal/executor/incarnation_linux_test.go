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
	"slices"
	"testing"
)

// restart empties ctl's tables and sets auth_ready to 0, as a restart of
// Kamailio does.
func restart(ctl *fakeCtl) {
	*ctl = *newCtl()
	clear(ctl.tables["tok"])
	ctl.shv["auth_ready"] = 0
}

func TestNewIncarnation(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	// A second restart before Kamailio opens starts another incarnation.
	old := "tok-1"
	for i := range 2 {
		restart(ctl)
		if err := e.Apply(t.Context(), 7); err != nil {
			t.Fatalf("restart %d: %v", i, err)
		}
		r, err := e.Load()
		if err != nil || r.Incarnation == old || !r.Closed || r.Sets[7].Pending || !slices.Equal(r.Counted, []int32{7}) {
			t.Errorf("restart %d: record %+v, %v; want a new incarnation, closed, set 7 applied and counted", i, r, err)
		}
		tok := ctl.tables["tok"]
		if _, ok := tok["token"]; ok || tok["boot"] != r.Incarnation || ctl.shv["auth_ready"] != 0 || ctl.tables["adme"]["7"] != "0" ||
			ctl.tables["cand"]["sets"] != "7" || api.set.Status.Incarnation != r.Incarnation {
			t.Errorf("restart %d: tok %q, auth_ready %d, tables %q, status %+v; want boot %s, closed, set 7 a candidate",
				i, tok, ctl.shv["auth_ready"], ctl.tables, api.set.Status, r.Incarnation)
		}
		old = r.Incarnation
	}

	// An executor restarted meanwhile goes on with the same incarnation.
	ctl.calls = nil
	e = reopen(t, e, ctl)
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if r, err := e.Load(); err != nil || r.Incarnation != old || len(ctl.writes()) != 0 {
		t.Errorf("record %+v, %v, writes %q; want incarnation %s and no writes", r, err, ctl.writes(), old)
	}
}

// A token that is not boot's starts a new incarnation too.
func TestTokenOfAnotherBoot(t *testing.T) {
	e, ctl, _ := applier(t)
	ctl.tables["tok"]["token"] = "tok-2"
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	r, err := e.Load()
	if _, ok := ctl.tables["tok"]["token"]; err != nil || r.Incarnation == "tok-1" || !r.Closed || ok || ctl.tables["tok"]["boot"] != r.Incarnation {
		t.Errorf("record %+v, %v, tok %q; want a new incarnation without a token", r, err, ctl.tables["tok"])
	}
}
