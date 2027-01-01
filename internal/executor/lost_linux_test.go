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
	"io/fs"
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
	if err := e.Apply(t.Context(), 7); err == nil || errors.Is(err, ErrRecordLost) || !slices.Equal(ctl.writes(), []string{"pv.shvSet auth_ready int 0"}) {
		t.Errorf("Apply without the ControlTerm: %v after %q, want an error and only auth_ready 0", err, ctl.writes())
	}
	if _, err := e.Load(); !errors.Is(err, ErrRecordLost) {
		t.Errorf("record without the ControlTerm: %v, want none", err)
	}
	api.term.Name, ctl.calls = name, nil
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

// A Kamailio that has its token without boot is closed too once the record is
// lost, also while the ControlTerm cannot be read.
func TestRecordLostNoBoot(t *testing.T) {
	for _, away := range []bool{true, false} {
		e, ctl, api := applier(t)
		lose(t, e)
		delete(ctl.tables["tok"], "boot")
		if away {
			api.term.Name = "away"
		}
		if err := e.reconcile(t.Context()); err == nil || ctl.shv["auth_ready"] != 0 {
			t.Errorf("ControlTerm away %t: reconcile = %v, auth_ready %d; want an error and Kamailio closed", away, err, ctl.shv["auth_ready"])
		}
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

// unreadable keeps the record of e from being read until readable is called.
func unreadable(t *testing.T, e *Executor) (readable func()) {
	t.Helper()
	chmod := func(mode os.FileMode) {
		if err := os.Chmod(filepath.Join(e.dir, recordFile), mode); err != nil {
			t.Fatal(err)
		}
	}
	chmod(0)
	return func() { chmod(0o600) }
}

// While the record cannot be read, Kamailio stays closed and the file as it
// is, but the relays that Kamailio has are marked. Once it can be read, its
// relays are marked too and Kamailio opens.
func TestRecordUnread(t *testing.T) {
	for name, then := range map[string]func(*Executor, *fakeCtl) *Executor{
		"read again":         func(e *Executor, _ *fakeCtl) *Executor { return e },
		"executor restarted": func(e *Executor, ctl *fakeCtl) *Executor { return reopen(t, e, ctl) },
		"Kamailio restarted": func(e *Executor, ctl *fakeCtl) *Executor { restart(ctl); return e },
	} {
		e, ctl, api := applier(t)
		store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Unmarked: []string{"claim-0:" + epoch}})
		evidence(ctl, "8:claim-2:"+epoch, 0)
		for _, claim := range []string{"claim-0", "claim-2"} {
			re := api.epochs[0]
			re.Name, re.Spec.ClaimUID, re.Status.Node.Phase = "re-"+claim, claim, "Draining"
			api.epochs = append(api.epochs, re)
		}
		readable := unreadable(t, e)
		for range 2 {
			if err := e.reconcile(t.Context()); err == nil || errors.Is(err, ErrRecordLost) || ctl.shv["auth_ready"] != 0 {
				t.Errorf("%s: reconcile = %v, auth_ready %d; want the read error and Kamailio closed", name, err, ctl.shv["auth_ready"])
			}
		}
		if st := api.term.Status; st.Admission != "Closed" || !strings.HasPrefix(st.AdmissionReason, unreadReason) || !slices.Equal(api.warnings, []string{"RecordUnread"}) {
			t.Errorf("%s: ControlTerm status %+v, warnings %q; want Closed for the unread record and one RecordUnread", name, st, api.warnings)
		}
		if a, b := api.epochs[1].Status.Kamailio.Candidate, api.epochs[2].Status.Kamailio.Candidate; a || !b {
			t.Errorf("%s: the file's relay marked %t, Kamailio's %t; want false, true", name, a, b)
		}
		e = then(e, ctl)
		_ = e.reconcile(t.Context())
		readable()
		if r, err := e.Load(); err != nil || !slices.Equal(r.Unmarked, []string{"claim-0:" + epoch}) {
			t.Errorf("%s: record %+v, %v; want it as it was", name, r, err)
		}
		if err := errors.Join(e.reconcile(t.Context()), e.reconcile(t.Context())); err != nil || !api.epochs[1].Status.Kamailio.Candidate {
			t.Errorf("%s: once read: reconcile = %v, status.kamailio %+v; want the relay marked", name, err, api.epochs[1].Status.Kamailio)
		}
		if r, err := e.Load(); err != nil || r.Closed || ctl.shv["auth_ready"] != 1 || api.term.Status.Admission != "Open" || !slices.Equal(api.notes, []string{"Opened"}) {
			t.Errorf("%s: record %+v, %v, auth_ready %d, ControlTerm status %+v, notes %q; want Kamailio opened once", name, r, err, ctl.shv["auth_ready"], api.term.Status, api.notes)
		}
	}
}

// Another executor opens Kamailio too when the ControlTerm does not say that a
// read error closed it: its status could not be written, or says Unknown since.
func TestRecordUnreadNotSaid(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		for _, readFirst := range []bool{false, true} {
			e, ctl, api := applier(t)
			api.term.Status.Admission = "Open"
			readable := unreadable(t, e)
			fail := map[bool]int{false: 100}[unknown]
			e.kube.ControlTerms = failedStatus{fakeTerms{api}, &fail, errDenied}
			_ = e.reconcile(t.Context())
			if unknown {
				ctlDown(t, e, ctl, api)
			}
			if readFirst {
				readable()
			}
			fail = 0
			e = reopen(t, e, ctl)
			delete(ctl.fail, "htable.get")
			_ = e.reconcile(t.Context())
			readable()
			_ = e.reconcile(t.Context())
			if r, err := e.Load(); err != nil || r.Closed || ctl.shv["auth_ready"] != 1 || api.term.Status.Admission != "Open" || !slices.Equal(api.notes, []string{"Opened"}) {
				t.Errorf("Unknown %t, read first %t: record %+v, %v, auth_ready %d, ControlTerm status %+v, notes %q; want Kamailio opened once",
					unknown, readFirst, r, err, ctl.shv["auth_ready"], api.term.Status, api.notes)
			}
		}
	}
}

// A close without its mark is undone too, and a mark that Reopen could not
// remove is removed later.
func TestRecordUnreadMark(t *testing.T) {
	for _, method := range []string{"htable.sets", "htable.delete"} {
		e, ctl, api := applier(t)
		_ = e.reconcile(t.Context())
		readable := unreadable(t, e)
		ctl.fail[method] = errors.New("ctl: i/o timeout")
		onCall(ctl, "pv.shvSet auth_ready int 0", func() {
			if ctl.tables["tok"]["unread"] == "" && !slices.Contains(ctl.calls, "htable.sets tok unread open:::") {
				t.Errorf("%s fails: closed before the mark", method)
			}
		})
		_ = e.reconcile(t.Context())
		if ctl.shv["auth_ready"] != 0 {
			t.Errorf("%s fails: auth_ready 1, want 0", method)
		}
		readable()
		_ = e.reconcile(t.Context())
		delete(ctl.fail, method)
		for range 2 {
			_ = e.reconcile(t.Context())
		}
		if _, marked := ctl.tables["tok"]["unread"]; marked || ctl.shv["auth_ready"] != 1 || api.term.Status.Admission != "Open" || !slices.Equal(api.notes, []string{"Opened"}) {
			t.Errorf("%s failed: marked %t, auth_ready %d, ControlTerm status %+v, notes %q; want Kamailio opened once", method, marked, ctl.shv["auth_ready"], api.term.Status, api.notes)
		}
	}
}

// If an executor closes Kamailio for a read error and ends before it can write
// the mark or the ControlTerm's status, Kamailio stays closed until it
// restarts, and the next executor says so once.
func TestRecordUnreadClosedNotSaid(t *testing.T) {
	for _, readFirst := range []bool{true, false} {
		e, ctl, api := applier(t)
		api.term.Status.Admission = "Open"
		readable := unreadable(t, e)
		ctl.fail["htable.sets"] = errors.New("ctl: i/o timeout")
		fail := 100
		e.kube.ControlTerms = failedStatus{fakeTerms{api}, &fail, errDenied}
		_ = e.reconcile(t.Context())
		delete(ctl.fail, "htable.sets")
		e = reopen(t, e, ctl)
		if readFirst {
			readable()
			ctl.fail["pv.shvGet"] = errors.New("ctl: i/o timeout")
		}
		_ = e.reconcile(t.Context())
		delete(ctl.fail, "pv.shvGet")
		readable()
		_ = e.reconcile(t.Context())
		// The status can be written only now, and the Event a tick later.
		fail, api.warnErr = 0, errors.New("events is forbidden")
		_ = e.reconcile(t.Context())
		api.warnErr, api.warnings = nil, nil
		for range 2 {
			_ = e.reconcile(t.Context())
		}
		if st := api.term.Status; ctl.shv["auth_ready"] != 0 || st.Admission != "Closed" || !strings.HasSuffix(st.AdmissionReason, "restart Kamailio's container") || !slices.Equal(api.warnings, []string{"ClosedNotRecorded"}) {
			t.Errorf("read first %t: auth_ready %d, ControlTerm status %+v, warnings %q; want 0, Closed with what to do, and one ClosedNotRecorded", readFirst, ctl.shv["auth_ready"], st, api.warnings)
		}
		restart(ctl)
		if err := e.reconcile(t.Context()); ctl.shv["auth_ready"] != 1 || api.term.Status.Admission != "Open" {
			t.Errorf("read first %t: Kamailio restarted: reconcile = %v, auth_ready %d, ControlTerm status %+v; want it open", readFirst, err, ctl.shv["auth_ready"], api.term.Status)
		}
	}
}

// An Open that is true stays as it is, and so do another admission and one
// that a closed record is about to end.
func TestCheckOpenAgrees(t *testing.T) {
	for _, c := range []struct {
		admission string
		gate      int
		closed    bool // the record
	}{{admission: "Open", gate: 1}, {admission: "Closed"}, {admission: "Open", closed: true}} {
		e, ctl, api := applier(t)
		api.term.Status = v1alpha1.ControlTermStatus{Admission: c.admission, AdmissionReason: "as before"}
		ctl.shv["auth_ready"] = c.gate
		if c.closed {
			store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Closed: true})
			ctl.fail["rtpengine.show"] = errors.New("ctl: i/o timeout")
		}
		_ = e.reconcile(t.Context())
		if st := api.term.Status; st.Admission != c.admission || st.AdmissionReason != "as before" || len(api.warnings) != 0 {
			t.Errorf("%+v: ControlTerm status %+v, warnings %q; want it as before", c, st, api.warnings)
		}
	}
}

// checkOpen leaves an Open to the step that ends it if the record is lost or
// behind, or not of Kamailio's incarnation.
func TestCheckOpenOtherRecord(t *testing.T) {
	open := Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1"}
	for _, c := range []struct {
		name   string
		change func(*Record)
		term   int64
		warned int
	}{
		{"open", func(*Record) {}, 3, 1},
		{"lost", func(r *Record) { r.Lost = true }, 3, 0},
		{"behind", func(r *Record) { r.TermBehind = true }, 3, 0},
		{"another incarnation", func(r *Record) { r.Incarnation = "tok-0" }, 3, 0},
		{"a term below", func(*Record) {}, 2, 0},
	} {
		e, ctl, api := applier(t)
		r := open
		c.change(&r)
		store(t, e, r)
		e.readInc, ctl.shv["auth_ready"] = "tok-1", 0
		api.term.Spec.Term, api.term.Status.Admission = c.term, "Open"
		if err := e.checkOpen(t.Context(), api.term.DeepCopy()); err != nil || len(api.warnings) != c.warned || (api.term.Status.Admission == "Closed") != (c.warned == 1) {
			t.Errorf("%s: checkOpen = %v, admission %s, warnings %q; want %d", c.name, err, api.term.Status.Admission, api.warnings, c.warned)
		}
	}
}

// The mark is written, and not as unreadClosed, although it cannot be read.
func TestRecordUnreadMarkNotRead(t *testing.T) {
	e, ctl, api := applier(t)
	_ = e.reconcile(t.Context())
	readable := unreadable(t, e)
	failOn(ctl, "htable.get tok unread", errors.New("ctl: i/o timeout"))
	for range 2 {
		_ = e.reconcile(t.Context())
	}
	ctl.hook = nil
	delete(ctl.fail, "htable.get")
	e = reopen(t, e, ctl)
	readable()
	for range 2 {
		_ = e.reconcile(t.Context())
	}
	if ctl.shv["auth_ready"] != 1 || api.term.Status.Admission != "Open" {
		t.Errorf("auth_ready %d, ControlTerm status %+v; want Kamailio open", ctl.shv["auth_ready"], api.term.Status)
	}
}

// Until a new executor can read the mark, it applies nothing. The mark then
// still says that a ControlTerm was behind the record.
func TestRecordUnreadMarkReadLater(t *testing.T) {
	e, ctl, _ := applier(t)
	ctl.tables["tok"]["unread"] = "open:2:2:uid-1:"
	errRead := errors.New("ctl: i/o timeout")
	failOn(ctl, "htable.get tok unread", errRead)
	if err := e.Apply(t.Context(), 7); !errors.Is(err, errRead) || len(ctl.writes()) != 0 {
		t.Errorf("Apply: %v, writes %q; want %v and none", err, ctl.writes(), errRead)
	}
	ctl.hook = nil
	delete(ctl.fail, "htable.get")
	_ = e.reconcile(t.Context())
	if r, err := e.Load(); err != nil || !r.TermBehind || r.BehindTerm != 2 || ctl.shv["auth_ready"] != 0 {
		t.Errorf("record %+v, %v, auth_ready %d; want it behind at term 2 and Kamailio closed", r, err, ctl.shv["auth_ready"])
	}
}

// A new executor that can read neither the record nor the mark leaves the
// mark, which holds a ControlTerm behind the record, as it is.
func TestRecordUnreadMarkKept(t *testing.T) {
	e, ctl, api := applier(t)
	const mark = "open:2:2:uid-1:"
	ctl.tables["tok"]["unread"] = mark
	api.term.Spec.Term = 4
	readable := unreadable(t, e)
	failOn(ctl, "htable.get tok unread", errors.New("ctl: i/o timeout"))
	_ = e.reconcile(t.Context())
	ctl.hook = nil
	delete(ctl.fail, "htable.get")
	if got := ctl.tables["tok"]["unread"]; got != mark {
		t.Errorf("mark %q after it was not read, want %q", got, mark)
	}
	readable()
	for range 2 {
		_ = e.reconcile(t.Context())
	}
	if r, err := e.Load(); err != nil || !r.TermBehind || r.BehindTerm != 2 || ctl.shv["auth_ready"] != 0 {
		t.Errorf("record %+v, %v, auth_ready %d; want it behind at term 2 and Kamailio closed", r, err, ctl.shv["auth_ready"])
	}
}

// A ControlTerm that was behind the record while it could not be read needs a
// recovery, also once its term is higher, under another executor, and if
// Kamailio was closed before the read error.
func TestRecordUnreadTermBack(t *testing.T) {
	below, other := controlTerm("uid-1", 2), controlTerm("uid-2", 3)
	for _, behind := range []v1alpha1.ControlTerm{below, other} {
		behind.Spec.Recovery = v1alpha1.Recovery{UID: string(behind.UID), Term: 2, Nonce: "n-0"}
		for _, closed := range []bool{false, true} {
			for _, restarted := range []bool{false, true} {
				e, ctl, api := applier(t)
				if closed {
					ctl.shv["auth_ready"] = 0
					store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Closed: true})
				}
				readable := unreadable(t, e)
				again := behind
				again.Spec.Term = 4
				for _, ct := range []v1alpha1.ControlTerm{api.term, behind, api.term, again} {
					api.term = ct
					_ = e.reconcile(t.Context())
					if restarted {
						e = reopen(t, e, ctl)
					}
				}
				readable()
				for range 2 {
					_ = e.reconcile(t.Context())
				}
				if r, err := e.Load(); err != nil || !r.TermBehind || r.BehindTerm != behind.Spec.Term || r.OldNonce != "n-0" || ctl.shv["auth_ready"] != 0 {
					t.Errorf("%s at term %d, closed before %t, executor restarted %t: record %+v, %v, auth_ready %d; want it behind and Kamailio closed",
						behind.UID, behind.Spec.Term, closed, restarted, r, err, ctl.shv["auth_ready"])
				}
				api.term.Spec.Term, api.term.Spec.Recovery = 5, v1alpha1.Recovery{UID: string(behind.UID), Term: 4, Nonce: "n-1"}
				api.set.Spec.Term, api.set.Spec.Revision = 5, 5
				if err := e.reconcile(t.Context()); err != nil || ctl.shv["auth_ready"] != 1 || api.term.Status.Admission != "Open" {
					t.Errorf("%s at term %d, closed before %t, executor restarted %t, recovered: reconcile = %v, auth_ready %d, ControlTerm status %+v; want Kamailio open",
						behind.UID, behind.Spec.Term, closed, restarted, err, ctl.shv["auth_ready"], api.term.Status)
				}
			}
		}
	}
}

// A ControlTerm that was not behind the record does not count once the
// executor commits to a higher term, also for the next executor.
func TestRecordUnreadTermRaised(t *testing.T) {
	for _, closed := range []bool{false, true} {
		e, ctl, api := applier(t)
		if closed {
			ctl.shv["auth_ready"] = 0
			store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Closed: true})
		}
		readable := unreadable(t, e)
		_ = e.reconcile(t.Context())
		readable()
		api.term.Spec.Term, api.set.Spec.Term, api.set.Spec.Revision = 4, 4, 5
		if err := e.Fence(t.Context()); err != nil {
			t.Fatal(err)
		}
		e = reopen(t, e, ctl)
		if err := e.reconcile(t.Context()); err != nil || ctl.shv["auth_ready"] != 1 {
			t.Errorf("closed before %t: reconcile = %v, auth_ready %d; want Kamailio open", closed, err, ctl.shv["auth_ready"])
		}
	}
}

// A ControlTerm found behind the record counts after another read error too,
// if the API was away and the record does not say so yet.
func TestRecordUnreadAgain(t *testing.T) {
	e, ctl, api := applier(t)
	readable := unreadable(t, e)
	name := api.term.Name
	api.term.Spec.Term = 2
	_ = e.reconcile(t.Context())
	api.term.Name = "away"
	readable()
	_ = e.reconcile(t.Context())
	readable = unreadable(t, e)
	_ = e.reconcile(t.Context())
	api.term.Name, api.term.Spec.Term = name, 4
	e = reopen(t, e, ctl)
	readable()
	for range 2 {
		_ = e.reconcile(t.Context())
	}
	if r, err := e.Load(); err != nil || !r.TermBehind || r.BehindTerm != 2 || ctl.shv["auth_ready"] != 0 {
		t.Errorf("record %+v, %v, auth_ready %d; want it behind since term 2 and Kamailio closed", r, err, ctl.shv["auth_ready"])
	}
}

// Once the record is read, it says that a ControlTerm was behind it, also if
// the ControlTerm is away or the executor ends as it starts a new incarnation.
func TestRecordUnreadBehindSaved(t *testing.T) {
	for _, away := range []bool{true, false} {
		e, ctl, api := applier(t)
		readable := unreadable(t, e)
		name := api.term.Name
		api.term.Spec.Term, api.term.Spec.Recovery.Nonce = 2, "n-0"
		_ = e.reconcile(t.Context())
		readable()
		if away {
			api.term.Name = "away"
			_ = e.reconcile(t.Context())
			restart(ctl)
		} else {
			restart(ctl)
			onCall(ctl, "htable.sets tok boot", func() { panic(killed{}) })
			if !tickKilled(t, e) {
				t.Fatal("the tick wrote no boot")
			}
			ctl.hook = nil
		}
		e = reopen(t, e, ctl)
		api.term.Name, api.term.Spec.Term = name, 4
		for range 2 {
			_ = e.reconcile(t.Context())
		}
		if r, err := e.Load(); err != nil || !r.TermBehind || r.BehindTerm != 2 || r.OldNonce != "n-0" || ctl.shv["auth_ready"] != 0 {
			t.Errorf("away %t: record %+v, %v, auth_ready %d; want it behind since term 2 and Kamailio closed", away, r, err, ctl.shv["auth_ready"])
		}
	}
}

// A record that could not be saved as behind does not say so to the caller,
// which then saves it.
func TestJudgeLowestNotSaved(t *testing.T) {
	e, _, api := applier(t)
	r, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(e.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(e.dir, 0o700) }()
	api.term.Spec.Term = 2
	e.lowest = &api.term
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.judgeLowest(t.Context(), &r); err != nil || r.TermBehind || e.behind != &api.term {
		t.Errorf("judgeLowest = %v, record %+v, behind %v; want the record as it was and the ControlTerm kept", err, r, e.behind)
	}
}

// A read error does not change the term and the nonce that Kamailio was closed
// at for a ControlTerm behind the record, also if only the record has them.
func TestRecordUnreadBehindFirst(t *testing.T) {
	for _, saved := range []bool{true, false} {
		e, ctl, api := applier(t)
		if !saved {
			if err := os.Chmod(e.dir, 0o500); err != nil {
				t.Fatal(err)
			}
		}
		api.term.Spec.Term = 2
		_ = e.reconcile(t.Context())
		if saved {
			e = reopen(t, e, ctl)
		}
		readable := unreadable(t, e)
		api.term.Spec.Term, api.term.Spec.Recovery = 1, v1alpha1.Recovery{UID: "uid-1", Term: 1, Nonce: "n-1"}
		_ = e.reconcile(t.Context())
		readable()
		if err := os.Chmod(e.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = e.reconcile(t.Context())
		if r, err := e.Load(); err != nil || r.BehindTerm != 2 || r.OldNonce != "" {
			t.Errorf("saved %t: record %+v, %v; want it behind since term 2, without a nonce", saved, r, err)
		}
	}
}

// A recovery waits for a record that cannot be read at the executor's first
// read, and keeps its relays, also of one that an earlier executor marked lost.
func TestRecordUnreadRecovery(t *testing.T) {
	for _, marked := range []bool{false, true} {
		e, ctl, api := applier(t)
		store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-0", Unmarked: []string{"claim-1:" + epoch}})
		api.epochErr = errors.New("etcdserver: request timed out")
		if marked {
			_ = e.reconcile(t.Context())
			e = reopen(t, e, ctl)
		}
		readable := unreadable(t, e)
		if err := e.Recover(t.Context()); !errors.Is(err, fs.ErrPermission) || errors.Is(err, ErrRecordLost) {
			t.Errorf("marked lost %t: Recover = %v, want the read error", marked, err)
		}
		readable()
		if r, err := e.Load(); err != nil || r.Lost != marked || !slices.Contains(r.Unmarked, "claim-1:"+epoch) {
			t.Errorf("marked lost %t: record %+v, %v; want it as it was", marked, r, err)
		}
		_ = e.reconcile(t.Context())
		api.term.Spec.Term, api.term.Spec.Recovery = 4, v1alpha1.Recovery{UID: "uid-1", Term: 3, Nonce: "n-1"}
		if err := e.Recover(t.Context()); err != nil {
			t.Fatal(err)
		}
		if r, err := e.Load(); err != nil || r.Term != 4 || !slices.Contains(r.Unmarked, "claim-1:"+epoch) {
			t.Errorf("marked lost %t: after the recovery record %+v, %v; want term 4 and the relay", marked, r, err)
		}
	}
}

// A close that is not confirmed is said, and undone too once the record can be
// read. Until every set is applied, the record says that Kamailio is closed.
func TestRecordUnreadUnconfirmed(t *testing.T) {
	for _, method := range []string{"pv.shvSet", "pv.shvGet"} {
		e, ctl, api := applier(t)
		readable := unreadable(t, e)
		ctl.fail[method] = errors.New("ctl: connection refused")
		_ = e.reconcile(t.Context())
		if st := api.term.Status; st.Admission != "ClosedUnconfirmed" || !strings.HasPrefix(st.AdmissionReason, unreadReason) {
			t.Errorf("%s fails: ControlTerm status %+v, want ClosedUnconfirmed for the unread record", method, st)
		}
		delete(ctl.fail, method)
		readable()
		ctl.fail["rtpengine.show"] = errors.New("ctl: i/o timeout")
		_ = e.reconcile(t.Context())
		if r, err := e.Load(); err != nil || !r.Closed {
			t.Errorf("%s failed: record %+v, %v; want it closed", method, r, err)
		}
		delete(ctl.fail, "rtpengine.show")
		if err := e.reconcile(t.Context()); err != nil || ctl.shv["auth_ready"] != 1 || api.term.Status.Admission != "Open" {
			t.Errorf("%s failed, once read: reconcile = %v, auth_ready %d, ControlTerm status %+v; want Kamailio open", method, err, ctl.shv["auth_ready"], api.term.Status)
		}
	}
}

// A Kamailio that restarted before the read error starts closed, and the
// ControlTerm says so.
func TestRecordUnreadAfterRestart(t *testing.T) {
	e, ctl, api := applier(t)
	api.term.Status.Admission = "Open"
	restart(ctl)
	unreadable(t, e)
	_ = e.reconcile(t.Context())
	if st := api.term.Status; st.Admission != "Closed" || !strings.HasPrefix(st.AdmissionReason, unreadReason) {
		t.Errorf("ControlTerm status %+v, want Closed for the unread record", st)
	}
}

// A Kamailio closed for a ControlTerm behind the record stays closed after a
// read error, also when the record does not say so and after a read error
// before that.
func TestRecordUnreadBehind(t *testing.T) {
	for _, before := range []bool{false, true} {
		for _, reopened := range []bool{false, true} {
			e, ctl, api := applier(t)
			if before {
				readable := unreadable(t, e)
				_ = e.reconcile(t.Context())
				readable()
			}
			if err := os.Chmod(e.dir, 0o500); err != nil {
				t.Fatal(err)
			}
			api.term.Spec.Term = 2
			_ = e.reconcile(t.Context())
			if err := os.Chmod(e.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if reopened {
				e = reopen(t, e, ctl)
			}
			want, name := api.term.Status.AdmissionReason, api.term.Name
			api.term.Spec.Term = 4
			readable := unreadable(t, e)
			if before {
				// The mark then has no term.
				api.term.Name = "away"
			}
			_ = e.reconcile(t.Context())
			api.term.Name = name
			if reopened {
				e = reopen(t, e, ctl)
			}
			readable()
			for range 2 {
				_ = e.reconcile(t.Context())
			}
			if st := api.term.Status; ctl.shv["auth_ready"] != 0 || st.Admission != "Closed" || st.AdmissionReason != want {
				t.Errorf("unread before %t, executor restarted %t: auth_ready %d, ControlTerm status %+v; want 0 and %q", before, reopened, ctl.shv["auth_ready"], st, want)
			}
		}
	}
}

// A ControlTerm seen without the fenceAck of the committed term only while the
// record cannot be read needs a recovery, also once its term is higher.
func TestRecordUnreadAckBack(t *testing.T) {
	for _, seen := range []bool{false, true} { // with the fenceAck first
		for _, restarted := range []bool{false, true} {
			e, ctl, api, _ := fencer(t)
			back := api.term
			back.Status.FenceAck.Incarnation = "tok-1"
			if err := e.reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			readable := unreadable(t, e)
			if seen {
				_ = e.reconcile(t.Context())
			}
			for _, ct := range []struct{ term, ack int64 }{{3, 2}, {4, 1}} {
				back.Spec.Term, back.Status.FenceAck.Term = ct.term, ct.ack
				api.term = back
				_ = e.reconcile(t.Context())
				if restarted {
					e = reopen(t, e, ctl)
				}
			}
			readable()
			_ = e.reconcile(t.Context())
			if r, err := e.Load(); err != nil || !r.TermBehind || r.BehindTerm != 3 || ctl.shv["auth_ready"] != 0 {
				t.Errorf("seen before %t, executor restarted %t: record %+v, %v, auth_ready %d; want it behind at 3 and Kamailio closed", seen, restarted, r, err, ctl.shv["auth_ready"])
			}
		}
	}
}

// A ControlTerm that keeps its fenceAck is not behind the record once that can
// be read, also for the next executor.
func TestRecordUnreadAckKept(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		e, ctl, api, _ := fencer(t)
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		readable := unreadable(t, e)
		_ = e.reconcile(t.Context())
		if restarted {
			e = reopen(t, e, ctl)
		}
		readable()
		for range 2 {
			_ = e.reconcile(t.Context())
		}
		if r, err := e.Load(); err != nil || !r.Acked || r.TermBehind || ctl.shv["auth_ready"] != 1 {
			t.Errorf("executor restarted %t: record %+v, %v, auth_ready %d, ControlTerm status %+v; want Kamailio open", restarted, r, err, ctl.shv["auth_ready"], api.term.Status)
		}
	}
}

// A mark that cannot be read stays as it is: its term may be lower than the
// one the executor knows.
func TestUnreadMarkNotOverwritten(t *testing.T) {
	e, ctl, _ := applier(t)
	mark := unreadOpen + "2:2:uid-1:"
	ctl.tables["tok"]["unread"] = mark
	failOn(ctl, "htable.get tok unread", errors.New("ctl: i/o timeout"))
	if err := e.closeUnread(t.Context(), "tok-1", errors.New("input/output error")); err == nil {
		t.Error("no error")
	}
	if got := ctl.tables["tok"]["unread"]; got != mark {
		t.Errorf("mark %q, want %q", got, mark)
	}
}

// The mark names a ControlTerm that was found behind and is not saved yet.
func TestUnreadMarkBehind(t *testing.T) {
	e, ctl, _ := applier(t)
	ct := controlTerm("uid-1", 2)
	e.behind = &ct
	_ = e.closeUnread(t.Context(), "tok-1", errors.New("input/output error"))
	if got, want := ctl.tables["tok"]["unread"], unreadOpen+"2:0:uid-1:"; got != want {
		t.Errorf("mark %q, want %q", got, want)
	}
}
