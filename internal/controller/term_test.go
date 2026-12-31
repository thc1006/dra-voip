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

package controller

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeTerms holds one ControlTerm, which Update writes only at its
// resourceVersion, as kube-apiserver does. before runs once, before the
// first Update, which fails with updateErr if set; onGet runs at each Get,
// counted from 1.
type fakeTerms struct {
	ct        v1alpha1.ControlTerm
	before    func(*v1alpha1.ControlTerm)
	updateErr error
	onGet     func(n int, ct *v1alpha1.ControlTerm) error
	gets      int
	writes    []int64
}

// newFakeTerms returns a ControlTerm of term, which the executor has
// acknowledged.
func newFakeTerms(term int64) *fakeTerms {
	return &fakeTerms{ct: v1alpha1.ControlTerm{Spec: v1alpha1.ControlTermSpec{Term: term},
		Status: v1alpha1.ControlTermStatus{FenceAck: v1alpha1.FenceAck{Term: term}}}}
}

// change stands for a write of another client: it raises the
// resourceVersion.
func change(ct *v1alpha1.ControlTerm, edit func(*v1alpha1.ControlTerm)) {
	edit(ct)
	rv, _ := strconv.Atoi(ct.ResourceVersion)
	ct.ResourceVersion = strconv.Itoa(rv + 1)
}

func (f *fakeTerms) Get(context.Context, string) (*v1alpha1.ControlTerm, error) {
	f.gets++
	if f.onGet != nil {
		if err := f.onGet(f.gets, &f.ct); err != nil {
			return nil, err
		}
	}
	return f.ct.DeepCopy(), nil
}

func (f *fakeTerms) Update(_ context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	if f.before != nil {
		f.before(&f.ct)
		f.before = nil
	}
	if err := f.updateErr; err != nil {
		f.updateErr = nil
		return nil, err
	}
	if ct.ResourceVersion != f.ct.ResourceVersion {
		return nil, apierrors.NewConflict(schema.GroupResource{Group: "dra.voip", Resource: "controlterms"}, ct.Name, errors.New("modified"))
	}
	change(&f.ct, func(c *v1alpha1.ControlTerm) { c.Spec = ct.Spec })
	f.writes = append(f.writes, ct.Spec.Term)
	return f.ct.DeepCopy(), nil
}

func TestRaiseTerm(t *testing.T) {
	for _, c := range []struct {
		name      string
		before    func(*v1alpha1.ControlTerm)
		updateErr error
		unread    bool // the read after a conflict fails
		want      int64
		err       string
		writes    int
		current   int64
	}{
		{name: "unchanged", want: 5, writes: 1, current: 5},
		{name: "status written meanwhile", before: func(ct *v1alpha1.ControlTerm) {
			change(ct, func(c *v1alpha1.ControlTerm) { c.Status.Admission = "Open" })
		}, want: 5, writes: 1, current: 5},
		// A stale leader leaves the term to the one that raised it.
		{name: "raised meanwhile", before: func(ct *v1alpha1.ControlTerm) {
			change(ct, func(c *v1alpha1.ControlTerm) { c.Spec.Term = 5 })
		}, err: "another leader raised the term from 4 to 5", current: 5},
		{name: "restored meanwhile", before: func(ct *v1alpha1.ControlTerm) {
			change(ct, func(c *v1alpha1.ControlTerm) { c.Spec.Term = 2 })
		}, err: "the term went down from 4 to 2", current: 2},
		{name: "not written", updateErr: errors.New("etcdserver: request timed out"), err: "request timed out", current: 4},
		{name: "not read after a conflict", before: func(ct *v1alpha1.ControlTerm) { change(ct, func(*v1alpha1.ControlTerm) {}) },
			unread: true, err: "connection refused", current: 4},
	} {
		f := newFakeTerms(4)
		f.before, f.updateErr = c.before, c.updateErr
		f.onGet = func(n int, _ *v1alpha1.ControlTerm) error {
			if c.unread && n == 2 {
				return errors.New("connection refused")
			}
			return nil
		}
		var got int64
		raised, err := raiseTerm(t.Context(), f, "kamailio-0")
		if raised != nil {
			got = raised.Spec.Term
		}
		if got != c.want || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: raiseTerm = %d, %v; want %d, %q", c.name, got, err, c.want, c.err)
		}
		if len(f.writes) != c.writes || f.ct.Spec.Term != c.current {
			t.Errorf("%s: writes %v, term %d; want %d writes, term %d", c.name, f.writes, f.ct.Spec.Term, c.writes, c.current)
		}
	}
}

// ackAt has the executor acknowledge the spec's term from the nth Get on.
func ackAt(n int) func(int, *v1alpha1.ControlTerm) error {
	return func(i int, ct *v1alpha1.ControlTerm) error {
		if i == n {
			change(ct, func(c *v1alpha1.ControlTerm) { c.Status.FenceAck.Term = c.Spec.Term })
		}
		return nil
	}
}

// createdAt has the ControlTerm exist from the nth Get on, acknowledged
// at the next.
func createdAt(n int) func(int, *v1alpha1.ControlTerm) error {
	return func(i int, ct *v1alpha1.ControlTerm) error {
		if i < n {
			return apierrors.NewNotFound(schema.GroupResource{Group: "dra.voip", Resource: "controlterms"}, "kamailio-0")
		}
		return ackAt(n+1)(i, ct)
	}
}

// Fence waits for a ControlTerm that does not exist yet and logs so at
// once and then every minute. The wait ends with ctx, and any other error
// of a read ends it.
func TestFenceBeforeControlTerm(t *testing.T) {
	for _, c := range []struct {
		name   string
		onGet  func(int, *v1alpha1.ControlTerm) error
		want   int64
		err    string
		took   time.Duration
		writes []int64
		logged int
	}{
		{name: "created", onGet: createdAt(3), want: 5, took: 3 * time.Second, writes: []int64{5}, logged: 1},
		{name: "never created", onGet: createdAt(1000), err: context.DeadlineExceeded.Error(), took: 150500 * time.Millisecond, logged: 3},
		{name: "not readable", onGet: func(int, *v1alpha1.ControlTerm) error { return errors.New("forbidden") }, err: "forbidden"},
		{name: "not readable while it waits", onGet: func(i int, ct *v1alpha1.ControlTerm) error {
			if i == 3 {
				return errors.New("forbidden")
			}
			return createdAt(1000)(i, ct)
		}, err: "forbidden", took: 2 * time.Second, logged: 1},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 150500*time.Millisecond)
			defer cancel()
			f := newFakeTerms(4)
			f.onGet = c.onGet
			var out strings.Builder
			start := time.Now()
			got, err := Fence(ctx, f, "kamailio-0", slog.New(slog.NewTextHandler(&out, nil)))
			if got != c.want || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: Fence = %d, %v; want %d, %q", c.name, got, err, c.want, c.err)
			}
			if took := time.Since(start); took != c.took || !slices.Equal(f.writes, c.writes) {
				t.Errorf("%s: took %v, writes %v; want %v, writes %v", c.name, took, f.writes, c.took, c.writes)
			}
			if n := strings.Count(out.String(), "waiting for the ControlTerm to be created"); n != c.logged {
				t.Errorf("%s: %d log lines of the wait, want %d:\n%s", c.name, n, c.logged, out.String())
			}
		})
	}
}

// Fence reads the ControlTerm once a second after it raised the term,
// until the executor acknowledges it, the term changes, or ctx ends; a
// read that fails does not end the wait.
func TestFence(t *testing.T) {
	for _, c := range []struct {
		name  string
		onGet func(int, *v1alpha1.ControlTerm) error
		want  int64
		err   string
		took  time.Duration
	}{
		{name: "acknowledged", onGet: ackAt(4), want: 5, took: 3 * time.Second},
		{name: "read fails", onGet: func(i int, ct *v1alpha1.ControlTerm) error {
			if i == 2 {
				return errors.New("connection refused")
			}
			return ackAt(3)(i, ct)
		}, want: 5, took: 2 * time.Second},
		{name: "never acknowledged", err: context.DeadlineExceeded.Error(), took: time.Minute},
		{name: "raised meanwhile", onGet: func(i int, ct *v1alpha1.ControlTerm) error {
			if i == 3 {
				change(ct, func(c *v1alpha1.ControlTerm) { c.Spec.Term = 6 })
			}
			return nil
		}, err: "another leader raised the term from 5 to 6", took: 2 * time.Second},
		{name: "restored meanwhile", onGet: func(i int, ct *v1alpha1.ControlTerm) error {
			if i == 3 {
				change(ct, func(c *v1alpha1.ControlTerm) { c.Spec.Term = 2 })
			}
			return nil
		}, err: "the term went down from 5 to 2", took: 2 * time.Second},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			f := newFakeTerms(4)
			f.onGet = c.onGet
			start := time.Now()
			got, err := Fence(ctx, f, "kamailio-0", quiet)
			if got != c.want || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: Fence = %d, %v; want %d, %q", c.name, got, err, c.want, c.err)
			}
			if took := time.Since(start); took != c.took || len(f.writes) != 1 || f.writes[0] != 5 {
				t.Errorf("%s: took %v, writes %v; want %v and one write of 5", c.name, took, f.writes, c.took)
			}
		})
	}
}

// A record of the executor started anew after the raise waits for a term
// above the one it read, as on a new install where voip-controller leads
// first: Fence raises the term once more for that incarnation, and only
// once, however often a new incarnation waits.
func TestFenceNewIncarnation(t *testing.T) {
	for _, c := range []struct {
		name   string
		inc    string // waiting before the raise
		onGet  func(int, *v1alpha1.ControlTerm) error
		want   int64
		writes []int64
	}{
		{name: "started after the raise", onGet: func(_ int, ct *v1alpha1.ControlTerm) error {
			switch {
			case ct.Spec.Term == 1 && ct.Status.Incarnation == "":
				change(ct, func(c *v1alpha1.ControlTerm) { c.Status.Incarnation = "inc-1" })
			case ct.Spec.Term == 2:
				change(ct, func(c *v1alpha1.ControlTerm) { c.Status.FenceAck = v1alpha1.FenceAck{Term: 2, Incarnation: "inc-1"} })
			}
			return nil
		}, want: 2, writes: []int64{1, 2}},
		{name: "started before the raise", inc: "inc-0", onGet: func(i int, ct *v1alpha1.ControlTerm) error {
			if ct.Spec.Term == 1 && i == 4 {
				change(ct, func(c *v1alpha1.ControlTerm) { c.Status.FenceAck = v1alpha1.FenceAck{Term: 1, Incarnation: "inc-0"} })
			}
			return nil
		}, want: 1, writes: []int64{1}},
		{name: "seen after the raise, acknowledged before", onGet: func(_ int, ct *v1alpha1.ControlTerm) error {
			switch {
			case ct.Spec.Term == 1 && ct.Status.Incarnation == "":
				change(ct, func(c *v1alpha1.ControlTerm) {
					c.Status.Incarnation, c.Status.FenceAck = "inc-0", v1alpha1.FenceAck{Term: 0, Incarnation: "inc-0"}
				})
			case ct.Spec.Term == 1:
				change(ct, func(c *v1alpha1.ControlTerm) { c.Status.FenceAck = v1alpha1.FenceAck{Term: 1, Incarnation: "inc-0"} })
			}
			return nil
		}, want: 1, writes: []int64{1}},
		{name: "flapping", onGet: func(i int, ct *v1alpha1.ControlTerm) error {
			change(ct, func(c *v1alpha1.ControlTerm) { c.Status.Incarnation = "inc-" + strconv.Itoa(i) })
			return nil
		}, writes: []int64{1, 2}},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			f := &fakeTerms{ct: v1alpha1.ControlTerm{Status: v1alpha1.ControlTermStatus{Incarnation: c.inc}}, onGet: c.onGet}
			got, err := Fence(ctx, f, "kamailio-0", quiet)
			if got != c.want || (err == nil) != (c.want != 0) || !slices.Equal(f.writes, c.writes) {
				t.Errorf("%s: Fence = %d, %v, writes %v; want %d, writes %v", c.name, got, err, f.writes, c.want, c.writes)
			}
		})
	}
}
