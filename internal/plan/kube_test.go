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
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// fakeEO serves one record, and more in a list, and keeps what was written;
// err, when set, fails every call.
type fakeEO struct {
	eo               *v1alpha1.EndpointOwnership
	more             []v1alpha1.EndpointOwnership
	created, updated []*v1alpha1.EndpointOwnership
	err              error
}

func (f *fakeEO) List(context.Context, metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error) {
	return &v1alpha1.EndpointOwnershipList{Items: append([]v1alpha1.EndpointOwnership{*f.eo}, f.more...)}, f.err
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
	c := NewClient(nil, &fakeEO{eo: labEO()}, nil)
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

// A record has its OlderOwner conflicts that are not acknowledged.
func TestKubeClientOlderOwner(t *testing.T) {
	e := labEO()
	all := []v1alpha1.Conflict{{NodeName: "w2", Reason: endpoint.OlderOwner}, {NodeName: "w3", Reason: endpoint.OlderOwner},
		{NodeName: "w4", Reason: "ForeignMachine"}, {NodeName: "w5", MachineUUID: uuidB, Reason: endpoint.OlderOwner}}
	e.Status.Conflicts = all
	r, err := NewClient(nil, &fakeEO{eo: e}, nil).Get(t.Context(), "lab.10.77.0.11")
	if want := []v1alpha1.Conflict{all[1], all[3]}; err != nil || !slices.Equal(r.OlderOwner, want) {
		t.Errorf("OlderOwner %v, %v; want %v, as conflictAck is 1", r.OlderOwner, err, want)
	}
}

// List returns every record with all its owners and retired blocks.
func TestKubeClientListsAll(t *testing.T) {
	second := labEO()
	second.Name = "lab.10.77.0.12"
	second.Spec.Owners = append(second.Spec.Owners, v1alpha1.Owner{MachineUUID: uuidB, NodeName: "w2", Incarnation: 2, Reason: "transfer"})
	second.Status.RetiredBlocks = append(second.Status.RetiredBlocks, v1alpha1.RetiredBlock{Name: "ep-2"})
	rs, err := NewClient(nil, &fakeEO{eo: labEO(), more: []v1alpha1.EndpointOwnership{*second}}, nil).List(t.Context())
	if err != nil || len(rs) != 2 {
		t.Fatalf("List = %d records, %v; want 2", len(rs), err)
	}
	r, want := rs[1], map[string]bool{"ep-1": true, "ep-2": false}
	if r.Name != second.Name || len(r.Owners) != 2 || ownerNode(r) != "w2" || !reflect.DeepEqual(r.RetiredClean, want) {
		t.Errorf("second record %+v, want %s on w2 with retired blocks %v", r, second.Name, want)
	}
}

func TestKubeClientUpdatePutsWholeObject(t *testing.T) {
	f := &fakeEO{eo: labEO()}
	c := NewClient(nil, f, nil)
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
	if err := NewClient(nil, f, nil).Create(t.Context(), r); err != nil {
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
		f := &fakeEO{eo: labEO()}
		c := NewClient(nil, f, nil)
		r, err := c.Get(t.Context(), "lab.10.77.0.11")
		if err != nil {
			t.Fatal(err)
		}
		f.err = tc.err
		_, gerr := c.Get(t.Context(), "x")
		cerr, uerr := c.Create(t.Context(), &Record{}), c.Update(t.Context(), r)
		if !errors.Is(gerr, tc.want) || !errors.Is(cerr, tc.want) || !errors.Is(uerr, tc.want) {
			t.Errorf("%v: Get %v, Create %v, Update %v; want %v", tc.err, gerr, cerr, uerr, tc.want)
		}
		if _, err := c.List(t.Context()); !errors.Is(err, tc.err) {
			t.Errorf("List: %v, want %v", err, tc.err)
		}
	}
}

func TestKubeClientSystemUUID(t *testing.T) {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w1"}, Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{SystemUUID: uuidA}}}
	c := NewClient(fake.NewClientset(n), nil, nil)
	got, err := c.SystemUUID(t.Context(), "w1")
	if err != nil || got != uuidA {
		t.Errorf("SystemUUID = %q, %v; want %s", got, err, uuidA)
	}
	if got, err := c.SystemUUID(t.Context(), "w2"); !apierrors.IsNotFound(err) {
		t.Errorf("SystemUUID of no Node = %q, %v; want NotFound", got, err)
	}
}

// Reports asks the API server for dra-voip-node's Events of a reason
// about the Node, and returns their messages.
func TestKubeClientReports(t *testing.T) {
	kc := fake.NewClientset(&corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "w1.1", Namespace: metav1.NamespaceDefault}, Message: "m1"},
		&corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "w1.2", Namespace: metav1.NamespaceDefault}, Message: "m2"})
	got, err := NewClient(kc, nil, nil).Reports(t.Context(), "w1", endpoint.ReenrollReason)
	if want := []string{"m1", "m2"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Reports = %q, %v; want %q", got, err, want)
	}
	want := "involvedObject.kind=Node,involvedObject.name=w1,reason=ReenrollNeeded,source=dra-voip-node"
	if a, ok := kc.Actions()[0].(k8stesting.ListAction); !ok || a.GetListRestrictions().Fields.String() != want {
		t.Errorf("request %+v, want a list with fields %s", kc.Actions()[0], want)
	}
	if _, err := NewClient(kc, nil, nil).Reports(t.Context(), "", endpoint.ReenrollReason); err != nil {
		t.Fatal(err)
	}
	want = "involvedObject.kind=Node,reason=ReenrollNeeded,source=dra-voip-node"
	if a, ok := kc.Actions()[1].(k8stesting.ListAction); !ok || a.GetListRestrictions().Fields.String() != want {
		t.Errorf("request %+v, want a list with fields %s", kc.Actions()[1], want)
	}
	kc.PrependReactor("list", "events", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, errDown })
	if got, err := NewClient(kc, nil, nil).Reports(t.Context(), "w1", endpoint.ReenrollReason); !errors.Is(err, errDown) {
		t.Errorf("Reports = %q, %v; want %v", got, err, errDown)
	}
}

type fakeEpochs []v1alpha1.RelayEpochSpec

func (f fakeEpochs) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	l := &v1alpha1.RelayEpochList{}
	for _, s := range f {
		l.Items = append(l.Items, v1alpha1.RelayEpoch{Spec: s})
	}
	return l, nil
}

// failEpochs fails every List with err.
type failEpochs struct{ err error }

func (f failEpochs) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	return &v1alpha1.RelayEpochList{}, f.err
}

// claim is a ResourceClaim allocated device in pool, used by pods.
func claim(uid, driver, pool, device string, pods ...string) *resourceapi.ResourceClaim {
	c := &resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{Name: uid, Namespace: "ns", UID: types.UID(uid)},
		Status: resourceapi.ResourceClaimStatus{Allocation: &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
			Results: []resourceapi.DeviceRequestAllocationResult{{Request: "r", Driver: driver, Pool: pool, Device: device}}}}}}
	for _, p := range pods {
		c.Status.ReservedFor = append(c.Status.ReservedFor, resourceapi.ResourceClaimConsumerReference{Resource: "pods", Name: p, UID: types.UID(p)})
	}
	return c
}

func TestKubeClientClaims(t *testing.T) {
	re := fakeEpochs{{Node: "w1", Block: "ep-9", ClaimUID: "c-other-block"}, {Node: "w2", Block: "ep-1", ClaimUID: "c-other-node"},
		{Node: "w1", Block: "ep-2", ClaimUID: "c-both"}, {Node: "w1", Block: "ep-1", ClaimUID: "c-epoch"}}
	worker := claim("c-alloc", endpoint.DriverName, "w1", "ep-1")
	worker.Status.ReservedFor = []resourceapi.ResourceClaimConsumerReference{{APIGroup: "example.com", Resource: "workers", Name: "w"}}
	kc := fake.NewClientset(claim("c-both", endpoint.DriverName, "w1", "ep-2", "relay-0", "relay-1"), worker,
		claim("c-other-driver", "other.example.com", "w1", "ep-1", "x"), claim("c-other-pool", endpoint.DriverName, "w2", "ep-1", "y"),
		claim("c-other-device", endpoint.DriverName, "w1", "ep-9", "z"), &resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{Name: "a-pending", Namespace: "ns"}})
	uids, pods, err := NewClient(kc, nil, re).Claims(t.Context(), "w1", []string{"ep-1", "ep-2"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"c-alloc", "c-both", "c-epoch"}; !reflect.DeepEqual(uids, want) {
		t.Errorf("uids %q, want %q", uids, want)
	}
	if want := []string{"ns/relay-0", "ns/relay-1"}; !reflect.DeepEqual(pods, want) {
		t.Errorf("pods %q, want %q", pods, want)
	}
}

func TestKubeClientClaimsEpochPods(t *testing.T) {
	re := fakeEpochs{{Node: "w1", Block: "ep-1", ClaimUID: "c-failed", PodUID: "p-failed"},
		{Node: "w1", Block: "ep-2", ClaimUID: "c-running", PodUID: "relay-0"}, {Node: "w1", Block: "ep-9", ClaimUID: "c-other", PodUID: "p-other"}}
	pod := func(name, uid string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", UID: types.UID(uid)},
			Spec: corev1.PodSpec{NodeName: "w1"}, Status: corev1.PodStatus{Phase: phase}}
	}
	// relay-1 failed and lost its reservation; relay-0 still holds one.
	kc := fake.NewClientset(claim("c-failed", endpoint.DriverName, "w1", "ep-1"), claim("c-running", endpoint.DriverName, "w1", "ep-2", "relay-0"),
		pod("relay-1", "p-failed", corev1.PodFailed), pod("relay-0", "relay-0", corev1.PodRunning),
		pod("relay-9", "p-other", corev1.PodFailed), pod("unrelated", "p-x", corev1.PodFailed))
	_, pods, err := NewClient(kc, nil, re).Claims(t.Context(), "w1", []string{"ep-1", "ep-2"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ns/relay-0", "ns/relay-1"}; !reflect.DeepEqual(pods, want) {
		t.Errorf("pods %q, want %q", pods, want)
	}
	for _, a := range kc.Actions() {
		if l, ok := a.(k8stesting.ListAction); ok && a.GetResource().Resource == "pods" && l.GetListRestrictions().Fields.String() != "spec.nodeName=w1" {
			t.Errorf("pods listed with fields %q, want spec.nodeName=w1", l.GetListRestrictions().Fields)
		}
	}
}

// relay-b holds the claim; relay-a, Failed, is found by its RelayEpoch.
func TestKubeClientClaimsSorted(t *testing.T) {
	re := fakeEpochs{{Node: "w1", Block: "ep-1", ClaimUID: "c-1", PodUID: "p-a"}}
	kc := fake.NewClientset(claim("c-2", endpoint.DriverName, "w1", "ep-1", "relay-b"),
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-a", Namespace: "ns", UID: "p-a"},
			Spec: corev1.PodSpec{NodeName: "w1"}, Status: corev1.PodStatus{Phase: corev1.PodFailed}})
	_, pods, err := NewClient(kc, nil, re).Claims(t.Context(), "w1", []string{"ep-1"})
	if want := []string{"ns/relay-a", "ns/relay-b"}; err != nil || !reflect.DeepEqual(pods, want) {
		t.Errorf("Claims pods %q, %v; want %q", pods, err, want)
	}
}

func TestKubeClientClaimsListErrors(t *testing.T) {
	boom := errors.New("list failed")
	for _, tc := range []struct {
		resource string
		re       Epochs
	}{
		{"relayepochs", failEpochs{boom}},
		{"resourceclaims", fakeEpochs{}},
		{"pods", fakeEpochs{}},
	} {
		t.Run(tc.resource, func(t *testing.T) {
			kc := fake.NewClientset()
			kc.PrependReactor("list", tc.resource, func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, boom
			})
			_, _, err := NewClient(kc, nil, tc.re).Claims(t.Context(), "w1", []string{"ep-1"})
			if !errors.Is(err, boom) {
				t.Errorf("Claims error %v, want %v", err, boom)
			}
		})
	}
}
