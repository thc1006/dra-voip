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
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// ackTerms counts the fenceAck updates of the ControlTerm and checks that
// the record holds each acknowledged term before its update.
type ackTerms struct {
	fakeTerms
	t    *testing.T
	e    *Executor
	acks int
}

func (a *ackTerms) UpdateStatus(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	if ct.Status.FenceAck == a.term.Status.FenceAck {
		return a.fakeTerms.UpdateStatus(ctx, ct)
	}
	a.acks++
	if r, err := a.e.Load(); err != nil || r.Term != ct.Status.FenceAck.Term {
		a.t.Errorf("record %+v, %v at the fenceAck of term %d", r, err, ct.Status.FenceAck.Term)
	}
	return a.fakeTerms.UpdateStatus(ctx, ct)
}

// reopen closes e and opens an executor on its directory, as after a crash.
func reopen(t *testing.T, e *Executor, ctl *fakeCtl) *Executor {
	t.Helper()
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	n, err := Open(e.dir, ctl, e.kube)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close() })
	if a, ok := n.kube.ControlTerms.(*ackTerms); ok {
		a.e = n
	}
	return n
}

// fencer returns applier's executor, with its ControlTerm's status
// updates counted and checked by the returned ackTerms.
func fencer(t *testing.T) (*Executor, *fakeCtl, *fakeAPI, *ackTerms) {
	e, ctl, api := applier(t)
	acks := &ackTerms{fakeTerms: fakeTerms{api}, t: t, e: e}
	e.kube.ControlTerms = acks
	return e, ctl, api, acks
}

func TestFence(t *testing.T) {
	e, ctl, api, acks := fencer(t)
	api.term.Spec.Term = 4
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := api.term.Status.FenceAck; a.Term != 4 || a.Incarnation != "tok-1" || a.Time == "" || acks.acks != 1 {
		t.Errorf("fenceAck %+v after %d updates, want term 4 and tok-1 once", a, acks.acks)
	}
	// The older leader's set is refused, the new leader's applied.
	if err := e.Apply(t.Context(), 7); err == nil || len(ctl.writes()) != 0 {
		t.Errorf("Apply of term 3 after the fence: %v, writes %q; want a refusal", err, ctl.writes())
	}
	api.set.Spec.Term = 4
	if err := e.Apply(t.Context(), 7); err != nil || api.set.Status.Term != 4 {
		t.Errorf("Apply of term 4: %v, status %+v", err, api.set.Status)
	}
	// The same term is not acknowledged again.
	if err := e.Fence(t.Context()); err != nil || acks.acks != 1 {
		t.Errorf("Fence again: %v after %d updates, want none more", err, acks.acks)
	}
}

func TestFenceOlderTerm(t *testing.T) {
	e, ctl, api, acks := fencer(t)
	api.term.Status.FenceAck = v1alpha1.FenceAck{Term: 2, Incarnation: "tok-1", Time: "2026-12-12T00:00:00Z"}
	// After a restore of the API to term 2, a new leader raises it to 3
	// again: Kamailio stays closed, also for an executor restarted then.
	for i, term := range []int64{2, 3, 3} {
		if i == 2 {
			e = reopen(t, e, ctl)
			ctl.shv["auth_ready"] = 1
		}
		api.term.Spec.Term = term
		if err := e.Fence(t.Context()); err == nil {
			t.Errorf("term %d: Fence accepted it", term)
		}
		if err := e.Apply(t.Context(), 7); err == nil {
			t.Errorf("term %d: Apply accepted it", term)
		}
		r, err := e.Load()
		st := api.term.Status
		if err != nil || r.Term != 3 || !r.TermBehind || r.BehindTerm != 2 || ctl.shv["auth_ready"] != 0 || st.Admission != "Closed" || st.CommittedTerm != 3 {
			t.Errorf("term %d: record %+v, %v, auth_ready %d, ControlTerm status %+v; want term 3 behind at 2, 0, Closed, committed 3",
				term, r, err, ctl.shv["auth_ready"], st)
		}
	}
	if w := ctl.writes(); slices.ContainsFunc(w, func(c string) bool { return c != "pv.shvSet auth_ready int 0" }) ||
		acks.acks != 0 || api.set.Status != (v1alpha1.SetAuthorityStatus{}) {
		t.Errorf("writes %q, %d fenceAcks, SetAuthority status %+v; want only auth_ready 0", w, acks.acks, api.set.Status)
	}
	if len(api.messages) != 2 || !strings.Contains(api.messages[0], "committed 3; it is 2 now") || !slices.Equal(api.warnings, []string{"TermBehind", "TermBehind"}) {
		t.Errorf("warnings %q %q; want TermBehind naming terms 3 and 2, once for each executor", api.warnings, api.messages)
	}
}

func TestFenceOlderTermUnconfirmed(t *testing.T) {
	e, ctl, api, _ := fencer(t)
	api.term.Spec.Term = 2
	ctl.lose = true
	_ = e.Fence(t.Context())
	if api.term.Status.Admission != "ClosedUnconfirmed" || !slices.Equal(api.warnings, []string{"TermBehind"}) {
		t.Errorf("ControlTerm status %+v, warnings %q; want ClosedUnconfirmed and one TermBehind", api.term.Status, api.warnings)
	}
}

func TestFenceRecordLost(t *testing.T) {
	e, _, api := applier(t)
	lose(t, e)
	api.term.Spec.Term = 4
	if err := e.Fence(t.Context()); !errors.Is(err, ErrRecordLost) {
		t.Errorf("Fence: %v, want ErrRecordLost", err)
	}
	if r, err := e.Load(); err != nil || r.Term != 0 || api.term.Status.FenceAck.Term != 0 || api.term.Status.Admission != "Closed" {
		t.Errorf("record %+v, %v, ControlTerm status %+v; want no term, no fenceAck, Closed", r, err, api.term.Status)
	}
}

func TestFenceAckAfterCrash(t *testing.T) {
	e, ctl, api, acks := fencer(t)
	api.term.Spec.Term = 4
	// The crash comes after the record and before the fenceAck.
	api.term.Status.FenceAck = v1alpha1.FenceAck{Term: 3, Incarnation: "tok-1", Time: "2026-12-12T00:00:00Z"}
	r, _ := e.Load()
	r.Term = 4
	if err := e.Save(r); err != nil {
		t.Fatal(err)
	}
	e = reopen(t, e, ctl)
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := api.term.Status.FenceAck; a.Term != 4 || a.Incarnation != "tok-1" || acks.acks != 1 {
		t.Errorf("fenceAck %+v after %d updates, want term 4 once", a, acks.acks)
	}
}
