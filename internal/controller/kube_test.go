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
	"reflect"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

type fakeRecords struct {
	list *v1alpha1.EndpointOwnershipList
	w    *watch.FakeWatcher
	put  chan *v1alpha1.EndpointOwnership
	err  error
	hold chan struct{} // if not nil, List waits until it is closed
}

func (f *fakeRecords) List(context.Context, metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error) {
	if f.hold != nil {
		<-f.hold
	}
	return f.list.DeepCopy(), nil
}

func (f *fakeRecords) Watch(context.Context, metav1.ListOptions) (watch.Interface, error) {
	return f.w, nil
}

func (f *fakeRecords) UpdateStatus(_ context.Context, eo *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error) {
	f.put <- eo
	return eo, f.err
}

// The fake watch sends no initial events.
func (f *fakeRecords) IsWatchListSemanticsUnSupported() bool { return true }

func pending(rv string) *v1alpha1.EndpointOwnership {
	return &v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "lab.10.77.0.11", ResourceVersion: rv},
		Spec: v1alpha1.EndpointOwnershipSpec{Realm: "lab", LocalIP: "10.77.0.11"},
		Status: v1alpha1.EndpointOwnershipStatus{Generation: 4, WriteID: "w", WitnessRequest: v1alpha1.WitnessRequest{Nonce: nonce2},
			Witness: v1alpha1.Witness{Nonce: nonce1, Source: v1alpha1.WitnessSourceKamailio, KamailioToken: "t", ReadTime: "r",
				Counts: []v1alpha1.WitnessCount{{SetID: 1, Dialogs: 2}}, Unattributed: 3}}}
}

func watching(t *testing.T, resync time.Duration) (*Kube, *fakeRecords, <-chan Ownership) {
	t.Helper()
	f := &fakeRecords{list: &v1alpha1.EndpointOwnershipList{ListMeta: metav1.ListMeta{ResourceVersion: "1"},
		Items: []v1alpha1.EndpointOwnership{*pending("1")}}, w: watch.NewFake(), put: make(chan *v1alpha1.EndpointOwnership, 4)}
	k, err := NewKube(f, fake.NewClientset().CoreV1(), "dra-voip-system", "voip-controller-abc")
	if err != nil {
		t.Fatal(err)
	}
	k.resync = resync
	ctx, cancel := context.WithCancel(t.Context())
	ch, err := k.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); <-k.stopped })
	return k, f, ch
}

// Synced is false until Watch's informer has listed the records.
func TestKubeSynced(t *testing.T) {
	f := &fakeRecords{list: &v1alpha1.EndpointOwnershipList{ListMeta: metav1.ListMeta{ResourceVersion: "1"}},
		w: watch.NewFake(), hold: make(chan struct{})}
	k, err := NewKube(f, fake.NewClientset().CoreV1(), "dra-voip-system", "voip-controller-abc")
	if err != nil {
		t.Fatal(err)
	}
	if k.Synced() {
		t.Error("synced before Watch")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := k.Watch(ctx); err != nil {
		t.Fatal(err)
	}
	if k.Synced() {
		t.Error("synced before the records were listed")
	}
	close(f.hold)
	if !cache.WaitForCacheSync(ctx.Done(), k.Synced) {
		t.Error("not synced 10 s after the records were listed")
	}
	cancel()
	<-k.stopped
}

func next(t *testing.T, ch <-chan Ownership) Ownership {
	t.Helper()
	select {
	case o := <-ch:
		return o
	case <-time.After(10 * time.Second):
		t.Fatal("no record from the informer")
	}
	return Ownership{}
}

func putOf(t *testing.T, f *fakeRecords) *v1alpha1.EndpointOwnership {
	t.Helper()
	select {
	case eo := <-f.put:
		return eo
	case <-time.After(10 * time.Second):
		t.Fatal("no PUT")
	}
	return nil
}

func TestAnswerPutsWholeStatus(t *testing.T) {
	k, f, ch := watching(t, 0)
	o := next(t, ch)
	if o != (Ownership{Name: "lab.10.77.0.11", ResourceVersion: "1", RequestNonce: nonce2, WitnessNonce: nonce1}) {
		t.Fatalf("got %+v", o)
	}
	if err := k.Answer(t.Context(), o.Name, "1", Witness{Nonce: nonce2, Source: v1alpha1.WitnessSourceNone, ReadTime: "2026-12-08T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	want := pending("1")
	want.Status.Witness = v1alpha1.Witness{Nonce: nonce2, Source: v1alpha1.WitnessSourceNone, ReadTime: "2026-12-08T00:00:00Z"}
	if got := putOf(t, f); !reflect.DeepEqual(got, want) {
		t.Errorf("put %+v\nwant %+v", got, want)
	}
}

func TestAnswerStaleRVConflicts(t *testing.T) {
	k, f, ch := watching(t, 0)
	next(t, ch)
	f.w.Modify(pending("2"))
	if o := next(t, ch); o.ResourceVersion != "2" {
		t.Fatalf("got %+v", o)
	}
	for _, rv := range []string{"1", "3"} {
		if err := k.Answer(t.Context(), "lab.10.77.0.11", rv, Witness{Nonce: nonce2}); !errors.Is(err, ErrConflict) {
			t.Errorf("rv %s: %v", rv, err)
		}
	}
	if err := k.Answer(t.Context(), "lab.10.77.0.99", "2", Witness{Nonce: nonce2}); !errors.Is(err, ErrConflict) {
		t.Errorf("unknown record: %v", err)
	}
	select {
	case eo := <-f.put:
		t.Fatalf("put %+v", eo)
	default:
	}
	f.err = apierrors.NewConflict(schema.GroupResource{Group: "dra.voip", Resource: "endpointownerships"}, "lab.10.77.0.11", errors.New("changed"))
	if err := k.Answer(t.Context(), "lab.10.77.0.11", "2", Witness{Nonce: nonce2}); !errors.Is(err, ErrConflict) {
		t.Errorf("409: %v", err)
	}
	putOf(t, f)
	f.err = apierrors.NewTimeoutError("slow", 1)
	if err := k.Answer(t.Context(), "lab.10.77.0.11", "2", Witness{Nonce: nonce2}); err == nil || errors.Is(err, ErrConflict) {
		t.Errorf("504: %v", err)
	}
	putOf(t, f)
}

func TestResyncResendsPending(t *testing.T) {
	_, _, ch := watching(t, 50*time.Millisecond)
	a, b := next(t, ch), next(t, ch)
	if a != b || a.ResourceVersion != "1" {
		t.Errorf("first %+v, then %+v", a, b)
	}
}

func TestWarnEventOnOwnPod(t *testing.T) {
	cs := fake.NewClientset()
	if _, err := NewKube(&fakeRecords{}, cs.CoreV1(), "", "voip-controller-abc"); err == nil {
		t.Error("no namespace accepted")
	}
	k, err := NewKube(&fakeRecords{}, cs.CoreV1(), "dra-voip-system", "voip-controller-abc")
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Warn(t.Context(), "WitnessSourceNone", "no Kamailio"); err != nil {
		t.Fatal(err)
	}
	evs, err := cs.CoreV1().Events("dra-voip-system").List(t.Context(), metav1.ListOptions{})
	if err != nil || len(evs.Items) != 1 {
		t.Fatalf("%v, %v", evs, err)
	}
	e := evs.Items[0]
	if o := e.InvolvedObject; o.Kind != "Pod" || o.Namespace != "dra-voip-system" || o.Name != "voip-controller-abc" ||
		e.Type != "Warning" || e.Reason != "WitnessSourceNone" || e.Message != "no Kamailio" || e.Source.Component != "voip-controller" {
		t.Errorf("event %+v", e)
	}
}

func TestWarnEpochEvent(t *testing.T) {
	cs := fake.NewClientset()
	k, err := NewKube(&fakeRecords{}, cs.CoreV1(), "dra-voip-system", "voip-controller-abc")
	if err != nil {
		t.Fatal(err)
	}
	re := &v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: "re-1", UID: "u1"}}
	if err := k.WarnEpoch(t.Context(), re, "NotBlockOwner", "m"); err != nil {
		t.Fatal(err)
	}
	evs, err := cs.CoreV1().Events("default").List(t.Context(), metav1.ListOptions{})
	if err != nil || len(evs.Items) != 1 {
		t.Fatalf("%v, %v", evs, err)
	}
	want := corev1.ObjectReference{APIVersion: "dra.voip/v1alpha1", Kind: "RelayEpoch", Name: "re-1", UID: "u1"}
	if e := evs.Items[0]; e.InvolvedObject != want || e.Type != "Warning" || e.Reason != "NotBlockOwner" {
		t.Errorf("event %+v, want a Warning about %+v", e, want)
	}
}

func TestResyncEveryFiveSeconds(t *testing.T) {
	k, err := NewKube(&fakeRecords{}, fake.NewClientset().CoreV1(), "dra-voip-system", "voip-controller-abc")
	if err != nil || k.resync != 5*time.Second {
		t.Errorf("resync %v, %v", k.resync, err)
	}
}
