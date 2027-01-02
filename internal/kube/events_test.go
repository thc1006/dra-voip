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
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

// An Event about an object without a namespace is in default.
func TestEventsDefaultNamespace(t *testing.T) {
	kc := fake.NewClientset()
	node := corev1.ObjectReference{APIVersion: "v1", Kind: "Node", Name: "worker-a"}
	if err := (Events{Client: kc.CoreV1(), Object: node}).Warn(t.Context(), "R", "m"); err != nil {
		t.Fatal(err)
	}
	l, err := kc.CoreV1().Events(metav1.NamespaceDefault).List(t.Context(), metav1.ListOptions{})
	if err != nil || len(l.Items) != 1 || l.Items[0].InvolvedObject != node {
		t.Errorf("events in default %+v, %v; want one about the Node", l, err)
	}
}

// Warn creates a Warning Event and Note a Normal one, each about the
// object, from the component. The fake clientset does not fill in
// generateName, so each Event gets a clientset of its own.
func TestEvents(t *testing.T) {
	pod := corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Namespace: "kamailio", Name: "kamailio-0"}
	for typ, create := range map[string]func(Events, context.Context, string, string) error{
		corev1.EventTypeWarning: Events.Warn,
		corev1.EventTypeNormal:  Events.Note,
	} {
		kc := fake.NewClientset()
		if err := create(Events{Client: kc.CoreV1(), Object: pod, Component: "voip-kamailio-executor"}, t.Context(), "Opened", "admits calls"); err != nil {
			t.Fatal(err)
		}
		l, err := kc.CoreV1().Events("kamailio").List(t.Context(), metav1.ListOptions{})
		if err != nil || len(l.Items) != 1 {
			t.Fatalf("%s: events %+v, %v; want one", typ, l, err)
		}
		ev := l.Items[0]
		if ev.Type != typ || ev.InvolvedObject != pod || ev.Source.Component != "voip-kamailio-executor" || ev.Reason != "Opened" ||
			ev.Message != "admits calls" || ev.Count != 1 || ev.GenerateName != "kamailio-0." || ev.FirstTimestamp.IsZero() || ev.LastTimestamp.IsZero() {
			t.Errorf("event %+v; want a %s Event Opened about the Pod from voip-kamailio-executor", ev, typ)
		}
	}
}

func TestEventsReturnError(t *testing.T) {
	kc := fake.NewClientset()
	refused := errors.New("no create of events")
	kc.PrependReactor("create", "events", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, refused })
	e := Events{Client: kc.CoreV1(), Object: corev1.ObjectReference{Kind: "Node", Name: "worker-a"}}
	for name, err := range map[string]error{"Warn": e.Warn(t.Context(), "R", "m"), "Note": e.Note(t.Context(), "R", "m")} {
		if !errors.Is(err, refused) {
			t.Errorf("%s: %v, want the API server's refusal", name, err)
		}
	}
}
