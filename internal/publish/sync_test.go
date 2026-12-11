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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/publish/publishtest"
)

// published is the slices the helper writes for entries in generation gen.
func published(entries []Entry, gen int64) []*resourceapi.ResourceSlice {
	pool := Resources(node, entries).Pools[node]
	var out []*resourceapi.ResourceSlice
	for i, s := range pool.Slices {
		out = append(out, &resourceapi.ResourceSlice{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-g%d-%d", node, gen, i)},
			Spec: resourceapi.ResourceSliceSpec{Devices: s.Devices,
				Pool: resourceapi.ResourcePool{Name: node, Generation: gen, ResourceSliceCount: int64(len(pool.Slices))}}})
	}
	return out
}

func TestDifferences(t *testing.T) {
	a, b := entry(t, 0, "Available"), entry(t, 1, "Prepared")
	held := b
	held.State = "Starting"
	half := published([]Entry{a, b}, 2)
	half[0].Spec.Pool.ResourceSliceCount = 2
	for name, c := range map[string]struct {
		want []Entry
		got  []*resourceapi.ResourceSlice
		diff []string
	}{
		"same":                  {[]Entry{a, b}, published([]Entry{a, b}, 1), nil},
		"older generation left": {[]Entry{a, b}, append(published([]Entry{a}, 1), published([]Entry{a, b}, 2)...), nil},
		"deleted":               {[]Entry{a, b}, nil, []string{"0 slices of generation 0, want 1", "device " + a.Name + " is not published", "device " + b.Name + " is not published"}},
		"taint not updated":     {[]Entry{a, b}, published([]Entry{a, held}, 1), []string{"device " + b.Name + ` has taints "dra.voip/state=Starting:NoSchedule", want "dra.voip/state=Prepared:NoSchedule"`}},
		"device left out":       {[]Entry{a, b}, published([]Entry{a}, 1), []string{"device " + b.Name + " is not published"}},
		"device not expected":   {[]Entry{a}, published([]Entry{a, b}, 1), []string{"device " + b.Name + " is published, not expected"}},
		"slice of two":          {[]Entry{a, b}, half, []string{"slice " + node + "-g2-0 has resourceSliceCount 2, want 1"}},
	} {
		if got := differences(Resources(node, c.want).Pools[node], c.got); !slices.Equal(got, c.diff) {
			t.Errorf("%s: %q, want %q", name, got, c.diff)
		}
	}
}

// TestOutOfSyncAfterTenSeconds publishes a block as Prepared while its
// slice keeps it Starting, then puts the slice right.
func TestOutOfSyncAfterTenSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := entry(t, 0, "Available"), entry(t, 1, "Starting")
		client := publishtest.EventsClient()
		for _, s := range published([]Entry{a, b}, 1) {
			if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		if err := p.Publish(t.Context(), "uid-1", []Entry{a, b}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		b.State = "Prepared"
		if err := p.Publish(t.Context(), "uid-1", []Entry{a, b}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if got, reasons := readyz(p), nodeReasons(t, client); got != http.StatusOK || len(reasons) > 0 {
			t.Errorf("out of sync for 10 s: /readyz %d, Events %q; want 200 and none", got, reasons)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got, reasons := readyz(p), nodeReasons(t, client); got != http.StatusServiceUnavailable || !slices.Equal(reasons, []string{"ResourceSliceOutOfSync"}) {
			t.Errorf("out of sync for 12 s: /readyz %d, Events %q; want 503 and ResourceSliceOutOfSync", got, reasons)
		}
		for _, s := range published([]Entry{a, b}, 2) {
			if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got, reasons := readyz(p), nodeReasons(t, client); got != http.StatusOK || !slices.Equal(reasons, []string{"ResourceSliceInSync", "ResourceSliceOutOfSync"}) {
			t.Errorf("back in sync: /readyz %d, Events %q; want 200 and ResourceSliceInSync", got, reasons)
		}
	})
}

// TestReadyOnlyOnceSlicesSeen publishes through plugins that write no
// slice: /readyz waits until the slices show up, for each new plugin.
func TestReadyOnlyOnceSlicesSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entries := []Entry{entry(t, 0, "Available")}
		client := publishtest.EventsClient()
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		if err := p.Publish(t.Context(), "uid-1", entries); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if got := readyz(p); got != http.StatusServiceUnavailable {
			t.Errorf("no slice in the API 5 s after Publish: /readyz %d, want 503", got)
		}
		for _, s := range published(entries, 1) {
			if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := readyz(p); got != http.StatusOK {
			t.Errorf("the slices in the API: /readyz %d, want 200", got)
		}
		if err := p.Publish(t.Context(), "uid-2", entries); err != nil {
			t.Fatal(err)
		}
		if got := readyz(p); got != http.StatusServiceUnavailable {
			t.Errorf("a new plugin, before Watch looked again: /readyz %d, want 503", got)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := readyz(p); got != http.StatusOK {
			t.Errorf("a new plugin, the slices seen again: /readyz %d, want 200", got)
		}
	})
}

// TestRecordSliceChanges creates the node's slice with a Cooling block,
// updates it to Available and updates it again without a change, as a
// relist does: Watch records the two versions. The fake clientset keeps
// the resourceVersion it is given.
func TestRecordSliceChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		a := entry(t, 0, "Cooling")
		client := publishtest.EventsClient()
		p := NewPublisher(t.Context(), node, events.New(&log, "", 0, func() (int64, int64) { return 0, 0 }),
			func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		s := published([]Entry{a}, 1)[0]
		s.ResourceVersion = "1"
		if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		a.State = "Available"
		s.Spec.Devices, s.ResourceVersion = published([]Entry{a}, 1)[0].Spec.Devices, "2"
		for range 2 {
			if _, err := client.ResourceV1().ResourceSlices().Update(t.Context(), s, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second)
			synctest.Wait()
		}
		var want []string
		for _, c := range []struct{ rv, taints string }{{"1", "dra.voip/state=Cooling:NoSchedule"}, {"2", ""}} {
			d, _ := json.Marshal(map[string]any{"slice": s.Name, "resourceVersion": c.rv, "devices": map[string]string{a.Name: c.taints}})
			want = append(want, string(d))
		}
		if got := recorded(t, log.String(), "slice-seen"); !slices.Equal(got, want) {
			t.Errorf("slice-seen events %q, want %q", got, want)
		}
	})
}

// nodeReasons returns the sorted reasons of the Events client holds.
func nodeReasons(t *testing.T, client *fake.Clientset) []string {
	t.Helper()
	list, err := client.CoreV1().Events(metav1.NamespaceDefault).List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range list.Items {
		out = append(out, ev.Reason)
	}
	slices.Sort(out)
	return out
}

// TestRepublishWhenDeleted deletes the node's slices three times: once,
// again within 30 s, and once the Node has a new UID. Out of sync, they
// are published again 30 s after the first republication.
func TestRepublishWhenDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entries := []Entry{entry(t, 0, "Prepared")}
		nd := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: node, UID: "uid-1"}}
		client := publishtest.EventsClient()
		if _, err := client.CoreV1().Nodes().Create(t.Context(), nd, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		plugin := &fakePlugin{}
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return plugin, nil })
		if err := p.Publish(t.Context(), "uid-1", entries); err != nil {
			t.Fatal(err)
		}
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		deleteSlices := func() {
			for _, s := range published(entries, 1) {
				if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(2 * time.Second)
			for _, s := range published(entries, 1) {
				if err := client.ResourceV1().ResourceSlices().Delete(t.Context(), s.Name, metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(time.Second)
			synctest.Wait()
		}
		deleteSlices()
		if got := plugin.publications(); len(got) != 2 || fmt.Sprint(got[1]) != fmt.Sprint(got[0]) {
			t.Fatalf("after the deletion: published %d times, want the same pool twice", len(got))
		}
		deleteSlices()
		if got := plugin.publications(); len(got) != 2 {
			t.Errorf("after a second deletion within 30 s: published %d times, want 2", len(got))
		}
		time.Sleep(25 * time.Second)
		synctest.Wait()
		if got := plugin.publications(); len(got) != 2 {
			t.Errorf("out of sync, 28 s after the republication: published %d times, want 2", len(got))
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if got := plugin.publications(); len(got) != 3 {
			t.Errorf("out of sync, 33 s after the republication: published %d times, want 3", len(got))
		}
		nd.UID = "uid-2"
		if _, err := client.CoreV1().Nodes().Update(t.Context(), nd, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
		deleteSlices()
		if got := plugin.publications(); len(got) != 3 {
			t.Errorf("after a deletion for a Node with a new UID: published %d times, want 3", len(got))
		}
	})
}

// TestNotReadyWhileComparisonsWait has a Publish hold p.mu while its
// PublishResources waits, so that Watch cannot compare the slices. A
// goroutine waiting on a mutex does not let synctest move time, so the
// test runs in real time.
func TestNotReadyWhileComparisonsWait(t *testing.T) {
	entries := []Entry{entry(t, 0, "Prepared")}
	client := publishtest.EventsClient()
	for _, s := range published(entries, 1) {
		if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	plugin := &fakePlugin{}
	p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return plugin, nil })
	if err := p.Publish(t.Context(), "uid-1", entries); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	wg.Go(func() { p.Watch(ctx, client, NewNodeEvents(client.CoreV1(), node)) })
	waitReadyz(t, p, http.StatusOK, 3*time.Second)
	plugin.wait = make(chan struct{})
	release := sync.OnceFunc(func() { close(plugin.wait) })
	defer release()
	start := time.Now()
	wg.Go(func() {
		if err := p.Publish(ctx, "uid-1", entries); err != nil {
			t.Error(err)
		}
	})
	waitReadyz(t, p, http.StatusServiceUnavailable, staleAfter+3*time.Second)
	if d := time.Since(start); d < staleAfter-time.Second {
		t.Errorf("/readyz 503 %s after the comparisons stopped, want about %s", d, staleAfter)
	}
	release()
	waitReadyz(t, p, http.StatusOK, 3*time.Second)
}

// waitReadyz waits up to d for /readyz to answer code.
func waitReadyz(t *testing.T, p *Publisher, code int, d time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(d); readyz(p) != code; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("/readyz %d after %s, want %d", readyz(p), d, code)
		}
	}
}

// TestReadyzWhileRepublishWaits deletes the node's slices while the
// republication's Node Get waits, then puts them back.
func TestReadyzWhileRepublishWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entries := []Entry{entry(t, 0, "Prepared")}
		client := publishtest.NewHungClient()
		client.HangGets.Store(true)
		createSlices := func() {
			for _, s := range published(entries, 1) {
				if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
		}
		createSlices()
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
		if err := p.Publish(t.Context(), "uid-1", entries); err != nil {
			t.Fatal(err)
		}
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		if got := readyz(p); got != http.StatusOK {
			t.Fatalf("the slices in the API: /readyz %d, want 200", got)
		}
		for _, s := range published(entries, 1) {
			if err := client.ResourceV1().ResourceSlices().Delete(t.Context(), s.Name, metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(staleAfter + 2*time.Second)
		synctest.Wait()
		if got := readyz(p); got != http.StatusServiceUnavailable {
			t.Errorf("slices deleted %s ago, Node Get waiting: /readyz %d, want 503", staleAfter+2*time.Second, got)
		}
		createSlices()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := readyz(p); got != http.StatusOK {
			t.Errorf("slices back, Node Get still waiting: /readyz %d, want 200", got)
		}
	})
}

// TestReadyzWhileEventWaits puts a block's slice right while the
// ResourceSliceOutOfSync Event waits.
func TestReadyzWhileEventWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := entry(t, 0, "Starting")
		client := publishtest.NewHungClient()
		client.HangEvents.Store(true)
		for _, s := range published([]Entry{a}, 1) {
			if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		a.State = "Prepared"
		if err := p.Publish(t.Context(), "uid-1", []Entry{a}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(staleAfter + 2500*time.Millisecond)
		for _, s := range published([]Entry{a}, 2) {
			if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := readyz(p); got != http.StatusOK {
			t.Errorf("the slice put right while the Event waits: /readyz %d, want 200", got)
		}
	})
}

// TestOutOfSyncEventAfterTimeout keeps the slices out of sync while the
// API server answers no Event create for a while.
func TestOutOfSyncEventAfterTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := entry(t, 0, "Starting")
		client := publishtest.NewHungClient()
		client.HangEvents.Store(true)
		for _, s := range published([]Entry{a}, 1) {
			if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		a.State = "Prepared"
		if err := p.Publish(t.Context(), "uid-1", []Entry{a}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(staleAfter + 4*time.Second)
		synctest.Wait()
		client.HangEvents.Store(false)
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if got, reasons := readyz(p), nodeReasons(t, client.Clientset); got != http.StatusServiceUnavailable || !slices.Equal(reasons, []string{"ResourceSliceOutOfSync"}) {
			t.Errorf("Events answered again: /readyz %d, Events %q; want 503 and ResourceSliceOutOfSync", got, reasons)
		}
	})
}
