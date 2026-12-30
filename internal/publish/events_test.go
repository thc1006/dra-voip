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
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/publish/publishtest"
)

func TestNodeEventsOncePerMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := fake.NewClientset()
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

// An Event that the API server stored without an answer in time is not
// created a second time.
func TestNodeEventsStoredUnanswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := publishtest.NewHungClient()
		client.HangEvents.Store(true)
		e := NewNodeEvents(client.CoreV1(), node)
		send := func() bool {
			return e.Send(t.Context(), corev1.EventTypeWarning, "BlockNotPublished", "ep-a", "ep-a collides")
		}
		if send() {
			t.Error("Send without an answer = true, want false")
		}
		client.HangEvents.Store(false)
		if !send() {
			t.Error("Send of the stored Event = false, want true")
		}
		if got := nodeReasons(t, client.Clientset); !slices.Equal(got, []string{"BlockNotPublished"}) {
			t.Errorf("Events %q, want one BlockNotPublished", got)
		}
	})
}

// An Event of another message replaces one that was not sent, also when the
// replaced one goes out after all.
func TestNodeEventsOtherMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := publishtest.NewHungClient()
		client.HangEvents.Store(true)
		e := NewNodeEvents(client.CoreV1(), node)
		const key = "BlockNotPublished/ep-a"
		e.Send(t.Context(), corev1.EventTypeWarning, "BlockNotPublished", "ep-a", "ep-a collides with ep-b")
		first := e.unsent[key]
		e.Send(t.Context(), corev1.EventTypeWarning, "BlockNotPublished", "ep-a", "ep-a collides with ep-c")
		if got := nodeReasons(t, client.Clientset); len(got) != 2 {
			t.Errorf("Events %q, want one for each message", got)
		}
		client.HangEvents.Store(false)
		if !e.create(t.Context(), key, first) {
			t.Error("create of the stored Event = false, want true")
		}
		if ev := e.unsent[key]; ev == nil || ev.Message != "ep-a collides with ep-c" {
			t.Errorf("unsent %+v, want the Event of the second message", ev)
		}
	})
}

// Two Sends at once try the same Event, and the client of each writes to
// the object it gets (needs -race).
func TestNodeEventsConcurrent(t *testing.T) {
	var both sync.WaitGroup
	both.Add(2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		both.Done()
		both.Wait()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	e := NewNodeEvents(client.CoreV1(), node)
	var sends sync.WaitGroup
	for range 2 {
		sends.Go(func() {
			if e.Send(t.Context(), corev1.EventTypeWarning, "BlockNotPublished", "ep-a", "ep-a collides") {
				t.Error("Send of a refused Event = true, want false")
			}
		})
	}
	sends.Wait()
}
