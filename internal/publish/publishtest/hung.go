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

// Package publishtest has fakes for tests that send Events through publish.
package publishtest

import (
	"context"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	resourcev1client "k8s.io/client-go/kubernetes/typed/resource/v1"
)

// HungClient is a fake clientset whose Node Gets wait until their ctx ends
// while HangGets is set, whose ResourceSlice lists do while HangSlices is,
// and whose Event creates do so once they stored the Event while HangEvents
// is, as against an API server that does not answer. While SlowStops is
// set, the Stop of a ResourceSlice watch takes 2.5 s.
type HungClient struct {
	*fake.Clientset
	HangGets, HangEvents, HangSlices, SlowStops atomic.Bool
}

// NewHungClient returns a HungClient of objects.
func NewHungClient(objects ...runtime.Object) *HungClient {
	return &HungClient{Clientset: fake.NewClientset(objects...)}
}

// CoreV1 is the clientset's, with the Node Gets and Event creates above.
func (c *HungClient) CoreV1() corev1client.CoreV1Interface {
	return hungCore{c.Clientset.CoreV1(), c}
}

// ResourceV1 is the clientset's, with the ResourceSlice lists above.
func (c *HungClient) ResourceV1() resourcev1client.ResourceV1Interface {
	return hungResource{c.Clientset.ResourceV1(), c}
}

type hungResource struct {
	resourcev1client.ResourceV1Interface
	c *HungClient
}

func (h hungResource) ResourceSlices() resourcev1client.ResourceSliceInterface {
	return hungSlices{h.ResourceV1Interface.ResourceSlices(), h.c}
}

type hungSlices struct {
	resourcev1client.ResourceSliceInterface
	c *HungClient
}

func (s hungSlices) List(ctx context.Context, opts metav1.ListOptions) (*resourceapi.ResourceSliceList, error) {
	if s.c.HangSlices.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.ResourceSliceInterface.List(ctx, opts)
}

func (s hungSlices) Watch(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
	w, err := s.ResourceSliceInterface.Watch(ctx, opts)
	if err != nil {
		return nil, err
	}
	return slowWatch{w, s.c}, nil
}

type slowWatch struct {
	watch.Interface
	c *HungClient
}

func (w slowWatch) Stop() {
	if w.c.SlowStops.Load() {
		time.Sleep(2500 * time.Millisecond)
	}
	w.Interface.Stop()
}

type hungCore struct {
	corev1client.CoreV1Interface
	c *HungClient
}

func (h hungCore) Nodes() corev1client.NodeInterface {
	return hungNodes{h.CoreV1Interface.Nodes(), h.c}
}

func (h hungCore) Events(ns string) corev1client.EventInterface {
	return hungEvents{h.CoreV1Interface.Events(ns), h.c}
}

type hungEvents struct {
	corev1client.EventInterface
	c *HungClient
}

func (e hungEvents) Create(ctx context.Context, ev *corev1.Event, opts metav1.CreateOptions) (*corev1.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err // the fake clientset ignores ctx
	}
	ev, err := e.EventInterface.Create(ctx, ev, opts)
	if e.c.HangEvents.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return ev, err
}

type hungNodes struct {
	corev1client.NodeInterface
	c *HungClient
}

func (n hungNodes) Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Node, error) {
	if n.c.HangGets.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return n.NodeInterface.Get(ctx, name, opts)
}
