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
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeEO serves one record and keeps what was written; err, when set,
// fails every call.
type fakeEO struct {
	eo               *v1alpha1.EndpointOwnership
	created, updated []*v1alpha1.EndpointOwnership
	err              error
}

func (f *fakeEO) List(context.Context, metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error) {
	return &v1alpha1.EndpointOwnershipList{Items: []v1alpha1.EndpointOwnership{*f.eo}}, f.err
}

func (f *fakeEO) Get(context.Context, string) (*v1alpha1.EndpointOwnership, error) {
	return f.eo.DeepCopy(), f.err
}

func (f *fakeEO) Create(_ context.Context, eo *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error) {
	f.created = append(f.created, eo)
	return eo, f.err
}

func (f *fakeEO) Update(_ context.Context, eo *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error) {
	f.updated = append(f.updated, eo)
	return eo, f.err
}

func labEO() *v1alpha1.EndpointOwnership {
	return &v1alpha1.EndpointOwnership{
		ObjectMeta: metav1.ObjectMeta{Name: "lab.10.77.0.11", ResourceVersion: "7", Finalizers: []string{Finalizer}},
		Spec: v1alpha1.EndpointOwnershipSpec{Realm: "lab", LocalIP: "10.77.0.11", IPFamily: "IPv4", ConflictAck: 1,
			Blocks: []v1alpha1.BlockEntry{{Name: labA1, AdvertisedIP: "10.77.0.11"}},
			Owners: []v1alpha1.Owner{{MachineUUID: uuidA, NodeName: "w1", Incarnation: 1, Reason: "enroll", At: "t0"}}},
		Status: v1alpha1.EndpointOwnershipStatus{Generation: 3, Conflicts: []v1alpha1.Conflict{{NodeName: "w2"}, {NodeName: "w2"}},
			RetiredBlocks: []v1alpha1.RetiredBlock{{Name: "ep-1", Clean: true}}},
	}
}

func TestKubeClientGetConverts(t *testing.T) {
	c := NewClient(nil, &fakeEO{eo: labEO()})
	r, err := c.Get(t.Context(), "lab.10.77.0.11")
	if err != nil {
		t.Fatal(err)
	}
	want := &Record{Name: "lab.10.77.0.11", ResourceVersion: "7", Finalizers: []string{Finalizer},
		Realm: "lab", LocalIP: "10.77.0.11", IPFamily: "IPv4", ConflictAck: 1, Conflicts: 2,
		Owners:       []Owner{{MachineUUID: uuidA, NodeName: "w1", Incarnation: 1, Reason: "enroll", At: "t0"}},
		Blocks:       []v1alpha1.BlockEntry{{Name: labA1, AdvertisedIP: "10.77.0.11"}},
		RetiredClean: map[string]bool{"ep-1": true}}
	if !reflect.DeepEqual(r, want) {
		t.Errorf("Get:\n%+v\nwant\n%+v", r, want)
	}
	rs, err := c.List(t.Context())
	if err != nil || len(rs) != 1 || !reflect.DeepEqual(rs[0], want) {
		t.Errorf("List: %+v, %v; want %+v", rs, err, want)
	}
}

func TestKubeClientUpdatePutsWholeObject(t *testing.T) {
	f := &fakeEO{eo: labEO()}
	c := NewClient(nil, f)
	r, err := c.Get(t.Context(), "lab.10.77.0.11")
	if err != nil {
		t.Fatal(err)
	}
	r.Owners = append(r.Owners, Owner{MachineUUID: uuidB, NodeName: "w2", Incarnation: 2, Reason: "transfer"})
	r.ConflictAck, r.Realm = 2, "changed"
	r.Blocks = append(r.Blocks, v1alpha1.BlockEntry{Name: "ep-2"})
	if err := c.Update(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	want := labEO()
	want.Spec.Owners = append(want.Spec.Owners, v1alpha1.Owner{MachineUUID: uuidB, NodeName: "w2", Incarnation: 2, Reason: "transfer"})
	want.Spec.ConflictAck = 2
	want.Spec.Blocks = append(want.Spec.Blocks, v1alpha1.BlockEntry{Name: "ep-2"})
	if len(f.updated) != 1 || !reflect.DeepEqual(f.updated[0], want) {
		t.Errorf("Update put %+v, want %+v", f.updated, want)
	}
	r.ResourceVersion = "8"
	if err := c.Update(t.Context(), r); !errors.Is(err, ErrConflict) {
		t.Errorf("Update at a resourceVersion not read: %v, want ErrConflict", err)
	}
}

func TestKubeClientCreate(t *testing.T) {
	f := &fakeEO{eo: labEO()}
	o := Owner{MachineUUID: uuidA, NodeName: "w1", Incarnation: 1, Reason: "enroll", At: "t0"}
	r := &Record{Name: "lab.10.77.0.11", Finalizers: []string{Finalizer}, Realm: "lab", LocalIP: "10.77.0.11", IPFamily: "IPv4", Owners: []Owner{o}}
	if err := NewClient(nil, f).Create(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	want := labEO()
	want.ResourceVersion, want.Spec.ConflictAck, want.Status = "", 0, v1alpha1.EndpointOwnershipStatus{}
	want.Spec.Blocks = []v1alpha1.BlockEntry{}
	if len(f.created) != 1 || !reflect.DeepEqual(f.created[0], want) {
		t.Errorf("Create posted %+v, want %+v", f.created, want)
	}
}

func TestKubeClientErrorsMap(t *testing.T) {
	gr := schema.GroupResource{Group: "dra.voip", Resource: "endpointownerships"}
	for _, tc := range []struct {
		err, want error
	}{
		{apierrors.NewNotFound(gr, "x"), ErrNotFound},
		{apierrors.NewAlreadyExists(gr, "x"), ErrExists},
		{apierrors.NewConflict(gr, "x", errors.New("changed")), ErrConflict},
	} {
		c := NewClient(nil, &fakeEO{eo: labEO(), err: tc.err})
		_, gerr := c.Get(t.Context(), "x")
		cerr := c.Create(t.Context(), &Record{})
		if !errors.Is(gerr, tc.want) || !errors.Is(cerr, tc.want) {
			t.Errorf("%v: Get %v, Create %v; want %v", tc.err, gerr, cerr, tc.want)
		}
	}
}

func TestKubeClientSystemUUID(t *testing.T) {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w1"}, Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{SystemUUID: uuidA}}}
	got, err := NewClient(fake.NewClientset(n), nil).SystemUUID(t.Context(), "w1")
	if err != nil || got != uuidA {
		t.Errorf("SystemUUID = %q, %v; want %s", got, err, uuidA)
	}
}
