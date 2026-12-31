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
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// A ctl that does not answer the incarnation read makes the ControlTerm
// say Unknown at the third failed tick, in one write, with the time of
// the first failure, and the ticks after read the ControlTerm no more;
// once it answers in the same incarnation, the ControlTerm says Open
// again, as the record does.
func TestCtlDownUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := applier(t)
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		api.term.Status.Admission, api.term.Status.AdmissionReason = "Open", "every set is applied"
		before := api.term.Status
		writes := 0
		e.kube.ControlTerms = countedStatus{fakeTerms{api}, &writes}
		down := time.Now().UTC().Format(time.RFC3339)
		ctl.fail["htable.get"] = errors.New("ctl: connection refused")
		for i := range 5 {
			gets := api.termGets
			_ = e.reconcile(t.Context())
			want := before.Admission
			if i >= 2 {
				want = "Unknown"
			}
			if got := api.term.Status.Admission; got != want {
				t.Fatalf("failed tick %d: admission %s, want %s", i+1, got, want)
			}
			if i > 2 && api.termGets != gets {
				t.Errorf("failed tick %d: %d gets of the ControlTerm while Unknown stands, want 0", i+1, api.termGets-gets)
			}
			time.Sleep(time.Second)
		}
		if why := api.term.Status.AdmissionReason; writes != 1 || !strings.Contains(why, "began to fail at "+down) {
			t.Errorf("%d writes, reason %q; want one, naming %s", writes, why, down)
		}
		delete(ctl.fail, "htable.get")
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		want := "the executor's record is open in incarnation tok-1"
		if st := api.term.Status; st.Admission != "Open" || st.AdmissionReason != want || writes != 2 {
			t.Errorf("ctl back: admission %s (%q) in %d writes, want Open (%q) in 2", st.Admission, st.AdmissionReason, writes, want)
		}
	})
}

// The reason gives the time of the first failed read, also when the reads
// after it take long.
func TestCtlDownUnknownSince(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := applier(t)
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		first := time.Now().UTC().Format(time.RFC3339)
		ctl.fail["htable.get"] = errors.New("ctl: i/o timeout")
		reads := 0
		onCall(ctl, "htable.get", func() {
			// Each read after the first waits out a timeout.
			if reads++; reads > 1 {
				time.Sleep(5 * time.Second)
			}
		})
		for range 3 {
			_ = e.reconcile(t.Context())
		}
		if why := api.term.Status.AdmissionReason; api.term.Status.Admission != "Unknown" || !strings.Contains(why, "at "+first+": ") {
			t.Errorf("admission %s, reason %q; want Unknown at %s", api.term.Status.Admission, why, first)
		}
	})
}

// The reason names the error, cut to what the CRD takes: 256 printable
// ASCII characters but " & < > \.
func TestCtlDownUnknownReason(t *testing.T) {
	const since = "the reads of Kamailio's incarnation began to fail at 2000-01-01T00:00:00Z: "
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"refused", errors.New("ctl: connection refused"), since + "ctl: connection refused"},
		{"fault", &binrpc.Fault{Code: 500, Message: "a \"b\" <c> & \\ é\x7f\n" + strings.Repeat("x", 300)},
			(since + "fault 500: a ?b? ?c? ? ? ???" + strings.Repeat("x", 300))[:256]},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e, ctl, api := applier(t)
				_ = e.reconcile(t.Context())
				ctl.fail["htable.get"] = c.err
				for range unknownTicks {
					_ = e.reconcile(t.Context())
				}
				if st := api.term.Status; st.Admission != "Unknown" || st.AdmissionReason != c.want {
					t.Errorf("admission %s (%q), want Unknown (%q)", st.Admission, st.AdmissionReason, c.want)
				}
			})
		})
	}
}

// After 10 s of failed reads one failed tick more is enough; a Kamailio
// that comes back as a new incarnation gets its own admission, not the
// old one's.
func TestCtlDownUnknownTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := applier(t)
		if err := e.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		before := api.term.Status
		ctl.fail["htable.get"] = errors.New("ctl: connection refused")
		_ = e.reconcile(t.Context())
		time.Sleep(unknownAfter)
		_ = e.reconcile(t.Context())
		if got := api.term.Status.Admission; got != "Unknown" {
			t.Fatalf("second failed tick 10 s on: admission %s, want Unknown", got)
		}
		restart(ctl)
		_ = e.reconcile(t.Context())
		if st := api.term.Status; st.Admission == "Unknown" || st.AdmissionReason == before.AdmissionReason {
			t.Errorf("a new incarnation: admission %s (%q), want its own, not the old incarnation's", st.Admission, st.AdmissionReason)
		}
	})
}

// ctlDown runs a tick, then fails the incarnation reads for unknownTicks
// ticks and wants Unknown after them.
func ctlDown(t *testing.T, e *Executor, ctl *fakeCtl, api *fakeAPI) {
	t.Helper()
	_ = e.reconcile(t.Context())
	ctl.fail["htable.get"] = errors.New("ctl: connection refused")
	for range unknownTicks {
		_ = e.reconcile(t.Context())
	}
	if got := api.term.Status.Admission; got != "Unknown" {
		t.Fatalf("after %d failed ticks: admission %s, want Unknown", unknownTicks, got)
	}
}

// Once the ctl answers, Unknown gives way to the admission the record
// implies.
func TestCtlDownUnknownEnds(t *testing.T) {
	closed := &Record{Incarnation: "tok-1", FenceAbove: 3, Closed: true}
	for _, c := range []struct {
		name      string
		record    *Record
		lost      bool
		gate      int
		admission string
		reason    string
	}{
		{"closed", closed, false, 0, "Closed", "new calls get 503 until every set is applied in incarnation tok-1"},
		{"closed, auth_ready 1", closed, false, 1, "Unknown", "the reads of Kamailio's incarnation began to fail at"},
		{"open, auth_ready 0", nil, false, 0, "Unknown", "the reads of Kamailio's incarnation began to fail at"},
		{"lost", nil, true, 0, "Closed", "the local record is lost;"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api := applier(t)
			if c.record != nil {
				store(t, e, *c.record)
			}
			if c.lost {
				lose(t, e)
			}
			ctl.shv["auth_ready"] = c.gate
			ctlDown(t, e, ctl, api)
			delete(ctl.fail, "htable.get")
			_ = e.reconcile(t.Context())
			if st := api.term.Status; st.Admission != c.admission || !strings.HasPrefix(st.AdmissionReason, c.reason) {
				t.Errorf("ctl back: admission %s (%q), want %s (%q)", st.Admission, st.AdmissionReason, c.admission, c.reason)
			}
		})
	}
}

// An executor started while the ControlTerm says Unknown keeps that
// Unknown and its time while the ctl stays down, and ends it once the ctl
// answers.
func TestCtlDownUnknownExecutorRestart(t *testing.T) {
	for _, down := range []int{0, unknownTicks} {
		t.Run(fmt.Sprintf("%d failed ticks", down), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e, ctl, api := applier(t)
				ctlDown(t, e, ctl, api)
				why := api.term.Status.AdmissionReason
				e = reopen(t, e, ctl)
				for range down {
					time.Sleep(time.Second)
					_ = e.reconcile(t.Context())
				}
				if got := api.term.Status.AdmissionReason; got != why {
					t.Errorf("%d failed ticks after the restart: reason %q, want %q", down, got, why)
				}
				delete(ctl.fail, "htable.get")
				if err := e.reconcile(t.Context()); err != nil || api.term.Status.Admission != "Open" {
					t.Errorf("ctl back after %d failed ticks: %v, admission %s; want Open", down, err, api.term.Status.Admission)
				}
			})
		})
	}
}

// A tick the ctl answers starts the count of failed ticks and their time
// anew.
func TestCtlDownUnknownReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, api := applier(t)
		fail := errors.New("ctl: connection refused")
		ctl.fail["htable.get"] = fail
		for range unknownTicks - 1 {
			_ = e.reconcile(t.Context())
		}
		time.Sleep(unknownAfter)
		delete(ctl.fail, "htable.get")
		_ = e.reconcile(t.Context())
		ctl.fail["htable.get"] = fail
		_ = e.reconcile(t.Context())
		if got := api.term.Status.Admission; got == "Unknown" {
			t.Errorf("one failed tick after one the ctl answered: admission %s", got)
		}
	})
}

// A failed write of the admission that ends Unknown is tried at the next
// tick, and a later outage says Unknown again.
func TestCtlDownUnknownEndRetried(t *testing.T) {
	e, ctl, api := applier(t)
	ctlDown(t, e, ctl, api)
	delete(ctl.fail, "htable.get")
	fail := 1
	e.kube.ControlTerms = failedStatus{fakeTerms{api}, &fail, errDenied}
	if err := e.reconcile(t.Context()); !errors.Is(err, errDenied) || api.term.Status.Admission != "Unknown" {
		t.Fatalf("denied write: %v, admission %s; want %v and Unknown", err, api.term.Status.Admission, errDenied)
	}
	if err := e.reconcile(t.Context()); err != nil || api.term.Status.Admission != "Open" {
		t.Fatalf("next tick: %v, admission %s; want Open", err, api.term.Status.Admission)
	}
	ctl.fail["htable.get"] = errors.New("ctl: connection refused")
	for range unknownTicks {
		_ = e.reconcile(t.Context())
	}
	if got := api.term.Status.Admission; got != "Unknown" {
		t.Errorf("a later outage: admission %s, want Unknown", got)
	}
}

// An executor started while the ControlTerm says Unknown tries again an
// end of it that failed.
func TestCtlDownUnknownRestartRetried(t *testing.T) {
	for _, c := range []struct {
		name   string
		closed bool
		want   string
	}{
		{"open record, status write denied", false, "Open"},
		{"closed record, auth_ready read failed", true, "Closed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api := applier(t)
			if c.closed {
				store(t, e, Record{Incarnation: "tok-1", FenceAbove: 3, Closed: true})
				ctl.shv["auth_ready"] = 0
			}
			ctlDown(t, e, ctl, api)
			e = reopen(t, e, ctl)
			delete(ctl.fail, "htable.get")
			if c.closed {
				ctl.fail["pv.shvGet"] = errors.New("ctl: i/o timeout")
			} else {
				fail := 1
				e.kube.ControlTerms = failedStatus{fakeTerms{api}, &fail, errDenied}
			}
			_ = e.reconcile(t.Context())
			delete(ctl.fail, "pv.shvGet")
			if got := api.term.Status.Admission; got != "Unknown" {
				t.Fatalf("failed end: admission %s, want Unknown", got)
			}
			for range 4 {
				_ = e.reconcile(t.Context())
			}
			if got := api.term.Status.Admission; got != c.want {
				t.Errorf("4 ticks on: admission %s, want %s", got, c.want)
			}
		})
	}
}

// A step that closes Kamailio after two failed ticks, under a ctl that
// answers only some reads, writes its admission and its Warning once: no
// Unknown is said over it until a tick's last read answers. The ctl
// answers the first reads of each tick, or of every other tick.
func TestCtlDownUnknownClosedOnce(t *testing.T) {
	lost := func(e *Executor, _ *fakeCtl, _ *fakeAPI) { lose(t, e) }
	behind := func(_ *Executor, _ *fakeCtl, api *fakeAPI) { api.term.Spec.Term = 2 }
	restarted := func(_ *Executor, ctl *fakeCtl, _ *fakeAPI) { restart(ctl) }
	// first answers the first n htable.get calls of each tick, alternate
	// those of every other tick.
	first := func(n int) func(tick, get int) bool {
		return func(_, get int) bool { return get <= n }
	}
	alternate := func(n int) func(tick, get int) bool {
		return func(tick, get int) bool { return tick%2 == 0 && get <= n }
	}
	for _, c := range []struct {
		name             string
		close            func(e *Executor, ctl *fakeCtl, api *fakeAPI)
		answer           func(tick, get int) bool
		gate             bool // whether pv.shvSet answers
		admission        string
		writes, warnings int
	}{
		{"lost, every read fails", lost, first(0), true, "Unknown", 1, 0},
		{"lost", lost, first(2), true, "Closed", 1, 1},
		{"lost, auth_ready not set", lost, first(2), false, "ClosedUnconfirmed", 1, 1},
		{"term behind, auth_ready not set", behind, first(4), false, "ClosedUnconfirmed", 2, 1},
		{"Kamailio restarted, auth_ready not set", restarted, first(2), false, "ClosedUnconfirmed", 1, 0},
		{"lost, every other tick", lost, alternate(2), true, "Closed", 1, 1},
		{"term behind, every other tick", behind, alternate(4), false, "ClosedUnconfirmed", 2, 1},
		{"Kamailio restarted, every other tick", restarted, alternate(2), false, "ClosedUnconfirmed", 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api := applier(t)
			_ = e.reconcile(t.Context())
			c.close(e, ctl, api)
			if !c.gate {
				ctl.fail["pv.shvSet"] = errors.New("ctl: i/o timeout")
			}
			ctl.fail["htable.get"] = errors.New("ctl: i/o timeout")
			for range unknownTicks - 1 {
				_ = e.reconcile(t.Context())
			}
			writes := 0
			e.kube.ControlTerms = countedStatus{fakeTerms{api}, &writes}
			tick, gets := 0, 0
			onCall(ctl, "htable.get", func() {
				if gets++; c.answer(tick, gets) {
					delete(ctl.fail, "htable.get")
				} else {
					ctl.fail["htable.get"] = errors.New("ctl: i/o timeout")
				}
			})
			for tick = range 10 {
				gets = 0
				_ = e.reconcile(t.Context())
			}
			if st := api.term.Status; st.Admission != c.admission || writes != c.writes || len(api.warnings) != c.warnings {
				t.Errorf("10 ticks: admission %s in %d writes, warnings %q; want %s in %d, %d warnings",
					st.Admission, writes, api.warnings, c.admission, c.writes, c.warnings)
			}
		})
	}
}

// admissions records each change of the ControlTerm's admission in *log.
type admissions struct {
	fakeTerms
	log *[]string
}

func (a admissions) UpdateStatus(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	if ct.Status.Admission != a.term.Status.Admission {
		*a.log = append(*a.log, ct.Status.Admission)
	}
	return a.fakeTerms.UpdateStatus(ctx, ct)
}

// Under a ctl that answers each read by chance, Unknown never follows a
// close unless a tick's last read answered in between.
func TestCtlDownUnknownRandomCtl(t *testing.T) {
	for _, c := range []struct {
		name  string
		close func(e *Executor, ctl *fakeCtl, api *fakeAPI)
	}{
		{"lost", func(e *Executor, _ *fakeCtl, _ *fakeAPI) { lose(t, e) }},
		{"term behind", func(_ *Executor, _ *fakeCtl, api *fakeAPI) { api.term.Spec.Term = 2 }},
		{"Kamailio restarted", func(_ *Executor, ctl *fakeCtl, _ *fakeAPI) { restart(ctl) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			for seed := range uint64(50) {
				r := rand.New(rand.NewPCG(seed, 0))
				e, ctl, api := applier(t)
				_ = e.reconcile(t.Context())
				c.close(e, ctl, api)
				ctl.fail["htable.get"] = errors.New("ctl: i/o timeout")
				var log []string
				e.kube.ControlTerms = admissions{fakeTerms{api}, &log}
				onCall(ctl, "htable.get", func() {
					if r.IntN(2) == 0 {
						delete(ctl.fail, "htable.get")
					} else {
						ctl.fail["htable.get"] = errors.New("ctl: i/o timeout")
					}
				})
				for range 20 {
					_ = e.reconcile(t.Context())
					if e.readErr == nil {
						log = append(log, "answered")
					}
				}
				last := ""
				for _, a := range log {
					if a == "Unknown" && (last == "Closed" || last == "ClosedUnconfirmed") {
						t.Fatalf("seed %d: Unknown after %s with no answered tick between: %q; status %+v, %d failed ticks since %v, last read %v",
							seed, last, log, api.term.Status, e.ctlTicks, e.ctlDown, e.readErr)
					}
					last = a
				}
			}
		})
	}
}

// timedOut applies each of the next *n updates of the ControlTerm's
// status and fails it, as a write whose answer did not come in time.
type timedOut struct {
	fakeTerms
	n *int
}

func (o timedOut) UpdateStatus(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	if *o.n == 0 {
		return o.fakeTerms.UpdateStatus(ctx, ct)
	}
	*o.n--
	if _, err := o.fakeTerms.UpdateStatus(ctx, ct); err != nil {
		return nil, err
	}
	return nil, errors.New("etcdserver: request timed out")
}

// A write that ends Unknown, applied but answered with an error, does not
// keep a later outage from saying Unknown.
func TestCtlDownUnknownEndTimedOut(t *testing.T) {
	for _, c := range []struct {
		name   string
		closed bool
	}{
		{"end by the record", false},
		{"end by Reopen", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api := applier(t)
			ctlDown(t, e, ctl, api)
			if c.closed {
				store(t, e, Record{Term: 3, Incarnation: "tok-1", Closed: true})
				api.term.Status.FenceAck = v1alpha1.FenceAck{Term: 3, Incarnation: "tok-1"}
			}
			delete(ctl.fail, "htable.get")
			n := 1
			e.kube.ControlTerms = timedOut{fakeTerms{api}, &n}
			_ = e.reconcile(t.Context())
			if got := api.term.Status.Admission; got != "Open" {
				t.Fatalf("Open written, answer timed out: admission %s, want Open", got)
			}
			ctl.fail["htable.get"] = errors.New("ctl: connection refused")
			for range unknownTicks {
				_ = e.reconcile(t.Context())
			}
			if got := api.term.Status.Admission; got != "Unknown" {
				t.Errorf("a later outage: admission %s, want Unknown", got)
			}
		})
	}
}

// An Unknown written but answered with an error ends once the ctl
// answers: in the record's admission, or in the close of a record lost or
// behind that had already warned.
func TestCtlDownUnknownTimedOut(t *testing.T) {
	for _, c := range []struct {
		name      string
		close     func(e *Executor, ctl *fakeCtl, api *fakeAPI)
		gate      bool // whether pv.shvSet answers
		admission string
	}{
		{"open", func(*Executor, *fakeCtl, *fakeAPI) {}, true, "Open"},
		{"lost", func(e *Executor, _ *fakeCtl, _ *fakeAPI) { lose(t, e) }, true, "Closed"},
		{"lost, auth_ready not set", func(e *Executor, _ *fakeCtl, _ *fakeAPI) { lose(t, e) }, false, "ClosedUnconfirmed"},
		{"term behind", func(_ *Executor, _ *fakeCtl, api *fakeAPI) { api.term.Spec.Term = 2 }, true, "Closed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api := applier(t)
			_ = e.reconcile(t.Context())
			c.close(e, ctl, api)
			if !c.gate {
				ctl.fail["pv.shvSet"] = errors.New("ctl: i/o timeout")
			}
			_ = e.reconcile(t.Context())
			warnings := len(api.warnings)
			ctl.fail["htable.get"] = errors.New("ctl: connection refused")
			for range unknownTicks - 1 {
				_ = e.reconcile(t.Context())
			}
			n := 1
			e.kube.ControlTerms = timedOut{fakeTerms{api}, &n}
			_ = e.reconcile(t.Context())
			if got := api.term.Status.Admission; got != "Unknown" {
				t.Fatalf("Unknown written, answer timed out: admission %s, want Unknown", got)
			}
			delete(ctl.fail, "htable.get")
			for range 2 {
				_ = e.reconcile(t.Context())
			}
			if got := api.term.Status.Admission; got != c.admission || c.admission != "Open" && len(api.warnings) != warnings+1 {
				t.Errorf("ctl back: admission %s, warnings %q; want %s, one more Warning than the %d before",
					got, api.warnings, c.admission, warnings)
			}
		})
	}
}

// An Unknown write refused without being applied leaves the close of a
// record lost or behind on the ControlTerm: once the ctl answers, it is
// not written or warned again.
func TestCtlDownUnknownDenied(t *testing.T) {
	for _, c := range []struct {
		name  string
		close func(e *Executor, api *fakeAPI)
	}{
		{"lost", func(e *Executor, _ *fakeAPI) { lose(t, e) }},
		{"term behind", func(_ *Executor, api *fakeAPI) { api.term.Spec.Term = 2 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api := applier(t)
			_ = e.reconcile(t.Context())
			c.close(e, api)
			_ = e.reconcile(t.Context())
			before, warnings := api.term.Status, len(api.warnings)
			if warnings == 0 {
				t.Fatalf("closed: %s, no Warning", before.Admission)
			}
			ctl.fail["htable.get"] = errors.New("ctl: connection refused")
			for range unknownTicks - 1 {
				_ = e.reconcile(t.Context())
			}
			n := 1
			e.kube.ControlTerms = failedStatus{fakeTerms{api}, &n, errDenied}
			if err := e.reconcile(t.Context()); !errors.Is(err, errDenied) {
				t.Fatalf("Unknown refused: %v, want %v", err, errDenied)
			}
			delete(ctl.fail, "htable.get")
			for range 2 {
				_ = e.reconcile(t.Context())
			}
			if st := api.term.Status; st != before || len(api.warnings) != warnings {
				t.Errorf("ctl back: %s %q, warnings %q; want %s %q, %d warnings",
					st.Admission, st.AdmissionReason, api.warnings, before.Admission, before.AdmissionReason, warnings)
			}
		})
	}
}

// A tick that started a new incarnation, with auth_ready 0 read back,
// writes no Unknown over its Closed when a later read of the tick fails.
func TestCtlDownUnknownRestartClosed(t *testing.T) {
	e, ctl, api := applier(t)
	_ = e.reconcile(t.Context())
	ctl.fail["htable.get"] = errors.New("ctl: connection refused")
	for range unknownTicks - 1 {
		_ = e.reconcile(t.Context())
	}
	restart(ctl)
	gets := 0
	onCall(ctl, "htable.get", func() {
		if gets++; gets > 2 {
			ctl.fail["htable.get"] = errors.New("ctl: i/o timeout")
		}
	})
	_ = e.reconcile(t.Context())
	if st := api.term.Status; st.Admission != "Closed" {
		t.Errorf("new incarnation, later reads failed: admission %s (%q), want Closed", st.Admission, st.AdmissionReason)
	}
}

// A tick that closed Kamailio, then set auth_ready to 1 without reading
// it back, writes Unknown: Kamailio may admit new calls.
func TestCtlDownUnknownOpenUnconfirmed(t *testing.T) {
	e, ctl, api := applier(t)
	_ = e.reconcile(t.Context())
	ctl.fail["htable.get"] = errors.New("ctl: connection refused")
	for range unknownTicks - 1 {
		_ = e.reconcile(t.Context())
	}
	restart(ctl)
	onCall(ctl, "pv.shvSet auth_ready int 1", func() {
		fail := errors.New("ctl: i/o timeout")
		ctl.fail["pv.shvGet"], ctl.fail["htable.get"] = fail, fail
	})
	_ = e.reconcile(t.Context())
	if st := api.term.Status; st.Admission != "Unknown" {
		t.Errorf("auth_ready 1 not read back: admission %s (%q), want Unknown", st.Admission, st.AdmissionReason)
	}
}

// deniedGet fails the next *n reads of the ControlTerm as the kube client
// does, with an empty object.
type deniedGet struct {
	fakeTerms
	n *int
}

func (d deniedGet) Get(ctx context.Context, name string) (*v1alpha1.ControlTerm, error) {
	if *d.n == 0 {
		return d.fakeTerms.Get(ctx, name)
	}
	*d.n--
	return &v1alpha1.ControlTerm{}, errDenied
}

// A tick returns the error of the ControlTerm read, of the Unknown write
// and of the auth_ready read that ends Unknown.
func TestCtlDownUnknownErrors(t *testing.T) {
	for _, c := range []struct {
		name   string
		failed int // failed ticks before the denied one
		deny   func(e *Executor, ctl *fakeCtl, api *fakeAPI)
	}{
		{"ControlTerm read", unknownTicks - 1, func(e *Executor, _ *fakeCtl, api *fakeAPI) {
			n := 1
			e.kube.ControlTerms = deniedGet{fakeTerms{api}, &n}
		}},
		{"Unknown write", unknownTicks - 1, func(e *Executor, _ *fakeCtl, api *fakeAPI) {
			fail := 1
			e.kube.ControlTerms = failedStatus{fakeTerms{api}, &fail, errDenied}
		}},
		{"auth_ready read", unknownTicks, func(_ *Executor, ctl *fakeCtl, _ *fakeAPI) {
			ctl.fail["pv.shvGet"] = errDenied
			delete(ctl.fail, "htable.get")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api := applier(t)
			store(t, e, Record{Incarnation: "tok-1", FenceAbove: 3, Closed: true})
			ctl.shv["auth_ready"] = 0
			_ = e.reconcile(t.Context())
			ctl.fail["htable.get"] = errors.New("ctl: connection refused")
			for range c.failed {
				_ = e.reconcile(t.Context())
			}
			c.deny(e, ctl, api)
			if err := e.reconcile(t.Context()); !errors.Is(err, errDenied) {
				t.Errorf("tick with the %s denied: %v, want %v", c.name, err, errDenied)
			}
		})
	}
}

// A term below the committed one, or another ControlTerm at it, is not
// said Open before Fence could mark the record behind.
func TestCtlDownUnknownTermBelow(t *testing.T) {
	for _, ct := range []v1alpha1.ControlTerm{controlTerm("uid-1", 2), controlTerm("uid-2", 3)} {
		e, ctl, api := applier(t)
		ctlDown(t, e, ctl, api)
		delete(ctl.fail, "htable.get")
		ct.Status = api.term.Status
		api.term = ct
		n := 1 // Fence's
		e.kube.ControlTerms = deniedGet{fakeTerms{api}, &n}
		_ = e.reconcile(t.Context())
		if got := api.term.Status.Admission; got != "Unknown" {
			t.Errorf("term %d of %s, Fence denied: admission %s, want Unknown", ct.Spec.Term, ct.UID, got)
		}
	}
}

// Unknown ends at the tick after one whose ControlTerm reads failed when
// the ctl was back.
func TestCtlDownUnknownEndReadDenied(t *testing.T) {
	e, ctl, api := applier(t)
	ctlDown(t, e, ctl, api)
	delete(ctl.fail, "htable.get")
	all := math.MaxInt
	e.kube.ControlTerms = deniedGet{fakeTerms{api}, &all}
	if err := e.reconcile(t.Context()); !errors.Is(err, errDenied) {
		t.Errorf("ctl back, ControlTerm reads denied: %v, want %v", err, errDenied)
	}
	all = 0
	_ = e.reconcile(t.Context())
	if st := api.term.Status; st.Admission != "Open" {
		t.Errorf("next tick: admission %s (%q), want Open", st.Admission, st.AdmissionReason)
	}
}

// openOnly fails each update of the ControlTerm's status but to Open.
type openOnly struct{ fakeTerms }

func (o openOnly) UpdateStatus(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	if ct.Status.Admission != "Open" {
		return nil, errDenied
	}
	return o.fakeTerms.UpdateStatus(ctx, ct)
}

// While the ControlTerm says Unknown and only a write of Open succeeds,
// a record that a step closes is not said Open.
func TestCtlDownUnknownOpenOnly(t *testing.T) {
	for _, c := range []struct {
		name                  string
		lost, restart, behind bool
		term                  int64
	}{
		{"Kamailio restarted", false, true, false, 3},
		{"lost, Kamailio restarted", true, true, false, 3},
		{"term below the committed", false, false, false, 2},
		{"term back at the committed, not recovered", false, false, true, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ctl, api := applier(t)
			ctlDown(t, e, ctl, api)
			if c.lost {
				store(t, e, Record{Lost: true, LostTerm: 3})
			}
			if c.behind {
				store(t, e, Record{Term: 3, Incarnation: "tok-1", TermBehind: true, BehindTerm: 2})
			}
			delete(ctl.fail, "htable.get")
			if c.restart {
				restart(ctl)
			}
			api.term.Spec.Term = c.term
			e.kube.ControlTerms = openOnly{fakeTerms{api}}
			_ = e.reconcile(t.Context())
			if got := api.term.Status.Admission; got != "Unknown" {
				t.Errorf("%s, only Open written: admission %s, want Unknown", c.name, got)
			}
		})
	}
}
