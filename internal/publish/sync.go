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
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/dynamic-resource-allocation/resourceslice"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// staleAfter is how long the node's slices may differ from its pool
// before /readyz fails (D10's threshold); republishEvery is the least
// time between two republications, the helper's own resync delay;
// silentAfter is two of the API server's bookmark periods plus
// staleAfter for the watch to reconnect; relistAfter is how long WaitTaint
// waits after a List that failed.
const (
	staleAfter     = 10 * time.Second
	republishEvery = 30 * time.Second
	silentAfter    = 2*time.Minute + staleAfter
	relistAfter    = 500 * time.Millisecond
)

// Watch records each change it sees of the node's slices, and compares
// them with the pool last published, through check, every second until
// ctx ends. Once a slice is deleted, as the kubelet deletes them when it
// starts, and while they are out of sync, republish asks for the next
// Publish. Each list and each watch event, bookmarks included, is noted
// for Unready.
func (p *Publisher) Watch(ctx context.Context, kube kubernetes.Interface, events *NodeEvents) {
	client := kube
	if p.client != nil {
		client = p.client
	}
	rs := client.ResourceV1().ResourceSlices()
	selector := fields.Set{"spec.nodeName": p.node, "spec.driver": endpoint.DriverName}.String()
	inf := cache.NewSharedIndexInformer(cache.ToListWatcherWithWatchListSemantics(&cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
			o.FieldSelector = selector
			l, err := rs.List(ctx, o)
			if err == nil {
				p.heard.Store(time.Now().UnixNano())
			}
			return l, err
		},
		WatchFuncWithContext: func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
			o.FieldSelector = selector
			w, err := rs.Watch(ctx, o)
			if err != nil {
				return nil, err
			}
			return p.listen(w), nil
		},
	}, client), &resourceapi.ResourceSlice{}, 0, cache.Indexers{})
	p.storeMu.Lock()
	p.store = inf.GetStore()
	p.read = func(ctx context.Context) ([]*resourceapi.ResourceSlice, error) {
		l, err := kube.ResourceV1().ResourceSlices().List(ctx, metav1.ListOptions{FieldSelector: selector})
		if err != nil {
			return nil, err
		}
		var out []*resourceapi.ResourceSlice
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
		return out, nil
	}
	p.storeMu.Unlock()
	var deleted atomic.Bool
	if _, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(o any) {
			p.recordSlice(o)
			p.wake()
		},
		UpdateFunc: func(old, o any) {
			// A relist updates every slice, changed or not.
			if old.(*resourceapi.ResourceSlice).ResourceVersion != o.(*resourceapi.ResourceSlice).ResourceVersion {
				p.recordSlice(o)
			}
			p.wake()
		},
		DeleteFunc: func(any) { deleted.Store(true) },
	}); err != nil {
		slog.Error("ResourceSlices not watched", "err", err)
		return
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { inf.RunWithContext(ctx) })
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if !inf.HasSynced() || !p.published.Load() {
			continue
		}
		p.silent.Store(time.Since(time.Unix(0, p.heard.Load())) > silentAfter)
		if deleted.Swap(false) || p.outOfSync.Load() {
			p.republish()
		}
		p.check(ctx, stored(inf.GetStore()), events)
	}
}

// WatchClient has Watch list and watch the slices with a client of its own,
// made from cfg, and note for Unready each request of it that no API server
// answers. Call it before Watch.
func (p *Publisher) WatchClient(cfg *rest.Config) error {
	cfg = rest.CopyConfig(cfg)
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return unanswered{rt, &p.heard} })
	var err error
	p.client, err = kubernetes.NewForConfig(cfg)
	return err
}

// unanswered sets at to the time of each request that gets no HTTP response,
// or a 5xx, as from a proxy in front of the API server. client-go does not
// return an error for each of these: a watch that times out is an empty one.
type unanswered struct {
	http.RoundTripper
	at *atomic.Int64
}

func (u unanswered) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := u.RoundTripper.RoundTrip(req)
	if err != nil || resp.StatusCode >= http.StatusInternalServerError {
		u.at.Store(time.Now().UnixNano())
	}
	return resp, err
}

// listen passes on the events of w and notes when each comes in, until w
// ends or the watch it returns is stopped.
func (p *Publisher) listen(w watch.Interface) watch.Interface {
	ch := make(chan watch.Event)
	pw := watch.NewProxyWatcher(ch)
	go func() {
		defer close(ch)
		defer w.Stop()
		for {
			var e watch.Event
			ok := false
			select {
			case e, ok = <-w.ResultChan():
			case <-pw.StopChan():
			}
			if !ok {
				return
			}
			p.heard.Store(time.Now().UnixNano())
			select {
			case ch <- e:
			case <-pw.StopChan():
				return
			}
		}
	}()
	return pw
}

// recordSlice writes a slice-seen event with the resourceVersion of the
// ResourceSlice o and the taints of each of its devices.
func (p *Publisher) recordSlice(o any) {
	s := o.(*resourceapi.ResourceSlice)
	devices := map[string]string{}
	for _, d := range s.Spec.Devices {
		devices[d.Name] = taints(d)
	}
	_ = p.rec.Record("slice-seen", map[string]any{"slice": s.Name, "resourceVersion": s.ResourceVersion, "devices": devices})
}

// wake ends the waits of WaitTaint for the next change.
func (p *Publisher) wake() {
	p.storeMu.Lock()
	defer p.storeMu.Unlock()
	close(p.changed)
	p.changed = make(chan struct{})
}

// WaitTaint waits until the newest generation of the node's slices in
// the API holds device with the dra.voip/state taint state, for up to
// 2*TAPI and not past ctx. It reads the API each time the slices Watch
// sees show the taint, and again relistAfter a read that failed.
func (p *Publisher) WaitTaint(ctx context.Context, device, state string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*reconcile.TAPI)
	defer cancel()
	var err error
	for {
		p.storeMu.Lock()
		store, read, changed := p.store, p.read, p.changed
		p.storeMu.Unlock()
		var again <-chan time.Time
		// The store may be behind the API.
		if store != nil && tainted(stored(store), device, state) {
			var got []*resourceapi.ResourceSlice
			if got, err = read(ctx); err == nil && tainted(got, device, state) {
				return nil
			}
			if err != nil {
				again = time.After(relistAfter)
			}
		}
		select {
		case <-changed:
		case <-again:
		case <-ctx.Done():
			return fmt.Errorf("device %s not shown with taint %s=%s: %w", device, stateKey, state, errors.Join(ctx.Err(), err))
		}
	}
}

// stored returns the slices in store.
func stored(store cache.Store) []*resourceapi.ResourceSlice {
	var out []*resourceapi.ResourceSlice
	for _, o := range store.List() {
		out = append(out, o.(*resourceapi.ResourceSlice))
	}
	return out
}

// tainted reports whether the newest generation of all holds device
// with the dra.voip/state taint state.
func tainted(all []*resourceapi.ResourceSlice, device, state string) bool {
	var gen int64
	for _, s := range all {
		gen = max(gen, s.Spec.Pool.Generation)
	}
	for _, s := range all {
		if s.Spec.Pool.Generation != gen {
			continue
		}
		for _, d := range s.Spec.Devices {
			if d.Name == device {
				return slices.ContainsFunc(d.Taints, func(t resourceapi.DeviceTaint) bool { return t.Key == stateKey && t.Value == state })
			}
		}
	}
	return false
}

// check compares got, the node's slices, with the pool last published.
// The first match since the plugin started makes /readyz ready. Once
// they have differed for over staleAfter, /readyz fails and a
// ResourceSliceOutOfSync Event names the differences; a
// ResourceSliceInSync Event follows when they match again. An Event call
// gets up to TAPI, so that the next comparison runs on time, and one
// that fails goes again at the next, unless the other took its place.
func (p *Publisher) check(ctx context.Context, got []*resourceapi.ResourceSlice, events *NodeEvents) {
	p.mu.Lock()
	diff := differences(p.node, p.uid, p.pool, got)
	if len(diff) == 0 {
		p.seen.Store(true)
	}
	p.mu.Unlock()
	p.checked.Store(time.Now().UnixNano())
	switch {
	case len(diff) == 0:
		p.since = time.Time{}
		if p.outOfSync.Swap(false) {
			slog.Info("ResourceSlices in sync again")
			events.Drop("ResourceSliceOutOfSync", "")
			p.unsent = event{corev1.EventTypeNormal, "ResourceSliceInSync", "the node's ResourceSlices match its blocks again"}
		}
	case p.since.IsZero():
		p.since = time.Now()
	case time.Since(p.since) > staleAfter && !p.outOfSync.Swap(true):
		msg := fmt.Sprintf("the node's ResourceSlices have differed from its blocks for over %s: %s", staleAfter, strings.Join(diff, "; "))
		slog.Warn(msg)
		events.Drop("ResourceSliceInSync", "")
		p.unsent = event{corev1.EventTypeWarning, "ResourceSliceOutOfSync", msg}
	}
	if p.unsent.reason == "" {
		return
	}
	if events.Send(ctx, p.unsent.typ, p.unsent.reason, "", p.unsent.message) {
		p.unsent = event{}
	}
}

// event is an Event check has not sent yet.
type event struct{ typ, reason, message string }

// differences lists how got, the slices of Node node with uid, differs
// from pool: slices of the latest generation that do not make up the
// pool, are in another pool or have another owner, and devices missing,
// published twice, not expected or with other attributes or taints. It
// is empty when they match. The informer lists only this driver's slices
// of the node.
func differences(node string, uid types.UID, pool resourceslice.Pool, got []*resourceapi.ResourceSlice) []string {
	var gen int64
	for _, s := range got {
		gen = max(gen, s.Spec.Pool.Generation)
	}
	var out []string
	n, published := 0, map[string]resourceapi.Device{}
	for _, s := range got {
		if s.Spec.Pool.Generation != gen {
			continue
		}
		n++
		if c := s.Spec.Pool.ResourceSliceCount; c != int64(len(pool.Slices)) {
			out = append(out, fmt.Sprintf("slice %s has resourceSliceCount %d, want %d", s.Name, c, len(pool.Slices)))
		}
		if s.Spec.Pool.Name != node {
			out = append(out, fmt.Sprintf("slice %s is in pool %q, want %q", s.Name, s.Spec.Pool.Name, node))
		}
		if o := metav1.GetControllerOfNoCopy(s); o == nil || o.Kind != "Node" || o.Name != node || o.UID != uid {
			out = append(out, fmt.Sprintf("slice %s is not owned by Node %s with UID %s", s.Name, node, uid))
		}
		for _, d := range s.Spec.Devices {
			if _, ok := published[d.Name]; ok {
				out = append(out, fmt.Sprintf("device %s is published twice", d.Name))
			}
			published[d.Name] = d
		}
	}
	if n != len(pool.Slices) {
		out = append(out, fmt.Sprintf("%d slices of generation %d, want %d", n, gen, len(pool.Slices)))
	}
	want := map[string]bool{}
	for _, s := range pool.Slices {
		for _, d := range s.Devices {
			want[d.Name] = true
			p, ok := published[d.Name]
			switch {
			case !ok:
				out = append(out, fmt.Sprintf("device %s is not published", d.Name))
			case taints(p) != taints(d):
				out = append(out, fmt.Sprintf("device %s has taints %q, want %q", d.Name, taints(p), taints(d)))
			case !equality.Semantic.DeepEqual(p.Attributes, d.Attributes):
				out = append(out, fmt.Sprintf("device %s has other attributes", d.Name))
			}
		}
	}
	for name := range published {
		if !want[name] {
			out = append(out, fmt.Sprintf("device %s is published, not expected", name))
		}
	}
	slices.Sort(out)
	return out
}

// taints is d's taints as key=value:effect, comma-separated.
func taints(d resourceapi.Device) string {
	var t []string
	for _, x := range d.Taints {
		t = append(t, x.Key+"="+x.Value+":"+string(x.Effect))
	}
	return strings.Join(t, ",")
}

// republish has the next Publish publish the entries read then, even
// unchanged, at most once every republishEvery: the last pool may hold
// a block's older state. The helper would wait its resync delay.
func (p *Publisher) republish() {
	if time.Since(p.republished) < republishEvery {
		return
	}
	p.republished = time.Now()
	slog.Info("asking to publish the node's ResourceSlices again")
	p.again.Store(true)
}
