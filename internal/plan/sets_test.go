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

package plan

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeSets keeps SetAuthorities in memory and answers as kube-apiserver
// does. read, when set, runs on the stored object at each Get, as the
// Kamailio executor would between two reads; meddle runs on it before
// each update, as voip-controller would.
type fakeSets struct {
	items   map[string]*v1alpha1.SetAuthority
	creates int
	updates int
	read    func(*v1alpha1.SetAuthority)
	meddle  func(*v1alpha1.SetAuthority)
}

var saResource = schema.GroupResource{Group: "dra.voip", Resource: "setauthorities"}

func (f *fakeSets) Get(_ context.Context, name string) (*v1alpha1.SetAuthority, error) {
	sa, ok := f.items[name]
	if !ok {
		return nil, apierrors.NewNotFound(saResource, name)
	}
	if f.read != nil {
		f.read(sa)
	}
	return sa.DeepCopy(), nil
}

func (f *fakeSets) Create(_ context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	f.creates++
	if _, ok := f.items[sa.Name]; ok {
		return nil, apierrors.NewAlreadyExists(saResource, sa.Name)
	}
	f.items[sa.Name] = sa.DeepCopy()
	return sa.DeepCopy(), nil
}

func (f *fakeSets) Update(_ context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	f.updates++
	old := f.items[sa.Name]
	if f.meddle != nil {
		f.meddle(old)
		old.ResourceVersion += "+"
	}
	if old.ResourceVersion != sa.ResourceVersion {
		return nil, apierrors.NewConflict(saResource, sa.Name, errors.New("changed"))
	}
	f.items[sa.Name] = sa.DeepCopy()
	f.items[sa.Name].ResourceVersion += "+"
	return sa.DeepCopy(), nil
}

// ackOnRead returns a read that acknowledges a set's revision, Matched, at
// the third read of that revision.
func ackOnRead() func(*v1alpha1.SetAuthority) {
	reads := map[string]int{}
	return func(sa *v1alpha1.SetAuthority) {
		k := fmt.Sprintf("%s/%d", sa.Name, sa.Spec.Revision)
		if reads[k]++; reads[k] == 3 {
			sa.Status = v1alpha1.SetAuthorityStatus{Revision: sa.Spec.Revision, ReadBack: "Matched"}
		}
	}
}

func TestAddBlockWaitsForSets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, f := labCluster(t)
		ack := ackOnRead()
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}}
		sets.read = func(sa *v1alpha1.SetAuthority) {
			if len(f.records[recA].Blocks) > 0 && sa.Status.ReadBack != "Matched" {
				t.Errorf("%s read without an acknowledgement after the blocks were added", sa.Name)
			}
			ack(sa)
		}
		planned := out.Records[0].Blocks
		added, err := AddBlock(t.Context(), f, sets, out, recA)
		if err != nil || len(added) != len(planned) {
			t.Fatalf("AddBlock = %d blocks, %v; want the plan's %d", len(added), err, len(planned))
		}
		for _, e := range planned {
			name := fmt.Sprintf("set-%d", e.KamailioSetID)
			want := v1alpha1.SetAuthoritySpec{SetID: e.KamailioSetID,
				Member: fmt.Sprintf("udp:%s:%d", e.GateIngress.BindIP, e.GateIngress.Port), Revision: 1}
			if sa := sets.items[name]; sa == nil || sa.Spec != want {
				t.Errorf("%s: %+v, want %+v", name, sa, want)
			}
		}

		// Run again, it finds every set and writes nothing.
		updates := f.updates
		if added, err := AddBlock(t.Context(), f, sets, out, recA); added != nil || err != nil ||
			sets.creates != len(planned) || f.updates != updates {
			t.Errorf("again: added %v, %v, %d creates, %d updates; want nothing written", added, err, sets.creates, f.updates)
		}
	})
}

// Blocks a record has without their sets, as added without witness
// source kamailio, get them when add-block runs again.
func TestAddBlockAddsMissingSets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, f := labCluster(t)
		if _, err := AddBlock(t.Context(), f, nil, out, recA); err != nil {
			t.Fatal(err)
		}
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}, read: ackOnRead()}
		if added, err := AddBlock(t.Context(), f, sets, out, recA); added != nil || err != nil {
			t.Fatalf("AddBlock = %v, %v; want nothing added", added, err)
		}
		if n := len(out.Records[0].Blocks); len(sets.items) != n {
			t.Errorf("%d sets, want one for each of the %d blocks", len(sets.items), n)
		}
	})
}

func TestAddBlockRefusesSet(t *testing.T) {
	for name, tc := range map[string]struct {
		have func(e v1alpha1.BlockEntry) v1alpha1.SetAuthoritySpec
		want string
	}{
		"other member": {func(e v1alpha1.BlockEntry) v1alpha1.SetAuthoritySpec {
			return v1alpha1.SetAuthoritySpec{SetID: e.KamailioSetID, Member: "udp:10.77.0.99:25001", Revision: 1}
		}, "has member udp:10.77.0.99:25001"},
		"retired": {func(e v1alpha1.BlockEntry) v1alpha1.SetAuthoritySpec {
			return v1alpha1.SetAuthoritySpec{SetID: e.KamailioSetID, Member: member(e), Disabled: true, Revision: 2}
		}, "is retired"},
	} {
		synctest.Test(t, func(t *testing.T) {
			out, f := labCluster(t)
			e := out.Records[0].Blocks[0]
			n := fmt.Sprintf("set-%d", e.KamailioSetID)
			sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{n: {Spec: tc.have(e)}}, read: ackOnRead()}
			sets.items[n].Name = n
			added, err := AddBlock(t.Context(), f, sets, out, recA)
			if err == nil || !strings.Contains(err.Error(), tc.want) || added != nil || f.updates != 0 {
				t.Errorf("%s: added %d, %d updates, %v; want nothing written and an error with %q", name, len(added), f.updates, err, tc.want)
			}
		})
	}
}

func TestAddBlockWithoutAck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		out, f := labCluster(t)
		sets := &fakeSets{items: map[string]*v1alpha1.SetAuthority{}}
		start := time.Now()
		added, err := AddBlock(t.Context(), f, sets, out, recA)
		if err == nil || !strings.Contains(err.Error(), "no acknowledgement") || added != nil || f.updates != 0 {
			t.Errorf("added %d, %d updates, %v; want nothing written and no acknowledgement", len(added), f.updates, err)
		}
		if waited := time.Since(start); waited != ackWait {
			t.Errorf("waited %v, want %v", waited, ackWait)
		}
	})
}

// retiredSet returns base-lab with block labA1 of recA retired and its set
// written by voip-controller, at revision 5.
func retiredSet(t *testing.T) (*fakeClient, *fakeSets, v1alpha1.SetAuthoritySpec) {
	t.Helper()
	out, f := labCluster(t)
	f.records[recA].Blocks = out.Records[0].Blocks
	if _, err := Retire(t.Context(), f, recA, labA1); err != nil {
		t.Fatal(err)
	}
	e := out.Records[0].Blocks[0]
	spec := v1alpha1.SetAuthoritySpec{SetID: e.KamailioSetID, Member: member(e), Revision: 5, Term: 2, ClaimUID: "claim-1", Drained: true}
	sa := &v1alpha1.SetAuthority{Spec: spec}
	sa.Name, sa.ResourceVersion = setName(e.KamailioSetID), "1"
	return f, &fakeSets{items: map[string]*v1alpha1.SetAuthority{sa.Name: sa}, read: ackOnRead()}, spec
}

func TestDisableSetWaitsForRetired(t *testing.T) {
	f, sets, _ := retiredSet(t)
	if did, err := DisableSet(t.Context(), f, sets, recA, labA1); did || !errors.Is(err, ErrNotRetired) || sets.updates != 0 {
		t.Errorf("DisableSet = %v, %v, %d updates; want ErrNotRetired and nothing written", did, err, sets.updates)
	}
}

func TestDisableSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, sets, want := retiredSet(t)
		f.records[recA].RetiredClean = map[string]bool{labA1: true}
		// voip-controller writes the set once in between.
		sets.meddle = func(sa *v1alpha1.SetAuthority) {
			sa.Spec.EndCalls++
			sa.Spec.Revision++
			sets.meddle = nil
		}
		if did, err := DisableSet(t.Context(), f, sets, recA, labA1); !did || err != nil {
			t.Fatalf("DisableSet = %v, %v; want true", did, err)
		}
		sa := sets.items[setName(want.SetID)]
		want.Disabled, want.EndCalls, want.Revision = true, 1, 7
		if sa.Spec != want || sa.Status.Revision != 7 || sets.updates != 2 {
			t.Errorf("after %d updates: spec %+v, status %+v; want %+v acknowledged", sets.updates, sa.Spec, sa.Status, want)
		}
		if did, err := DisableSet(t.Context(), f, sets, recA, labA1); did || err != nil || sets.updates != 2 {
			t.Errorf("again: %v, %v, %d updates; want nothing written", did, err, sets.updates)
		}
	})
}
