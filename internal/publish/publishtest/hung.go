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

package publishtest

import (
	"context"
	"sync/atomic"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
)

// HungClient is a clientset of EventsClient whose Node Gets wait until
// their ctx ends while HangGets is set, as against an API server that
// does not answer.
type HungClient struct {
	*fake.Clientset
	HangGets atomic.Bool
}

// NewHungClient returns a HungClient of objects.
func NewHungClient(objects ...runtime.Object) *HungClient {
	return &HungClient{Clientset: EventsClient(objects...)}
}

// CoreV1 is the clientset's, with Node Gets that wait while HangGets is set.
func (c *HungClient) CoreV1() corev1client.CoreV1Interface {
	return hungCore{c.Clientset.CoreV1(), c}
}

type hungCore struct {
	corev1client.CoreV1Interface
	c *HungClient
}

func (h hungCore) Nodes() corev1client.NodeInterface {
	return hungNodes{h.CoreV1Interface.Nodes(), h.c}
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
