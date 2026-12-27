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
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Records is what the controller uses of the EndpointOwnership API;
// *kube.EO is one.
type Records interface {
	List(ctx context.Context, opts metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error)
	Watch(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error)
	UpdateStatus(ctx context.Context, eo *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error)
}

// resync sends every record again this often, a safety net for an event
// that was missed and for a failed answer whose record then did not change.
const resync = 5 * time.Second

// Kube is the Client over the API server. Events name the controller's
// own Pod.
type Kube struct {
	records Records
	events  kube.Events
	resync  time.Duration

	mu sync.Mutex
	// The records as last sent, by name.
	seen map[string]*v1alpha1.EndpointOwnership
	// stopped is closed when the informer has stopped.
	stopped chan struct{}
	// The informer's HasSynced, once Watch has started it.
	synced func() bool
}

// NewKube returns the Client of the controller running in Pod
// podNamespace/podName.
func NewKube(records Records, events typedcorev1.EventsGetter, podNamespace, podName string) (*Kube, error) {
	if podNamespace == "" || podName == "" {
		return nil, errors.New("POD_NAMESPACE and POD_NAME must name the controller's Pod")
	}
	pod := corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Namespace: podNamespace, Name: podName}
	ev := kube.Events{Client: events, Object: pod, Component: "voip-controller"}
	return &Kube{records: records, events: ev, resync: resync, seen: map[string]*v1alpha1.EndpointOwnership{}}, nil
}

// Watch runs an informer of the records until ctx ends.
func (k *Kube) Watch(ctx context.Context) (<-chan Ownership, error) {
	lw := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
			return k.records.List(ctx, o)
		},
		WatchFuncWithContext: k.records.Watch,
	}
	inf := cache.NewSharedIndexInformer(cache.ToListWatcherWithWatchListSemantics(lw, k.records),
		&v1alpha1.EndpointOwnership{}, k.resync, cache.Indexers{})
	ch := make(chan Ownership)
	send := func(obj any) {
		eo, ok := obj.(*v1alpha1.EndpointOwnership)
		if !ok {
			return
		}
		k.mu.Lock()
		k.seen[eo.Name] = eo
		k.mu.Unlock()
		select {
		case ch <- Ownership{Name: eo.Name, ResourceVersion: eo.ResourceVersion,
			RequestNonce: eo.Status.WitnessRequest.Nonce, WitnessNonce: eo.Status.Witness.Nonce}:
		case <-ctx.Done():
		}
	}
	_, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { send(obj) },
		UpdateFunc: func(_, obj any) { send(obj) },
	})
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	k.synced = inf.HasSynced
	k.mu.Unlock()
	k.stopped = make(chan struct{})
	go func() {
		defer close(k.stopped)
		inf.RunWithContext(ctx)
	}()
	return ch, nil
}

// Synced reports whether Watch's informer has listed the records.
func (k *Kube) Synced() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.synced != nil && k.synced()
}

// Answer puts the record as last sent with status.witness replaced by w,
// which leaves no Kamailio token or counts of an earlier witness.
func (k *Kube) Answer(ctx context.Context, name, rv string, w Witness) error {
	k.mu.Lock()
	eo := k.seen[name]
	k.mu.Unlock()
	if eo == nil || eo.ResourceVersion != rv {
		return fmt.Errorf("%s at %s: %w", name, rv, ErrConflict)
	}
	eo = eo.DeepCopy()
	eo.Status.Witness = v1alpha1.Witness{Nonce: w.Nonce, Source: w.Source, KamailioToken: w.KamailioToken, ReadTime: w.ReadTime}
	_, err := k.records.UpdateStatus(ctx, eo)
	if apierrors.IsConflict(err) {
		return fmt.Errorf("%s: %w: %w", name, ErrConflict, err)
	}
	return err
}

// Warn creates a Warning Event about the controller's Pod.
func (k *Kube) Warn(ctx context.Context, reason, message string) error {
	return k.events.Warn(ctx, reason, message)
}

// WarnEpoch creates a Warning Event about RelayEpoch re.
func (k *Kube) WarnEpoch(ctx context.Context, re *v1alpha1.RelayEpoch, reason, message string) error {
	ev := k.events
	ev.Object = corev1.ObjectReference{APIVersion: v1alpha1.SchemeGroupVersion.String(), Kind: "RelayEpoch", Name: re.Name, UID: re.UID}
	return ev.Warn(ctx, reason, message)
}

// Note creates a Normal Event about the controller's Pod.
func (k *Kube) Note(ctx context.Context, reason, message string) error {
	return k.events.Note(ctx, reason, message)
}
