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
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// ackTerms counts the status updates of the ControlTerm and checks that
// the record holds each acknowledged term before its update.
type ackTerms struct {
	fakeTerms
	t    *testing.T
	e    *Executor
	acks int
}

func (a *ackTerms) UpdateStatus(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	a.acks++
	if r, err := a.e.Load(); err != nil || r.Term != ct.Status.FenceAck.Term {
		a.t.Errorf("record %+v, %v at the fenceAck of term %d", r, err, ct.Status.FenceAck.Term)
	}
	return a.fakeTerms.UpdateStatus(ctx, ct)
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
	if err := e.Apply(t.Context(), 7); err == nil || len(ctl.calls) != 0 {
		t.Errorf("Apply of term 3 after the fence: %v, calls %q; want a refusal", err, ctl.calls)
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
	e, _, api, acks := fencer(t)
	api.term.Spec.Term = 2
	if err := e.Fence(t.Context()); err == nil {
		t.Error("fenced to term 2 after term 3")
	}
	if r, err := e.Load(); err != nil || r.Term != 3 || acks.acks != 0 {
		t.Errorf("record %+v, %v after %d updates; want term 3 and none", r, err, acks.acks)
	}
}

func TestFenceRecordLost(t *testing.T) {
	e, _, api := applier(t)
	lose(t, e)
	api.term.Spec.Term = 4
	if err := e.Fence(t.Context()); !errors.Is(err, ErrRecordLost) {
		t.Errorf("Fence: %v, want ErrRecordLost", err)
	}
	if _, err := e.Load(); !errors.Is(err, ErrRecordLost) || api.term.Status.FenceAck.Term != 0 || api.term.Status.Admission != "Closed" {
		t.Errorf("record %v, ControlTerm status %+v; want no record, no fenceAck, Closed", err, api.term.Status)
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
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e, err := Open(e.dir, ctl, e.kube)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	acks.e = e
	if err := e.Fence(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := api.term.Status.FenceAck; a.Term != 4 || a.Incarnation != "tok-1" || acks.acks != 1 {
		t.Errorf("fenceAck %+v after %d updates, want term 4 once", a, acks.acks)
	}
}
