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
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

var errCall = errors.New("connection reset")

// failing fails one call of an executor to Kamailio, the set database or
// the API, the one after left others, and keeps its name.
type failing struct {
	left   int
	failed string
}

func (f *failing) next(call string) error {
	f.left--
	if f.left != -1 {
		return nil
	}
	f.failed = call
	return fmt.Errorf("%s: %w", call, errCall)
}

type (
	failCtl struct {
		Ctl
		*failing
	}
	failDB struct {
		Database
		*failing
	}
	failTerms struct {
		ControlTerms
		*failing
	}
	failSets struct {
		SetAuthorities
		*failing
	}
	failEpochs struct {
		RelayEpochs
		*failing
	}
	failEOs struct {
		EndpointOwnerships
		*failing
	}
)

func (f failCtl) Call(ctx context.Context, method string, params ...any) ([]binrpc.Value, error) {
	if err := f.next(strings.TrimSpace(fmt.Sprintln(append([]any{method}, params...)...))); err != nil {
		return nil, err
	}
	return f.Ctl.Call(ctx, method, params...)
}

func (f failDB) Rows(ctx context.Context) ([]Row, error) {
	if err := f.next("read rows"); err != nil {
		return nil, err
	}
	return f.Database.Rows(ctx)
}

func (f failDB) Put(ctx context.Context, row Row) error {
	if err := f.next("put row"); err != nil {
		return err
	}
	return f.Database.Put(ctx, row)
}

func (f failDB) Delete(ctx context.Context, row Row) error {
	if err := f.next("delete row"); err != nil {
		return err
	}
	return f.Database.Delete(ctx, row)
}

func (f failTerms) Get(ctx context.Context, name string) (*v1alpha1.ControlTerm, error) {
	if err := f.next("get ControlTerm"); err != nil {
		return nil, err
	}
	return f.ControlTerms.Get(ctx, name)
}

func (f failTerms) UpdateStatus(ctx context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	if err := f.next("write ControlTerm"); err != nil {
		return nil, err
	}
	return f.ControlTerms.UpdateStatus(ctx, ct)
}

func (f failSets) Get(ctx context.Context, name string) (*v1alpha1.SetAuthority, error) {
	if err := f.next("get SetAuthority"); err != nil {
		return nil, err
	}
	return f.SetAuthorities.Get(ctx, name)
}

func (f failSets) List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.SetAuthorityList, error) {
	if err := f.next("list SetAuthorities"); err != nil {
		return nil, err
	}
	return f.SetAuthorities.List(ctx, opts)
}

func (f failSets) UpdateStatus(ctx context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	if err := f.next("write SetAuthority"); err != nil {
		return nil, err
	}
	return f.SetAuthorities.UpdateStatus(ctx, sa)
}

func (f failEpochs) List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	if err := f.next("list RelayEpochs"); err != nil {
		return nil, err
	}
	return f.RelayEpochs.List(ctx, opts)
}

func (f failEpochs) UpdateStatus(ctx context.Context, re *v1alpha1.RelayEpoch) (*v1alpha1.RelayEpoch, error) {
	if err := f.next("write RelayEpoch"); err != nil {
		return nil, err
	}
	return f.RelayEpochs.UpdateStatus(ctx, re)
}

func (f failEOs) List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error) {
	if err := f.next("list EndpointOwnerships"); err != nil {
		return nil, err
	}
	return f.EndpointOwnerships.List(ctx, opts)
}

// eachCall runs step on the executor of setup with each of its calls
// failing in turn. The step returns the error of the call, but for the
// calls in spared, and succeeds when it runs again. check sees what the
// failed step left.
func eachCall(t *testing.T, setup func(*testing.T) (*Executor, *fakeCtl, *fakeAPI), step func(*Executor) error,
	check func(call string, e *Executor, ctl *fakeCtl, api *fakeAPI), spared ...string) {
	t.Helper()
	for n := 0; ; n++ {
		e, ctl, api := setup(t)
		f := &failing{left: n}
		e.ctl, e.db = failCtl{e.ctl, f}, failDB{e.db, f}
		k := &e.kube
		k.ControlTerms, k.SetAuthorities = failTerms{k.ControlTerms, f}, failSets{k.SetAuthorities, f}
		k.RelayEpochs, k.EndpointOwnerships = failEpochs{k.RelayEpochs, f}, failEOs{k.EndpointOwnerships, f}
		err := step(e)
		if f.failed == "" {
			if n == 0 || err != nil {
				t.Errorf("no failure at call %d: %v", n, err)
			}
			return
		}
		if !errors.Is(err, errCall) && !slices.Contains(spared, f.failed) {
			t.Errorf("%s failed: %v, want its error", f.failed, err)
		}
		check(f.failed, e, ctl, api)
		if err := step(e); err != nil {
			t.Errorf("after %s failed: %v", f.failed, err)
		}
	}
}

// A candidate that a failed call left unfinished is not acknowledged as
// Matched, and the next Apply ends it.
func TestApplyEachCallFails(t *testing.T) {
	candidate := func(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
		e, ctl, api := applier(t)
		api.set.Spec.Candidate = true
		return e, ctl, api
	}
	eachCall(t, candidate, func(e *Executor) error { return e.Apply(t.Context(), 7) },
		func(call string, e *Executor, ctl *fakeCtl, api *fakeAPI) {
			r, err := e.Load()
			if err != nil || api.set.Status.ReadBack == "Matched" || ctl.tables["cand"]["sets"] == "7" && !r.Sets[7].Candidate {
				t.Errorf("%s failed: record %+v, %v, status %+v, cand %q", call, r, err, api.set.Status, ctl.tables["cand"])
			}
		})
}

// Fence acknowledges a term only once the record has it.
func TestFenceEachCallFails(t *testing.T) {
	setup := func(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
		e, ctl, api, _ := fencer(t)
		api.term.Spec.Term = 4
		return e, ctl, api
	}
	eachCall(t, setup, func(e *Executor) error { return e.Fence(t.Context()) },
		func(call string, _ *Executor, _ *fakeCtl, api *fakeAPI) {
			if a := api.term.Status.FenceAck; a.Term != 0 {
				t.Errorf("%s failed: fenceAck %+v", call, a)
			}
		})
}

// Reopen opens Kamailio under its token, and with no set as a candidate that
// a failed call left pending. It refuses a candidate whose relay it cannot
// check, and takes a failed read of unused for a used Kamailio.
func TestReopenEachCallFails(t *testing.T) {
	setup := func(t *testing.T) (*Executor, *fakeCtl, *fakeAPI) {
		e, ctl, api := restarted(t)
		if err := e.Fence(t.Context()); err != nil {
			t.Fatal(err)
		}
		return e, ctl, api
	}
	eachCall(t, setup, func(e *Executor) error { return e.Reopen(t.Context()) },
		func(call string, e *Executor, ctl *fakeCtl, _ *fakeAPI) {
			r, err := e.Load()
			open, cand := ctl.shv["auth_ready"] == 1, ctl.tables["cand"]["sets"]
			if err != nil || !open && !r.Closed || open && (ctl.tables["tok"]["token"] != r.Incarnation || cand != "" && r.Sets[7].Pending) {
				t.Errorf("%s failed: open %t with candidates %q and tok %q, record %+v, %v", call, open, cand, ctl.tables["tok"], r, err)
			}
		}, "list RelayEpochs", "list EndpointOwnerships", enable7, "rtpengine.show udp:10.0.0.1:2223",
		"htable.get tok token", "pv.shvGet auth_ready", "dlg.list", "pv.shvGet swept", "htable.dump dels")
}

// Kamailio stays closed, and a record of its new incarnation too, while a
// call of that incarnation's start fails.
func TestNewIncarnationEachCallFails(t *testing.T) {
	eachCall(t, restarted, func(e *Executor) error { return e.Fence(t.Context()) },
		func(call string, e *Executor, ctl *fakeCtl, api *fakeAPI) {
			r, err := e.Load()
			a := api.term.Status.FenceAck
			if err != nil || !r.Closed && r.Incarnation != "tok-1" || ctl.shv["auth_ready"] != 0 || ctl.tables["cand"]["sets"] != "" || a.Incarnation != "tok-1" {
				t.Errorf("%s failed: record %+v, %v, auth_ready %d, cand %q, fenceAck %+v", call, r, err, ctl.shv["auth_ready"], ctl.tables["cand"], a)
			}
		})
}
