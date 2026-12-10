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
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// eventsClient is a fake client that names an Event from its
// GenerateName, as the API server does.
func eventsClient() *fake.Clientset {
	client := fake.NewClientset()
	n := 0
	client.PrependReactor("create", "events", func(a k8stesting.Action) (bool, runtime.Object, error) {
		ev := a.(k8stesting.CreateAction).GetObject().(*corev1.Event)
		n++
		ev.Name = fmt.Sprint(ev.GenerateName, n)
		return false, nil, nil
	})
	return client
}

func TestNodeEventsOncePerMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := eventsClient()
		e := NewNodeEvents(client.CoreV1(), node)
		e.Send(t.Context(), corev1.EventTypeWarning, "BlockNotPublished", "ep-a", "ep-a collides")
		e.Send(t.Context(), corev1.EventTypeWarning, "BlockNotPublished", "ep-a", "ep-a collides again")
		e.Send(t.Context(), corev1.EventTypeWarning, "BlockNotPublished", "ep-b", "ep-b collides")
		time.Sleep(time.Minute)
		e.Send(t.Context(), corev1.EventTypeWarning, "BlockNotPublished", "ep-a", "ep-a collides a minute later")
		list, err := client.CoreV1().Events(metav1.NamespaceDefault).List(t.Context(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, ev := range list.Items {
			if o := ev.InvolvedObject; o.Kind != "Node" || o.Name != node || ev.Type != corev1.EventTypeWarning || ev.Reason != "BlockNotPublished" {
				t.Errorf("Event %+v, want a BlockNotPublished Warning on Node %s", ev, node)
			}
			got = append(got, ev.Message)
		}
		slices.Sort(got)
		if want := []string{"ep-a collides", "ep-a collides a minute later", "ep-b collides"}; !slices.Equal(got, want) {
			t.Errorf("Events %q, want %q", got, want)
		}
	})
}
