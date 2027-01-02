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

package publish

import (
	"context"
	"log/slog"
	"maps"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/thc1006/dra-voip/internal/reconcile"
)

// NodeEvents creates Events about a Node in namespace default, each
// reason and subject at most once a minute unless dropped.
type NodeEvents struct {
	client corev1client.EventsGetter
	node   string

	mu     sync.Mutex
	sent   map[string]time.Time     // by reason and subject
	unsent map[string]*corev1.Event // by the same, each as first tried
}

// NewNodeEvents returns the NodeEvents of node.
func NewNodeEvents(client corev1client.EventsGetter, node string) *NodeEvents {
	return &NodeEvents{client: client, node: node, sent: map[string]time.Time{}, unsent: map[string]*corev1.Event{}}
}

// Send creates an Event of type typ with reason and message, unless one
// with reason and subject went out less than a minute ago. It gives the
// API server up to TAPI and logs a failure to create it, and reports
// whether the Event went out, now or then. After a failure, a Send of the
// same message tries the same Event again, by its name, and one of another
// message replaces it.
func (e *NodeEvents) Send(ctx context.Context, typ, reason, subject, message string) bool {
	key := reason + "/" + subject
	e.mu.Lock()
	if time.Since(e.sent[key]) < time.Minute {
		e.mu.Unlock()
		return true
	}
	ev := e.unsent[key]
	if ev == nil || ev.Message != message {
		now := metav1.Now()
		ev = &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: e.node + "." + rand.String(10), Namespace: metav1.NamespaceDefault},
			InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: "Node", Name: e.node},
			Reason:         reason, Message: message, Type: typ,
			Source:         corev1.EventSource{Component: "dra-voip-node", Host: e.node},
			FirstTimestamp: now, LastTimestamp: now, Count: 1,
		}
		e.unsent[key] = ev
	}
	e.mu.Unlock()
	return e.create(ctx, key, ev)
}

// Resend tries the Events that failed so far again, until one fails.
func (e *NodeEvents) Resend(ctx context.Context) {
	e.mu.Lock()
	unsent := maps.Clone(e.unsent)
	e.mu.Unlock()
	for key, ev := range unsent {
		e.mu.Lock()
		kept := e.unsent[key] == ev
		e.mu.Unlock()
		if kept && !e.create(ctx, key, ev) {
			return
		}
	}
}

// Drop forgets the last Event with reason and subject, sent or failed, so
// that the next Send creates one.
func (e *NodeEvents) Drop(reason, subject string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.sent, reason+"/"+subject)
	delete(e.unsent, reason+"/"+subject)
}

// create creates ev, unsent under key, and reports whether it is there.
func (e *NodeEvents) create(ctx context.Context, key string, ev *corev1.Event) bool {
	ctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	defer cancel()
	// The client writes to the object it creates.
	_, err := e.client.Events(ev.Namespace).Create(ctx, ev.DeepCopy(), metav1.CreateOptions{})
	// An earlier try may have stored it without an answer in time.
	if err != nil && !apierrors.IsAlreadyExists(err) {
		slog.Warn("event not recorded", "reason", ev.Reason, "err", err)
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	// Dropped or replaced in the meantime, it does not count as the last one.
	if e.unsent[key] == ev {
		e.sent[key] = time.Now()
		delete(e.unsent, key)
	}
	return true
}
