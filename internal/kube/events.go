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

package kube

import (
	"cmp"
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
)

// Events creates Events about Object, from Component: in Object's
// namespace, or in default if it has none.
type Events struct {
	Client    typedcorev1.EventsGetter
	Object    corev1.ObjectReference
	Component string
}

// Warn creates a Warning Event.
func (e Events) Warn(ctx context.Context, reason, message string) error {
	return e.create(ctx, corev1.EventTypeWarning, reason, message)
}

// Note creates a Normal Event.
func (e Events) Note(ctx context.Context, reason, message string) error {
	return e.create(ctx, corev1.EventTypeNormal, reason, message)
}

func (e Events) create(ctx context.Context, typ, reason, message string) error {
	now, ns := metav1.Now(), cmp.Or(e.Object.Namespace, metav1.NamespaceDefault)
	ev := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{GenerateName: e.Object.Name + ".", Namespace: ns},
		InvolvedObject: e.Object, Reason: reason, Message: message, Type: typ,
		Source: corev1.EventSource{Component: e.Component}, FirstTimestamp: now, LastTimestamp: now, Count: 1,
	}
	_, err := e.Client.Events(ns).Create(ctx, ev, metav1.CreateOptions{})
	return err
}
