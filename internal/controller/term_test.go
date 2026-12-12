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
	"strconv"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeTerms holds one ControlTerm, which Update writes only at its
// resourceVersion, as kube-apiserver does. before runs once, before the
// first Update.
type fakeTerms struct {
	ct     v1alpha1.ControlTerm
	before func(*v1alpha1.ControlTerm)
	writes []int64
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
	return f.ct.DeepCopy(), nil
}

func (f *fakeTerms) Update(_ context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	if f.before != nil {
		f.before(&f.ct)
		f.before = nil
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
		name    string
		before  func(*v1alpha1.ControlTerm)
		want    int64
		err     string
		writes  int
		current int64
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
	} {
		f := newFakeTerms(4)
		f.before = c.before
		got, err := raiseTerm(t.Context(), f, "kamailio-0")
		if got != c.want || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: raiseTerm = %d, %v; want %d, %q", c.name, got, err, c.want, c.err)
		}
		if len(f.writes) != c.writes || f.ct.Spec.Term != c.current {
			t.Errorf("%s: writes %v, term %d; want %d writes, term %d", c.name, f.writes, f.ct.Spec.Term, c.writes, c.current)
		}
	}
}
