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
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	dto "github.com/prometheus/client_model/go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// restart empties ctl's tables and sets auth_ready to 0, as a restart of
// Kamailio does.
func restart(ctl *fakeCtl) {
	// Kamailio loads the sets of its database at its start.
	db := ctl.db
	*ctl = *newCtl()
	ctl.db, ctl.nodes = db, slices.Clone(db.rows)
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

// restarted returns applier's executor, fenced in incarnation tok-1, after
// its set 7 became a candidate and Kamailio restarted, with set-8 of term
// 2, which it refuses.
func restarted(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
	t.Helper()
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	api.sets["set-8"] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-8"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 8, Member: "udp:10.0.0.2:2223", Revision: 1, Term: 2}}
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	api.term.Status.FenceAck = v1alpha1.FenceAck{Term: 3, Incarnation: "tok-1", Time: "2026-12-12T00:00:00Z"}
	restart(ctl)
	return e, ctl, api
}

// reopening returns restarted's executor, fenced in Kamailio's new
// incarnation, with set 7 pending and refused by Apply.
func reopening(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
	t.Helper()
	e, ctl, api := restarted(t)
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	onCall(ctl, "htable.sets cand sets", func() { ctl.fail["htable.get"] = errors.New("ctl: i/o timeout") })
	_ = e.Reopen(t.Context())
	ctl.hook = nil
	delete(ctl.fail, "htable.get")
	api.epochs[0].Status.Node.EvidenceRequest = nonce
	if r, _ := e.Load(); !r.Closed || !r.Sets[7].Pending || ctl.tables["cand"]["sets"] != "7" {
		t.Fatalf("record %+v, cand %q; want it closed and set 7 pending", r, ctl.tables["cand"])
	}
	return e, ctl, api
}

// The relays of the calls that a restarted Kamailio restored are marked. A
// new incarnation waits for the list of the calls, and says so once. A list
// refused for its size is the exception, which a Warning Event names.
func TestNewIncarnationRestored(t *testing.T) {
	e, ctl, api := applier(t)
	api.epochs[0].Status.Node.Phase = "Draining"
	delete(api.sets, "set-7")
	restart(ctl)
	restored := []binrpc.Value{dialog(4, "dra", call(7))}
	ctl.reply["dlg.list"], ctl.fail["dlg.list"] = restored, errors.New("ctl: i/o timeout")
	for range 2 {
		_ = e.reconcile(t.Context())
	}
	if r, err := e.Load(); err != nil || r.Incarnation != "tok-1" || api.term.Status.Admission != "Closed" || !slices.Equal(api.warnings, []string{"CallsUnread"}) {
		t.Errorf("no list: record %+v, %v, ControlTerm status %+v, warnings %q; want the last incarnation's, Closed and one CallsUnread", r, err, api.term.Status, api.warnings)
	}
	delete(ctl.fail, "dlg.list")
	if _ = e.reconcile(t.Context()); !api.epochs[0].Status.Kamailio.Candidate {
		t.Errorf("status.kamailio %+v, want it marked", api.epochs[0].Status.Kamailio)
	}

	restart(ctl)
	ctl.reply["dlg.list"] = slices.Repeat(restored, maxDialogs+1)
	api.warnings = nil
	for range 2 {
		_ = e.reconcile(t.Context())
	}
	if ctl.tables["tok"]["boot"] == "" || !slices.Equal(api.warnings, []string{"TooManyDialogs"}) {
		t.Errorf("too many calls: boot %q, warnings %q; want a new incarnation and one TooManyDialogs", ctl.tables["tok"]["boot"], api.warnings)
	}
}

// checkReopened fails unless err is nil and Kamailio is open without set 7.
func checkReopened(t *testing.T, ctl *fakeCtl, err error) {
	t.Helper()
	if c := ctl.tables["cand"]; err != nil || ctl.shv["auth_ready"] != 1 || c["sets"] != "" || strings.Contains(c["7"], ":1:") {
		t.Errorf("Reopen: %v, auth_ready %d, cand %q; want it open without set 7", err, ctl.shv["auth_ready"], c)
	}
}

// Reopen does not open Kamailio when a withdrawal fails.
func TestReopenWaitsForWithdrawal(t *testing.T) {
	for name, c := range map[string]func(*fakeCtl, *fakeAPI){
		"refused candidate": func(*fakeCtl, *fakeAPI) {},
		"not shown":         func(ctl *fakeCtl, _ *fakeAPI) { ctl.reply["rtpengine.show"] = nil },
		"another term":      func(_ *fakeCtl, api *fakeAPI) { api.term.Spec.Term++ },
	} {
		t.Run(name, func(t *testing.T) {
			e, ctl, api := reopening(t)
			c(ctl, api)
			if err := e.Fence(t.Context()); err != nil {
				t.Fatal(err)
			}
			// The writes of the token go through.
			ctl.hook = func() {
				delete(ctl.fail, "htable.sets")
				if strings.HasPrefix(ctl.calls[len(ctl.calls)-1], "htable.sets cand ") {
					ctl.fail["htable.sets"] = errors.New("ctl: i/o timeout")
				}
			}
			if err := e.Reopen(t.Context()); err == nil || ctl.shv["auth_ready"] != 0 {
				t.Errorf("Reopen: %v, auth_ready %d; want an error and Kamailio closed", err, ctl.shv["auth_ready"])
			}
			ctl.hook = nil
			delete(ctl.fail, "htable.sets")
			checkReopened(t, ctl, e.Reopen(t.Context()))
		})
	}
}

// Reopen withdraws each pending set, with the revision of its record: 7,
// which Apply refuses as a candidate, 8, whose SetAuthority is older, and
// 9, which has none.
func TestReopenWithdrawsEachSet(t *testing.T) {
	e, ctl, _ := reopening(t)
	r, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	r.Sets[8], r.Sets[9] = r.Sets[7], r.Sets[7]
	store(t, e, r)
	cand := ctl.tables["cand"]
	cand["8"], cand["9"], cand["sets"] = cand["7"], cand["7"], "7:8:9"
	checkReopened(t, ctl, e.Reopen(t.Context()))
	for _, id := range []string{"7", "8", "9"} {
		if want := "4:0:claim-1:" + epoch; cand[id] != want {
			t.Errorf("cand %s is %q, want %q", id, cand[id], want)
		}
	}
}

// Reopen withdraws a set that was applied before the term rose. The new
// term's revision makes it a candidate again.
func TestReopenOlderTerm(t *testing.T) {
	e, ctl, api := restarted(t)
	if err := errors.Join(e.Fence(t.Context()), e.Apply(t.Context(), 7)); err != nil {
		t.Fatal(err)
	}
	if c := ctl.tables["cand"]["sets"]; c != "7" || ctl.shv["auth_ready"] != 0 {
		t.Fatalf("cand sets %q, auth_ready %d; want set 7 applied and Kamailio closed", c, ctl.shv["auth_ready"])
	}
	api.term.Spec.Term++
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctl.fail["htable.sets"] = errors.New("ctl: i/o timeout")
	err := e.Reopen(t.Context())
	if r, lerr := e.Load(); err == nil || ctl.shv["auth_ready"] != 0 || lerr != nil || !r.Sets[7].Pending {
		t.Errorf("Reopen: %v, auth_ready %d, record %+v, %v; want an error, Kamailio closed and set 7 pending", err, ctl.shv["auth_ready"], r, lerr)
	}
	delete(ctl.fail, "htable.sets")
	checkReopened(t, ctl, e.Reopen(t.Context()))
	api.set.Spec.Term, api.set.Spec.Revision = 4, 5
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if c, want := ctl.tables["cand"], "5:1:claim-1:"+epoch; c["sets"] != "7" || c["7"] != want {
		t.Errorf("cand %q, want set 7 at %q", c, want)
	}
}

// A revision that is pending when Reopen opens Kamailio is applied in full
// later, with the end of its calls.
func TestReopenKeepsPending(t *testing.T) {
	e, ctl, api := reopening(t)
	s := &api.set.Spec
	s.Revision, s.Candidate, s.Drained, s.EndCalls = 5, false, true, 1
	api.epochs[0].Status.Node.Phase = "DrainComplete"
	ctl.fail["htable.sets"] = errors.New("ctl: i/o timeout")
	_ = e.Reopen(t.Context())
	delete(ctl.fail, "htable.sets")
	ctl.reply["rtpengine.show"] = nil
	checkReopened(t, ctl, e.Reopen(t.Context()))
	delete(ctl.reply, "rtpengine.show")
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	checkEnd(t, api, "Done", "")
}

func TestReopen(t *testing.T) {
	e, ctl, api := restarted(t)
	if err := e.Reopen(t.Context()); err == nil || ctl.shv["auth_ready"] != 0 {
		t.Errorf("Reopen before the fence: %v, auth_ready %d; want it closed", err, ctl.shv["auth_ready"])
	}
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, _ := e.Load()
	if a := api.term.Status.FenceAck; a.Term != 3 || a.Incarnation != r.Incarnation || api.term.Status.Incarnation != r.Incarnation {
		t.Errorf("ControlTerm status %+v, want a fenceAck of term 3 and incarnation %s", api.term.Status, r.Incarnation)
	}
	ctl.calls = nil
	if err := e.Reopen(t.Context()); err != nil {
		t.Fatal(err)
	}
	w := ctl.writes()
	if n := len(w); n < 2 || w[n-2] != "htable.sets tok token "+r.Incarnation || w[n-1] != "pv.shvSet auth_ready int 1" {
		t.Errorf("writes %q; want the token, then auth_ready 1 last", w)
	}
	if _, ok := ctl.tables["cand"]["8"]; ok || ctl.tables["cand"]["sets"] != "7" || ctl.shv["auth_ready"] != 1 {
		t.Errorf("tables %q, auth_ready %d; want set 7 alone a candidate, open", ctl.tables, ctl.shv["auth_ready"])
	}
	if r, err := e.Load(); err != nil || r.Closed || api.term.Status.Admission != "Open" || !slices.Equal(api.notes, []string{"Opened"}) {
		t.Errorf("record %+v, %v, ControlTerm status %+v, notes %q; want open", r, err, api.term.Status, api.notes)
	}
	// Set 8 is of an older term.
	if got, want := api.term.Status.AdmissionReason, "1 of 2 sets are applied in incarnation "+r.Incarnation; got != want {
		t.Errorf("admissionReason %q, want %q", got, want)
	}
	// Once open, Reopen does nothing.
	ctl.calls = nil
	if err := e.Reopen(t.Context()); err != nil || len(ctl.writes()) != 0 {
		t.Errorf("Reopen again: %v, writes %q; want none", err, ctl.writes())
	}
}

// The time from auth_ready 0 to Kamailio opening again is observed once
// for each time it opens, from the first 0 since it was last open.
func TestNewCallRecoverySeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hist := func() (uint64, float64) {
			var m dto.Metric
			if err := metrics.NewCallRecoverySeconds.Write(&m); err != nil {
				t.Fatal(err)
			}
			return m.GetHistogram().GetSampleCount(), m.GetHistogram().GetSampleSum()
		}
		e, ctl, _ := restarted(t)
		n0, sum0 := hist()
		step := func(f func(context.Context) error) {
			t.Helper()
			if err := f(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		apply := func(ctx context.Context) error { return e.Apply(ctx, 7) }
		// Closed for 30 s, with a second restart 10 s in.
		step(apply)
		time.Sleep(10 * time.Second)
		restart(ctl)
		step(apply)
		time.Sleep(20 * time.Second)
		step(e.Fence)
		step(e.Reopen)
		step(e.Reopen)
		// Open for 100 s, then closed for 5 s.
		time.Sleep(100 * time.Second)
		restart(ctl)
		step(apply)
		time.Sleep(5 * time.Second)
		step(e.Fence)
		step(e.Reopen)
		// The other tests' observations make the sum inexact.
		if n, sum := hist(); n-n0 != 2 || math.Abs(sum-sum0-35) > 1e-6 {
			t.Errorf("%d observations of %v s in all, want 2 of 35 s", n-n0, sum-sum0)
		}
	})
}

// The ControlTerm says Closed from a restart until Kamailio opens again.
func TestRestartClosesAdmission(t *testing.T) {
	e, ctl, api := restarted(t)
	for i := range 2 {
		if err := errors.Join(e.Fence(t.Context()), e.Reopen(t.Context())); err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		r, _ := e.Load()
		if st := api.term.Status; st.Admission != "Open" || !strings.Contains(st.AdmissionReason, r.Incarnation) {
			t.Errorf("open %d: ControlTerm status %+v; want Open in incarnation %s", i, st, r.Incarnation)
		}
		restart(ctl)
		if err := e.Fence(t.Context()); err != nil {
			t.Fatal(err)
		}
		n, _ := e.Load()
		if st := api.term.Status; n.Incarnation == r.Incarnation || st.Admission != "Closed" || !strings.Contains(st.AdmissionReason, n.Incarnation) {
			t.Errorf("restart %d: ControlTerm status %+v; want Closed in incarnation %s", i, st, n.Incarnation)
		}
	}
}

var errDenied = errors.New("controlterms/status is forbidden")

// statusDenied fails each update of the ControlTerm's status.
type statusDenied struct{ fakeTerms }

func (statusDenied) UpdateStatus(context.Context, *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	return nil, errDenied
}

// A failed write of Open is tried again by the next Reopen.
func TestReopenAdmissionNotWritten(t *testing.T) {
	e, _, api := restarted(t)
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.kube.ControlTerms = statusDenied{fakeTerms{api}}
	if err := e.Reopen(t.Context()); !errors.Is(err, errDenied) {
		t.Errorf("Reopen: %v, want %v", err, errDenied)
	}
	e.kube.ControlTerms = fakeTerms{api}
	if err := e.Reopen(t.Context()); err != nil || api.term.Status.Admission != "Open" || !slices.Equal(api.notes, []string{"Opened"}) {
		t.Errorf("Reopen again: %v, ControlTerm status %+v, notes %q; want Open", err, api.term.Status, api.notes)
	}
}

// Without Closed on the ControlTerm, the incarnation starts again.
func TestRestartAdmissionNotWritten(t *testing.T) {
	e, ctl, api := applier(t)
	restart(ctl)
	e.kube.ControlTerms = statusDenied{fakeTerms{api}}
	if err := e.Apply(t.Context(), 7); !errors.Is(err, errDenied) {
		t.Errorf("Apply: %v, want %v", err, errDenied)
	}
	if tok := ctl.tables["tok"]; len(tok) != 0 || ctl.shv["auth_ready"] != 0 {
		t.Errorf("tok %q, auth_ready %d; want no boot, closed", tok, ctl.shv["auth_ready"])
	}
	// The probe reads the record, and Kamailio is closed.
	if r, err := e.Load(); err != nil || r.Incarnation != "tok-1" || !r.Closed {
		t.Errorf("record %+v, %v; want incarnation tok-1 kept, closed", r, err)
	}
}

// A new record is not saved before Closed is written: the next tick starts it
// anew, at the ControlTerm's term by then.
func TestNewRecordAdmissionNotWritten(t *testing.T) {
	e, ctl, api := applier(t)
	restart(ctl)
	if err := os.Remove(filepath.Join(e.dir, recordFile)); err != nil {
		t.Fatal(err)
	}
	e.kube.ControlTerms = statusDenied{fakeTerms{api}}
	if err := e.Apply(t.Context(), 7); !errors.Is(err, errDenied) {
		t.Errorf("Apply: %v, want %v", err, errDenied)
	}
	if r, err := e.Load(); !errors.Is(err, ErrRecordLost) {
		t.Errorf("record %+v, %v; want none", r, err)
	}
}

// A tick that cannot save the record as closed says so also when it cannot
// write the ControlTerm's status.
func TestRestartNotSavedOrWritten(t *testing.T) {
	e, ctl, api := applier(t)
	e.kube.ControlTerms = statusDenied{fakeTerms{api}}
	if err := os.Chmod(e.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.dir, 0o700) })
	for _, gate := range []error{nil, errors.New("ctl: connection refused")} {
		restart(ctl)
		ctl.fail["pv.shvSet"] = gate
		if err := e.Apply(t.Context(), 7); !errors.Is(err, fs.ErrPermission) || !errors.Is(err, errDenied) {
			t.Errorf("Apply with auth_ready's write %v: %v, want %v and %v", gate, err, fs.ErrPermission, errDenied)
		}
	}
}

// countedStatus counts the updates of the ControlTerm's status.
type countedStatus struct {
	fakeTerms
	n *int
}

func (c countedStatus) UpdateStatus(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	*c.n++
	return c.fakeTerms.UpdateStatus(ctx, ct)
}

// Without auth_ready 0 confirmed, a restarted Kamailio's ControlTerm says
// ClosedUnconfirmed, not the last incarnation's Open, in one write however
// many ticks the ctl fails.
func TestRestartGateNotSet(t *testing.T) {
	e, ctl, api := applier(t)
	api.term.Status.Admission = "Open"
	writes := 0
	e.kube.ControlTerms = countedStatus{fakeTerms{api}, &writes}
	restart(ctl)
	ctl.fail["pv.shvSet"] = errors.New("ctl: connection refused")
	for i := range 2 {
		if err := e.Apply(t.Context(), 7); err == nil {
			t.Errorf("Apply %d with auth_ready not set: no error", i)
		}
	}
	if st := api.term.Status; st.Admission != "ClosedUnconfirmed" || writes != 1 || len(ctl.tables["tok"]) != 0 {
		t.Errorf("ControlTerm status %+v in %d writes, tok %q; want ClosedUnconfirmed in one write, no boot", st, writes, ctl.tables["tok"])
	}
}

// failedStatus fails the first fail UpdateStatus calls with err.
type failedStatus struct {
	fakeTerms
	fail *int
	err  error
}

func (f failedStatus) UpdateStatus(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	if *f.fail > 0 {
		*f.fail--
		return nil, f.err
	}
	return f.fakeTerms.UpdateStatus(ctx, ct)
}

// A ClosedUnconfirmed that cannot be written is tried again at the next
// tick, and the tick's error names the failed write.
func TestRestartGateNotSetWriteFails(t *testing.T) {
	e, ctl, api := applier(t)
	api.term.Status.Admission = "Open"
	fail := 1
	e.kube.ControlTerms = failedStatus{fakeTerms{api}, &fail, errors.New("apiserver: etcdserver: request timed out")}
	restart(ctl)
	ctl.fail["pv.shvSet"] = errors.New("ctl: connection refused")
	if err := e.Apply(t.Context(), 7); err == nil || !strings.Contains(err.Error(), "request timed out") || api.term.Status.Admission != "Open" {
		t.Errorf("first tick: %v, admission %s; want the failed write named, still Open", err, api.term.Status.Admission)
	}
	if err := e.Apply(t.Context(), 7); err == nil || api.term.Status.Admission != "ClosedUnconfirmed" {
		t.Errorf("second tick: %v, admission %s; want an error and ClosedUnconfirmed", err, api.term.Status.Admission)
	}
}

// hookedSets runs hook after it lists the SetAuthorities.
type hookedSets struct {
	fakeSets
	hook func()
}

func (s hookedSets) List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.SetAuthorityList, error) {
	defer s.hook()
	return s.fakeSets.List(ctx, opts)
}

func TestReopenStaysClosed(t *testing.T) {
	for name, fail := range map[string]func(*Executor, *fakeCtl, *fakeAPI){
		"read back lost": func(_ *Executor, c *fakeCtl, _ *fakeAPI) { c.lose = true },
		"counters fail": func(_ *Executor, c *fakeCtl, _ *fakeAPI) {
			c.fail["htable.seti"] = errors.New("ctl: connection refused")
		},
		"token not written": func(_ *Executor, c *fakeCtl, _ *fakeAPI) { failOn(c, "htable.sets tok token", errDB) },
		"set database down": func(_ *Executor, c *fakeCtl, a *fakeAPI) {
			c.db.down = true
			delete(a.sets, "set-8") // its Apply reads the rows
		},
		"fenceAck not written": func(e *Executor, _ *fakeCtl, a *fakeAPI) {
			a.term.Spec.Term = 4
			e.kube.ControlTerms = statusDenied{fakeTerms{a}}
			_ = e.Fence(t.Context())
			e.kube.ControlTerms = fakeTerms{a}
		},
		"newer term":               func(_ *Executor, _ *fakeCtl, a *fakeAPI) { a.term.Spec.Term = 4 },
		"Kamailio restarts before": func(_ *Executor, c *fakeCtl, _ *fakeAPI) { restart(c) },
		"Kamailio restarts while": func(e *Executor, c *fakeCtl, a *fakeAPI) {
			e.kube.SetAuthorities = hookedSets{fakeSets{a}, func() { restart(c) }}
		},
		"term raised while": func(e *Executor, _ *fakeCtl, a *fakeAPI) {
			e.kube.SetAuthorities = hookedSets{fakeSets{a}, func() { a.term.Spec.Term = 4 }}
		},
	} {
		e, ctl, api := restarted(t)
		if err := e.Fence(t.Context()); err != nil {
			t.Fatal(err)
		}
		fail(e, ctl, api)
		if err := e.Reopen(t.Context()); err == nil || ctl.shv["auth_ready"] != 0 || slices.Contains(ctl.writes(), "pv.shvSet auth_ready int 1") {
			t.Errorf("%s: Reopen %v, auth_ready %d, writes %q; want it closed", name, err, ctl.shv["auth_ready"], ctl.writes())
		}
		if r, err := e.Load(); err != nil || !r.Closed {
			t.Errorf("%s: record %+v, %v; want it closed", name, r, err)
		}
	}
}

// While auth_ready 1 does not read back, neither the record nor the
// ControlTerm says that Kamailio is open.
func TestReopenGateNotRead(t *testing.T) {
	e, ctl, api := restarted(t)
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	errRead := errors.New("ctl: i/o timeout")
	onCall(ctl, "pv.shvSet auth_ready int 1", func() { ctl.fail["pv.shvGet"] = errRead })
	err := e.Reopen(t.Context())
	if r, lerr := e.Load(); !errors.Is(err, errRead) || lerr != nil || !r.Closed || api.term.Status.Admission == "Open" {
		t.Errorf("Reopen: %v, record %+v, %v, ControlTerm status %+v; want %v and closed", err, r, lerr, api.term.Status, errRead)
	}
}

// Kamailio gets the token of a new incarnation under boot only after each
// step before it, so that the next tick starts the incarnation again.
func TestNewIncarnationNotStarted(t *testing.T) {
	errCall := errors.New("ctl: i/o timeout")
	for _, c := range []struct {
		name string
		fail func(*Executor, *fakeCtl)
		want error
	}{
		{"record not saved", func(e *Executor, _ *fakeCtl) { _ = os.Chmod(e.dir, 0o500) }, fs.ErrPermission},
		{"cand not flushed", func(_ *Executor, ctl *fakeCtl) { failOn(ctl, "htable.flush cand", errCall) }, errCall},
		{"token not deleted", func(_ *Executor, ctl *fakeCtl) { failOn(ctl, "htable.delete tok token", errCall) }, errCall},
		{"boot not written", func(_ *Executor, ctl *fakeCtl) { failOn(ctl, "htable.sets tok boot", errCall) }, errCall},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api := applier(t)
			api.set.Spec.Candidate = true
			restart(ctl)
			t.Cleanup(func() { _ = os.Chmod(e.dir, 0o700) })
			c.fail(e, ctl)
			if err := e.Apply(t.Context(), 7); !errors.Is(err, c.want) || ctl.tables["tok"]["boot"] != "" || ctl.tables["cand"]["7"] != "" {
				t.Errorf("Apply: %v, tables %q; want %v, no boot and no set in cand", err, ctl.tables, c.want)
			}
			_ = os.Chmod(e.dir, 0o700)
			ctl.hook = nil
			clear(ctl.fail)
			err := e.Apply(t.Context(), 7)
			if r, lerr := e.Load(); err != nil || lerr != nil || ctl.tables["tok"]["boot"] != r.Incarnation || ctl.tables["cand"]["sets"] != "7" {
				t.Errorf("Apply again: %v, record %+v, %v, tables %q; want set 7 applied in a new incarnation", err, r, lerr, ctl.tables)
			}
		})
	}
}

func TestReopenAfterCrash(t *testing.T) {
	e, ctl, api := restarted(t)
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The executor crashes after it applied set 7 again.
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	r, _ := e.Load()
	e = reopen(t, e, ctl)
	if err := e.Reopen(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, err := e.Load(); err != nil || n.Closed || n.Incarnation != r.Incarnation || ctl.tables["tok"]["token"] != r.Incarnation ||
		ctl.shv["auth_ready"] != 1 || api.set.Status.Incarnation != r.Incarnation {
		t.Errorf("record %+v, %v, tok %q, auth_ready %d; want incarnation %s open", n, err, ctl.tables["tok"], ctl.shv["auth_ready"], r.Incarnation)
	}
}

// A restart just before Reopen writes the token leaves the token in an
// empty Kamailio, which stays closed and is a new incarnation.
func TestReopenRestartBeforeToken(t *testing.T) {
	e, ctl, _ := restarted(t)
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, _ := e.Load()
	ctl.hook = func() {
		if strings.HasPrefix(ctl.calls[len(ctl.calls)-1], "htable.sets tok token") {
			restart(ctl)
		}
	}
	if err := e.Reopen(t.Context()); err == nil || ctl.shv["auth_ready"] != 0 {
		t.Errorf("Reopen: %v, auth_ready %d; want it closed", err, ctl.shv["auth_ready"])
	}
	if err := e.Apply(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	n, err := e.Load()
	if _, ok := ctl.tables["tok"]["token"]; err != nil || n.Incarnation == r.Incarnation || !n.Closed || ok || ctl.tables["cand"]["7"] == "" {
		t.Errorf("record %+v, %v, tables %q; want a new incarnation, closed, set 7 applied again", n, err, ctl.tables)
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

// Another ControlTerm read while Reopen applies the sets keeps Kamailio
// closed.
func TestReopenOtherControlTerm(t *testing.T) {
	e, ctl, api, _ := fencer(t)
	store(t, e, Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Closed: true})
	ctl.shv["auth_ready"] = 0
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	onCall(ctl, "htable.sets cand 7", func() { api.term = controlTerm("uid-2", 3) })
	if err := e.Reopen(t.Context()); err == nil || ctl.shv["auth_ready"] != 0 || api.term.UID != "uid-2" {
		t.Errorf("Reopen: %v, auth_ready %d, ControlTerm %s; want an error, 0, uid-2", err, ctl.shv["auth_ready"], api.term.UID)
	}
}

// A set that Apply writes as Kamailio restarts is no candidate of the new
// incarnation when its term is over.
func TestReopenRestartInApply(t *testing.T) {
	e, ctl, api := applier(t)
	api.set.Spec.Candidate = true
	ctl.hook = func() {
		if strings.HasPrefix(ctl.calls[len(ctl.calls)-1], "htable.sets cand") {
			ctl.hook = nil
			calls := ctl.calls
			restart(ctl)
			ctl.calls = calls
		}
	}
	if err := e.Apply(t.Context(), 7); err != nil || ctl.tables["cand"]["sets"] != "7" {
		t.Fatalf("Apply: %v, cand %q; want set 7 written after the restart", err, ctl.tables["cand"])
	}
	api.term.Spec.Term = 4
	// Until they are cleared, the incarnation does not start.
	ctl.fail["htable.flush"] = errors.New("ctl: i/o timeout")
	if err := e.Fence(t.Context()); !errors.Is(err, ctl.fail["htable.flush"]) || ctl.tables["tok"]["boot"] != "" {
		t.Errorf("Fence without htable.flush: %v, tok %q; want its error and no boot", err, ctl.tables["tok"])
	}
	clear(ctl.fail)
	checkReopened(t, ctl, errors.Join(e.Fence(t.Context()), e.Reopen(t.Context())))
}

// TestReopenBehind has Reopen find the ControlTerm behind the committed
// term, which keeps Kamailio closed.
func TestReopenBehind(t *testing.T) {
	for _, c := range []struct {
		name string
		mode os.FileMode // of the record's directory
		late bool        // the term changes after the list
	}{{"saved", 0o700, false}, {"not saved", 0o500, false}, {"after the list", 0o700, true}} {
		e, ctl, api := restarted(t)
		if err := e.Fence(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(e.dir, c.mode); err != nil {
			t.Fatal(err)
		}
		clear(api.sets)
		if c.late {
			e.kube.SetAuthorities = hookedSets{fakeSets{api}, func() { api.term.Spec.Term = 2 }}
		} else {
			api.term.Spec.Term = 2
		}
		_ = e.Reopen(t.Context())
		e.kube.SetAuthorities = fakeSets{api}
		// A new executor knows only what the record says.
		if c.mode == 0o700 {
			e = reopen(t, e, ctl)
		}
		api.term.Spec.Term = 3
		if err := e.Reopen(t.Context()); err == nil || ctl.shv["auth_ready"] != 0 {
			t.Errorf("%s: Reopen %v, auth_ready %d; want an error, 0", c.name, err, ctl.shv["auth_ready"])
		}
		if err := os.Chmod(e.dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// A new incarnation has each set to apply again.
func TestNewIncarnationEachSet(t *testing.T) {
	e, ctl, _ := applier(t)
	r := Record{Term: 3, TermUID: "uid-1", Incarnation: "tok-1", Sets: map[int32]Applied{}}
	for _, id := range []int32{7, 8, 9} {
		r.Sets[id] = Applied{Term: 3, Revision: 4, Content: "{}"}
	}
	store(t, e, r)
	restart(ctl)
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, err := e.Load()
	if err != nil || len(r.Sets) != 3 {
		t.Fatalf("record %+v, %v; want three sets", r, err)
	}
	for id, a := range r.Sets {
		if !a.Pending {
			t.Errorf("set %d: %+v; want it pending", id, a)
		}
	}
}
