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
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// lose removes the record of e.
func lose(t *testing.T, e *Executor) {
	t.Helper()
	if err := os.Remove(filepath.Join(e.dir, recordFile)); err != nil {
		t.Fatal(err)
	}
}

func TestRecordLostClosed(t *testing.T) {
	e, ctl, api := applier(t)
	lose(t, e)
	if err := e.Apply(t.Context(), 7); !errors.Is(err, ErrRecordLost) {
		t.Fatalf("Apply: %v, want ErrRecordLost", err)
	}
	if ctl.shv["auth_ready"] != 0 || api.term.Status.Admission != "Closed" || api.term.Status.AdmissionReason == "" {
		t.Errorf("auth_ready %d, ControlTerm status %+v; want 0 and Closed with a reason", ctl.shv["auth_ready"], api.term.Status)
	}

	// A record that comes back does not end the state, and nothing new is
	// said about it.
	store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1"})
	if err := e.Apply(t.Context(), 7); !errors.Is(err, ErrRecordLost) {
		t.Fatalf("Apply with the record back: %v, want ErrRecordLost", err)
	}
	if w := ctl.writes(); slices.ContainsFunc(w, func(c string) bool { return c != "pv.shvSet auth_ready int 0" }) {
		t.Errorf("writes %q, want only auth_ready 0", w)
	}
	if api.set.Status != (v1alpha1.SetAuthorityStatus{}) || !slices.Equal(api.warnings, []string{"RecordLost"}) {
		t.Errorf("SetAuthority status %+v, warnings %q; want none and one RecordLost", api.set.Status, api.warnings)
	}
}

// The term the lost state began at outlives a failed write of the record and
// a restart of the executor.
func TestRecordLostMarked(t *testing.T) {
	e, ctl, api := applier(t)
	lose(t, e)
	dir := e.dir
	e.dir = filepath.Join(dir, "missing")
	_ = e.Apply(t.Context(), 7)
	api.term.Spec.Term = 4
	e.dir = dir
	_ = e.Apply(t.Context(), 7)
	e = reopen(t, e, ctl)
	if err := e.Apply(t.Context(), 7); !errors.Is(err, ErrRecordLost) || e.lostTerm != 3 {
		t.Errorf("Apply after a restart at term 4: %v, lost at %d; want ErrRecordLost at term 3", err, e.lostTerm)
	}
	if r, err := e.Load(); err != nil || !reflect.DeepEqual(r, Record{TermUID: "uid-1", Lost: true, LostTerm: 3}) {
		t.Errorf("record %+v, %v; want one lost at term 3", r, err)
	}
}

func TestRecordLostUnconfirmed(t *testing.T) {
	for name, fail := range map[string]func(*fakeCtl){
		"ctl fails":          func(c *fakeCtl) { c.fail["pv.shvSet"] = errors.New("ctl: connection refused") },
		"auth_ready stays 1": func(c *fakeCtl) { c.lose = true },
		"no value read":      func(c *fakeCtl) { c.reply["pv.shvGet"] = []binrpc.Value{{Kind: binrpc.Struct}} },
		"empty reply":        func(c *fakeCtl) { c.reply["pv.shvGet"] = []binrpc.Value{} },
	} {
		e, ctl, api := applier(t)
		lose(t, e)
		fail(ctl)
		if err := e.Apply(t.Context(), 7); !errors.Is(err, ErrRecordLost) {
			t.Errorf("%s: Apply: %v, want ErrRecordLost", name, err)
		}
		if api.term.Status.Admission != "ClosedUnconfirmed" || len(api.warnings) != 1 {
			t.Errorf("%s: ControlTerm status %+v, warnings %q; want ClosedUnconfirmed and one", name, api.term.Status, api.warnings)
		}
		// Once auth_ready reads 0, the state is confirmed, and said again.
		*ctl = *newCtl()
		_ = e.Apply(t.Context(), 7)
		if api.term.Status.Admission != "Closed" || len(api.warnings) != 2 {
			t.Errorf("%s, then fixed: ControlTerm status %+v, warnings %q; want Closed and two", name, api.term.Status, api.warnings)
		}
	}
}

func TestRecordLostWithoutToken(t *testing.T) {
	e, ctl, api := applier(t)
	lose(t, e)
	clear(ctl.tables["tok"])
	name := api.term.Name
	api.term.Name = "another"
	if err := e.Apply(t.Context(), 7); err == nil || errors.Is(err, ErrRecordLost) || len(ctl.writes()) != 0 {
		t.Errorf("Apply without the ControlTerm: %v after %q, want an error and no write", err, ctl.writes())
	}
	api.term.Name = name
	// A new record commits to no term, so the set of term 3 is refused.
	if err := e.Apply(t.Context(), 7); err == nil || errors.Is(err, ErrRecordLost) {
		t.Errorf("Apply: %v, want a refusal of term 3", err)
	}
	r, err := e.Load()
	if err != nil || r.Term != 0 || r.FenceAbove != 3 || len(r.Sets) != 0 || !r.Closed || r.Incarnation == "" {
		t.Errorf("record %+v, %v; want a new one, closed, fenced above 3", r, err)
	}
	want := []string{"pv.shvSet auth_ready int 0", "htable.sets cand sets", "htable.flush cand", "htable.delete tok token", "htable.sets tok boot " + r.Incarnation}
	if st := api.term.Status; !slices.Equal(ctl.writes(), want) || st.Admission != "Closed" || !strings.Contains(st.AdmissionReason, r.Incarnation) || len(api.warnings) != 0 {
		t.Errorf("writes %q, ControlTerm status %+v, warnings %q; want %q only, Closed in incarnation %s", ctl.writes(), st, api.warnings, want, r.Incarnation)
	}
}

func TestRecordLostThenRestart(t *testing.T) {
	e, ctl, api := applier(t)
	lose(t, e)
	if err := e.Apply(t.Context(), 7); !errors.Is(err, ErrRecordLost) {
		t.Fatalf("Apply: %v, want ErrRecordLost", err)
	}
	restart(ctl)
	if err := e.Apply(t.Context(), 7); err == nil || errors.Is(err, ErrRecordLost) {
		t.Errorf("Apply after the restart: %v, want a refusal of term 3", err)
	}
	r, err := e.Load()
	if err != nil || r.Term != 0 || r.FenceAbove != 3 || !r.Closed || ctl.tables["tok"]["boot"] != r.Incarnation {
		t.Errorf("record %+v, %v, tok %q; want a new one of the new incarnation, fenced above 3", r, err, ctl.tables["tok"])
	}

	// The term the record found is not a fence of this incarnation, also
	// for an executor restarted meanwhile; the leader's next term is.
	ack := api.term.Status.FenceAck
	for i := range 2 {
		if i == 1 {
			e = reopen(t, e, ctl)
		}
		err := errors.Join(e.Fence(t.Context()), e.Reopen(t.Context()))
		if err == nil || api.term.Status.FenceAck != ack || api.term.Status.Incarnation != r.Incarnation || ctl.shv["auth_ready"] != 0 {
			t.Errorf("executor %d at term 3: %v, ControlTerm status %+v; want no fenceAck, incarnation %s waiting, closed", i, err, api.term.Status, r.Incarnation)
		}
	}
	api.term.Spec.Term, api.set.Spec.Term = 4, 4
	if err := errors.Join(e.Fence(t.Context()), e.Reopen(t.Context())); err != nil {
		t.Fatal(err)
	}
	if a := api.term.Status.FenceAck; a.Term != 4 || a.Incarnation != r.Incarnation || ctl.shv["auth_ready"] != 1 {
		t.Errorf("fenceAck %+v, auth_ready %d; want term 4 of %s, open", a, ctl.shv["auth_ready"], r.Incarnation)
	}

	// Once open, a record lost again is said again.
	lose(t, e)
	_ = e.Apply(t.Context(), 7)
	if api.term.Status.Admission != "Closed" || !slices.Equal(api.warnings, []string{"RecordLost", "RecordLost"}) {
		t.Errorf("ControlTerm status %+v, warnings %q; want Closed and a second RecordLost", api.term.Status, api.warnings)
	}
}

// A record lost again after a restart is said again, before Kamailio opens.
func TestRecordLostAgainAfterRestart(t *testing.T) {
	e, ctl, api := applier(t)
	lose(t, e)
	_ = e.Apply(t.Context(), 7)
	restart(ctl)
	_ = e.Apply(t.Context(), 7)
	lose(t, e)
	if err := e.Apply(t.Context(), 7); !errors.Is(err, ErrRecordLost) {
		t.Fatalf("Apply: %v, want ErrRecordLost", err)
	}
	st := api.term.Status
	if st.Admission != "Closed" || !strings.HasPrefix(st.AdmissionReason, "the local record is lost") || !slices.Equal(api.warnings, []string{"RecordLost", "RecordLost"}) {
		t.Errorf("ControlTerm status %+v, warnings %q; want Closed for the lost record and a second RecordLost", st, api.warnings)
	}
}

func TestRecordOfAnotherToken(t *testing.T) {
	e, ctl, api := applier(t)
	ctl.tables["tok"]["token"], ctl.tables["tok"]["boot"] = "tok-2", "tok-2"
	if err := e.Apply(t.Context(), 7); !errors.Is(err, ErrRecordLost) || !strings.Contains(err.Error(), "tok-2") {
		t.Errorf("Apply: %v, want ErrRecordLost naming tok-2", err)
	}
	if r, err := e.Load(); err != nil || !r.Lost || ctl.shv["auth_ready"] != 0 || !slices.Equal(api.warnings, []string{"RecordLost"}) {
		t.Errorf("record %+v, %v, auth_ready %d, warnings %q; want it marked lost, 0, RecordLost", r, err, ctl.shv["auth_ready"], api.warnings)
	}
}

func TestRecordLostTokenUnknown(t *testing.T) {
	for _, fail := range []error{errors.New("ctl: connection refused"), &binrpc.Fault{Code: 500, Message: "No such htable"}} {
		e, ctl, api := applier(t)
		lose(t, e)
		ctl.fail["htable.get"] = fail
		if err := e.Apply(t.Context(), 7); err == nil {
			t.Errorf("%v: Apply with the token unknown", fail)
		}
		if _, err := e.Load(); !errors.Is(err, ErrRecordLost) || len(ctl.writes()) != 0 || len(api.warnings) != 0 {
			t.Errorf("%v: record %v, writes %q, warnings %q; want no record, writes or warnings", fail, err, ctl.writes(), api.warnings)
		}
		// Once the token is read, the state is entered.
		delete(ctl.fail, "htable.get")
		if err := e.Apply(t.Context(), 7); !errors.Is(err, ErrRecordLost) || api.term.Status.Admission != "Closed" {
			t.Errorf("%v, then read: Apply %v, ControlTerm status %+v; want ErrRecordLost and Closed", fail, err, api.term.Status)
		}
	}
}

func TestRecordLostWarnRetried(t *testing.T) {
	e, _, api := applier(t)
	lose(t, e)
	api.warnErr = errors.New("events is forbidden")
	for range 2 {
		_ = e.Apply(t.Context(), 7)
	}
	api.warnErr = nil
	for range 2 {
		_ = e.Apply(t.Context(), 7)
	}
	// One try for each of the three rounds until it went through.
	if len(api.warnings) != 3 || api.term.Status.Admission != "Closed" {
		t.Errorf("warnings %q, ControlTerm status %+v; want 3 tries and Closed", api.warnings, api.term.Status)
	}
}
