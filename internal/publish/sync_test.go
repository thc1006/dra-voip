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
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/publish/publishtest"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// published is the slices the helper writes for entries in generation
// gen, owned by the Node with UID uid-1.
func published(entries []Entry, gen int64) []*resourceapi.ResourceSlice {
	pool := Resources(node, entries).Pools[node]
	var out []*resourceapi.ResourceSlice
	for i, s := range pool.Slices {
		out = append(out, &resourceapi.ResourceSlice{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("%s-g%d-%d", node, gen, i),
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Node", Name: node, UID: "uid-1", Controller: new(true)}}},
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
	pool, owner, realm := published([]Entry{a}, 1), published([]Entry{a}, 1), published([]Entry{a}, 1)
	pool[0].Spec.Pool.Name = "worker-b"
	owner[0].OwnerReferences[0].UID = "uid-0"
	realm[0].Spec.Devices[0].Attributes["realm"] = resourceapi.DeviceAttribute{StringValue: new("lab2")}
	var many []Entry
	for i := range endpoint.DevicesPerSlice + 1 {
		many = append(many, entry(t, i, "Available"))
	}
	twice := published(many, 1)
	twice[1].Spec.Devices = append(twice[1].Spec.Devices, twice[0].Spec.Devices[0])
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
		"other pool":            {[]Entry{a}, pool, []string{"slice " + node + `-g1-0 is in pool "worker-b", want "worker-a"`}},
		"earlier Node":          {[]Entry{a}, owner, []string{"slice " + node + "-g1-0 is not owned by Node worker-a with UID uid-1"}},
		"other realm":           {[]Entry{a}, realm, []string{"device " + a.Name + " has other attributes"}},
		"published twice":       {many, twice, []string{"device " + many[0].Name + " is published twice"}},
	} {
		if got := differences(node, "uid-1", Resources(node, c.want).Pools[node], c.got); !slices.Equal(got, c.diff) {
			t.Errorf("%s: %q, want %q", name, got, c.diff)
		}
	}
}

// TestOutOfSyncAfterTenSeconds publishes a block as Prepared while its
// slice keeps it Starting, then puts the slice right.
func TestOutOfSyncAfterTenSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := entry(t, 0, "Available"), entry(t, 1, "Starting")
		client := fake.NewClientset()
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
// slice: /readyz waits until the slices show up, for each new plugin,
// and for a new Node until they are the new Node's.
func TestReadyOnlyOnceSlicesSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entries := []Entry{entry(t, 0, "Available")}
		client := fake.NewClientset()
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
		if got := readyz(p); got != http.StatusServiceUnavailable {
			t.Errorf("a new plugin, the earlier Node's slices: /readyz %d, want 503", got)
		}
		for _, s := range published(entries, 2) {
			s.OwnerReferences[0].UID = "uid-2"
			if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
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
		client := fake.NewClientset()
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

// TestRepublishWhenDeleted deletes the node's slices twice, the second
// time within 30 s: Watch asks for the next Publish once. Out of sync,
// it asks again 30 s after the first time.
func TestRepublishWhenDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entries := []Entry{entry(t, 0, "Prepared")}
		client := fake.NewClientset()
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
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
		if !p.Again() {
			t.Fatal("after the deletion: Again false, want true")
		}
		if err := p.Publish(t.Context(), "uid-1", entries); err != nil {
			t.Fatal(err)
		}
		if p.Again() {
			t.Error("after Publish: Again true, want false")
		}
		deleteSlices()
		if p.Again() {
			t.Error("after a second deletion within 30 s: Again true, want false")
		}
		time.Sleep(25 * time.Second)
		synctest.Wait()
		if p.Again() {
			t.Error("out of sync, 28 s after the first deletion was seen: Again true, want false")
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if !p.Again() {
			t.Error("out of sync, 33 s after the first deletion was seen: Again false, want true")
		}
	})
}

// TestRepublishAfterStateChange prepares a block and deletes the node's
// slices before the next round publishes it: no publication after the
// Prepare shows the block Available.
func TestRepublishAfterStateChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := entry(t, 0, "Available")
		nd := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: node, UID: "uid-1"}}
		client := fake.NewClientset()
		if _, err := client.CoreV1().Nodes().Create(t.Context(), nd, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		created := published([]Entry{a}, 1)
		for _, s := range created {
			if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		plugin := &fakePlugin{}
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return plugin, nil })
		if err := p.Publish(t.Context(), "uid-1", []Entry{a}); err != nil {
			t.Fatal(err)
		}
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		a.State = "Prepared"
		for _, s := range created {
			if err := client.ResourceV1().ResourceSlices().Delete(t.Context(), s.Name, metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if err := p.Publish(t.Context(), "uid-1", []Entry{a}); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range plugin.publications() {
			got = append(got, taints(r.Pools[node].Slices[0].Devices[0]))
		}
		if want := []string{"", "dra.voip/state=Prepared:NoSchedule"}; !slices.Equal(got, want) {
			t.Errorf("published the block with taints %q, want %q", got, want)
		}
	})
}

// TestNotReadyWhileComparisonsWait has a Publish hold p.mu while its
// PublishResources waits, so that Watch cannot compare the slices. A
// goroutine waiting on a mutex does not let synctest move time, so the
// test runs in real time.
func TestNotReadyWhileComparisonsWait(t *testing.T) {
	entries := []Entry{entry(t, 0, "Prepared")}
	client := fake.NewClientset()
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
// API server neither stores nor answers an Event create for a while.
func TestOutOfSyncEventAfterTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := entry(t, 0, "Starting")
		client := publishtest.NewHungClient()
		client.HangEvents.Store(true)
		client.PrependReactor("create", "events", func(k8stesting.Action) (bool, runtime.Object, error) {
			return client.HangEvents.Load(), nil, errors.New("not stored")
		})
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

// The slices go out of sync, back and out again while the API server takes
// no Event: only the last Event is sent then, with its own time.
func TestOutOfSyncEventAfterEarlierOnes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := entry(t, 0, "Starting")
		client := fake.NewClientset()
		var down atomic.Bool
		down.Store(true)
		client.PrependReactor("create", "events", func(k8stesting.Action) (bool, runtime.Object, error) {
			return down.Load(), nil, errors.New("no API server")
		})
		for _, s := range published([]Entry{a}, 1) {
			if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
		e := NewNodeEvents(client.CoreV1(), node)
		go p.Watch(t.Context(), client, e)
		var inSync time.Time
		for _, state := range []string{"Prepared", "Starting", "Prepared"} {
			a.State = state
			if err := p.Publish(t.Context(), "uid-1", []Entry{a}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(staleAfter + 4*time.Second)
			if state == "Starting" {
				inSync = time.Now()
			}
		}
		down.Store(false)
		e.Resend(t.Context())
		time.Sleep(3 * time.Second)
		synctest.Wait()
		list, err := client.CoreV1().Events(metav1.NamespaceDefault).List(t.Context(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if evs := list.Items; len(evs) != 1 || evs[0].Reason != "ResourceSliceOutOfSync" || !evs[0].FirstTimestamp.After(inSync) {
			t.Errorf("Events %+v, want the last ResourceSliceOutOfSync", evs)
		}
	})
}

// The slices go out of sync, back and out again within a minute, and each
// change gets its Event.
func TestOutOfSyncAgainWithinMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := entry(t, 0, "Starting")
		client := fake.NewClientset()
		for _, s := range published([]Entry{a}, 1) {
			if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		for _, state := range []string{"Prepared", "Starting", "Prepared"} {
			a.State = state
			if err := p.Publish(t.Context(), "uid-1", []Entry{a}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(staleAfter + 4*time.Second)
			synctest.Wait()
		}
		want := []string{"ResourceSliceInSync", "ResourceSliceOutOfSync", "ResourceSliceOutOfSync"}
		if got := nodeReasons(t, client); !slices.Equal(got, want) {
			t.Errorf("Events %q, want %q", got, want)
		}
	})
}

// TestNotReadyWhileWatchSilent has the watch deliver nothing, as from an
// API server that stopped answering: /readyz turns to 503 with its reason
// once nothing came for over silentAfter, and back to 200 after the
// next list, which a watch that ended expired brings.
func TestNotReadyWhileWatchSilent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entries := []Entry{entry(t, 0, "Available")}
		client := fake.NewClientset()
		for _, s := range published(entries, 1) {
			if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		watchers := make(chan *watch.FakeWatcher, 4)
		client.PrependWatchReactor("resourceslices", func(k8stesting.Action) (bool, watch.Interface, error) {
			w := watch.NewFakeWithChanSize(1, false)
			watchers <- w
			return true, w, nil
		})
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
		if err := p.Publish(t.Context(), "uid-1", entries); err != nil {
			t.Fatal(err)
		}
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		time.Sleep(silentAfter - time.Second)
		synctest.Wait()
		if got := readyz(p); got != http.StatusOK {
			t.Errorf("no watch event for %s: /readyz %d, want 200", silentAfter-time.Second, got)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if why := p.Unready(); !strings.Contains(why, "no ResourceSlice list or watch event") {
			t.Errorf("no watch event for %s: unready %q, want that reason", silentAfter+time.Second, why)
		}
		(<-watchers).Error(&apierrors.NewResourceExpired("too old resource version").ErrStatus)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if got := readyz(p); got != http.StatusOK {
			t.Errorf("after the list that follows an expired watch: /readyz %d, want 200", got)
		}
	})
}

// TestWaitTaintNewestGeneration waits for a Prepared block that an older
// generation shows Prepared and the newest shows Cooling: WaitTaint gives
// up after 2*TAPI.
func TestWaitTaintNewestGeneration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := entry(t, 0, "Prepared")
		client := fake.NewClientset()
		created := published([]Entry{a}, 1)
		a.State = "Cooling"
		for _, s := range append(created, published([]Entry{a}, 2)...) {
			if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		start := time.Now()
		err := p.WaitTaint(t.Context(), a.Name, "Prepared")
		if d := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || d != 2*reconcile.TAPI {
			t.Errorf("WaitTaint(Prepared) = %v after %v, want %v after %v", err, d, context.DeadlineExceeded, 2*reconcile.TAPI)
		}
	})
}

// TestWaitTaintWakes has WaitTaint return once Watch sees the block's
// slice go from Available to Prepared.
func TestWaitTaintWakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := entry(t, 0, "Available")
		client := fake.NewClientset()
		s := published([]Entry{a}, 1)[0]
		if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		done := make(chan error, 1)
		go func() { done <- p.WaitTaint(t.Context(), a.Name, "Prepared") }()
		time.Sleep(time.Second)
		synctest.Wait()
		if len(done) > 0 {
			t.Fatalf("WaitTaint(Prepared) = %v while the slice shows the block Available", <-done)
		}
		a.State = "Prepared"
		s.Spec.Devices = published([]Entry{a}, 1)[0].Spec.Devices
		if _, err := client.ResourceV1().ResourceSlices().Update(t.Context(), s, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(done) == 0 {
			t.Fatal("WaitTaint(Prepared) still waits after the slice shows the block Prepared")
		}
		if err := <-done; err != nil {
			t.Errorf("WaitTaint(Prepared) = %v, want nil", err)
		}
	})
}

// TestWaitTaintReadsAPI has the store show the block Prepared and the API
// Available: WaitTaint lists once and gives up after 2*TAPI.
func TestWaitTaintReadsAPI(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := entry(t, 0, "Prepared")
		client := fake.NewClientset()
		s := published([]Entry{a}, 1)[0]
		if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), s, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		client.PrependWatchReactor("resourceslices", func(k8stesting.Action) (bool, watch.Interface, error) {
			return true, watch.NewFake(), nil
		})
		p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
		go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
		time.Sleep(time.Second)
		synctest.Wait()
		a.State = "Available"
		s.Spec.Devices = published([]Entry{a}, 1)[0].Spec.Devices
		if _, err := client.ResourceV1().ResourceSlices().Update(t.Context(), s, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		client.ClearActions()
		start := time.Now()
		err := p.WaitTaint(t.Context(), a.Name, "Prepared")
		if d := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || d != 2*reconcile.TAPI {
			t.Errorf("WaitTaint(Prepared) = %v after %v, want %v after %v", err, d, context.DeadlineExceeded, 2*reconcile.TAPI)
		}
		if got := client.Actions(); len(got) != 1 || !got[0].Matches("list", "resourceslices") {
			t.Errorf("WaitTaint asked the API %v, want one List of the slices", got)
		}
	})
}

// watched returns a client with the node's slice, which shows the block
// Prepared, and a Publisher whose Watch has seen it.
func watched(t *testing.T) (*fake.Clientset, *Publisher, string) {
	a := entry(t, 0, "Prepared")
	client := fake.NewClientset()
	if _, err := client.ResourceV1().ResourceSlices().Create(t.Context(), published([]Entry{a}, 1)[0], metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
	go p.Watch(t.Context(), client, NewNodeEvents(client.CoreV1(), node))
	time.Sleep(time.Second)
	synctest.Wait()
	return client, p, a.Name
}

// TestWaitTaintListFails has every List fail: WaitTaint gives up after
// 2*TAPI with the List's error.
func TestWaitTaintListFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, p, block := watched(t)
		refused := errors.New("connection refused")
		client.PrependReactor("list", "resourceslices", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, refused })
		start := time.Now()
		err := p.WaitTaint(t.Context(), block, "Prepared")
		if d := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, refused) || d != 2*reconcile.TAPI {
			t.Errorf("WaitTaint(Prepared) = %v after %v, want %v and %v after %v", err, d, context.DeadlineExceeded, refused, 2*reconcile.TAPI)
		}
	})
}

// TestWaitTaintListsAgain has the first List fail: WaitTaint returns with
// the second, relistAfter later.
func TestWaitTaintListsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, p, block := watched(t)
		lists := 0
		client.PrependReactor("list", "resourceslices", func(k8stesting.Action) (bool, runtime.Object, error) {
			lists++
			return lists == 1, nil, errors.New("connection reset")
		})
		start := time.Now()
		err := p.WaitTaint(t.Context(), block, "Prepared")
		if d := time.Since(start); err != nil || lists != 2 || d != relistAfter {
			t.Errorf("WaitTaint(Prepared) = %v after %v and %d Lists, want nil after %v and 2", err, d, lists, relistAfter)
		}
	})
}

// TestWaitTaintListOptions checks that WaitTaint lists the node's own
// slices, with no resourceVersion, which asks for their latest state.
func TestWaitTaintListOptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, p, block := watched(t)
		var got []metav1.ListOptions
		client.PrependReactor("list", "resourceslices", func(a k8stesting.Action) (bool, runtime.Object, error) {
			got = append(got, a.(k8stesting.ListActionImpl).ListOptions)
			return false, nil, nil
		})
		if err := p.WaitTaint(t.Context(), block, "Prepared"); err != nil {
			t.Fatal(err)
		}
		want := []metav1.ListOptions{{FieldSelector: "spec.driver=dra.voip,spec.nodeName=" + node}}
		if !slices.Equal(got, want) {
			t.Errorf("WaitTaint listed with %+v, want %+v", got, want)
		}
	})
}

// TestReadyWhileNoAPIServerAnswers ends the first watch, and has each later
// request fail in one way. /readyz stays 200 for 10 minutes if no API server
// answers, and turns to 503 if one does, or if the watch stays open and
// brings nothing. The deadline of a read for WaitTaint does not count.
func TestReadyWhileNoAPIServerAnswers(t *testing.T) {
	// One of them spaces errors by a time from outside the bubble.
	handlers := utilruntime.ErrorHandlers
	utilruntime.ErrorHandlers = nil
	t.Cleanup(func() { utilruntime.ErrorHandlers = handlers })
	fails := func(err error) roundTrip {
		return func(*http.Request) (*http.Response, error) { return nil, err }
	}
	answers := func(code int) roundTrip {
		return func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: code, Header: http.Header{"Retry-After": {"30"}}, Body: http.NoBody}, nil
		}
	}
	for _, c := range []struct {
		name  string
		later roundTrip
		open  bool // the first watch does not end
		ready bool
	}{
		{name: "connection refused", later: fails(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}), ready: true},
		{name: "unknown host", later: fails(&net.DNSError{Err: "no such host", IsNotFound: true}), ready: true},
		{name: "dial timeout", later: func(r *http.Request) (*http.Response, error) {
			select {
			case <-r.Context().Done():
			case <-time.After(30 * time.Second):
			}
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
		}, ready: true},
		{name: "EOF", later: fails(io.EOF), ready: true},
		{name: "503", later: answers(http.StatusServiceUnavailable), ready: true},
		{name: "429", later: answers(http.StatusTooManyRequests)},
		{name: "403", later: answers(http.StatusForbidden)},
		{name: "200 without a slice", later: func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader("<html>"))}, nil
		}},
		{name: "silent watch", open: true, later: func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entries := []Entry{entry(t, 0, "Available")}
				slices := watchList(t, published(entries, 1))
				away := make(chan struct{})
				cfg := &rest.Config{Host: "http://api.invalid", Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
					select {
					case <-away:
						return c.later(r)
					default:
					}
					body, w := io.Pipe()
					go func() {
						_, _ = w.Write(slices)
						select {
						case <-away:
						case <-r.Context().Done():
						}
						if c.open {
							<-r.Context().Done()
						}
						_ = w.Close()
					}()
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: body}, nil
				})}
				kube, err := kubernetes.NewForConfig(cfg)
				if err != nil {
					t.Fatal(err)
				}
				p := NewPublisher(t.Context(), node, discard, func(context.Context, types.UID) (Plugin, error) { return &fakePlugin{}, nil })
				if err := p.WatchClient(cfg); err != nil {
					t.Fatal(err)
				}
				if err := p.Publish(t.Context(), "uid-1", entries); err != nil {
					t.Fatal(err)
				}
				go p.Watch(t.Context(), kube, NewNodeEvents(fake.NewClientset().CoreV1(), node))
				time.Sleep(5 * time.Second)
				synctest.Wait()
				if why := p.Unready(); why != "" {
					t.Fatalf("with the slices listed: unready %q, want ready", why)
				}
				close(away)
				ready := true
				for range 60 {
					ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
					_, _ = p.read(ctx)
					<-ctx.Done()
					cancel()
					synctest.Wait()
					ready = ready && p.Unready() == ""
				}
				if ready != c.ready {
					t.Errorf("ready for 10 minutes: %v, unready then %q; want %v", ready, p.Unready(), c.ready)
				}
			})
		})
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// watchList returns the events of a watch that begins with slices.
func watchList(t *testing.T, slices []*resourceapi.ResourceSlice) []byte {
	var b bytes.Buffer
	add := func(typ watch.EventType, s *resourceapi.ResourceSlice) {
		s.SetGroupVersionKind(resourceapi.SchemeGroupVersion.WithKind("ResourceSlice"))
		s.ResourceVersion = "5"
		if err := json.NewEncoder(&b).Encode(map[string]any{"type": typ, "object": s}); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range slices {
		add(watch.Added, s)
	}
	add(watch.Bookmark, &resourceapi.ResourceSlice{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{metav1.InitialEventsAnnotationKey: "true"}}})
	return b.Bytes()
}
