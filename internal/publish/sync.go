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
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	resourceinformers "k8s.io/client-go/informers/resource/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"k8s.io/dynamic-resource-allocation/resourceslice"

	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// staleAfter is how long the node's slices may differ from its pool
// before /readyz fails (D10's threshold); republishEvery is the least
// time between two republications, the helper's own resync delay.
const (
	staleAfter     = 10 * time.Second
	republishEvery = 30 * time.Second
)

// Watch records each change it sees of the node's slices, and compares
// them with the pool last published, through check, every second until
// ctx ends. Once a slice is deleted, as the kubelet deletes them when it
// starts, and while they are out of sync, republish publishes the pool
// again beside the comparisons, one call at a time.
func (p *Publisher) Watch(ctx context.Context, kube kubernetes.Interface, events *NodeEvents) {
	inf := resourceinformers.NewFilteredResourceSliceInformer(kube, 0, cache.Indexers{}, func(o *metav1.ListOptions) {
		o.FieldSelector = fields.Set{"spec.nodeName": p.node, "spec.driver": endpoint.DriverName}.String()
	})
	var deleted atomic.Bool
	if _, err := inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: p.recordSlice,
		UpdateFunc: func(old, o any) {
			// A relist updates every slice, changed or not.
			if old.(*resourceapi.ResourceSlice).ResourceVersion != o.(*resourceapi.ResourceSlice).ResourceVersion {
				p.recordSlice(o)
			}
		},
		DeleteFunc: func(any) { deleted.Store(true) },
	}); err != nil {
		slog.Error("ResourceSlices not watched", "err", err)
		return
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { inf.RunWithContext(ctx) })
	var republishing atomic.Bool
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
		if !republishing.Load() && (deleted.Swap(false) || p.outOfSync.Load()) {
			republishing.Store(true)
			wg.Go(func() {
				defer republishing.Store(false)
				if err := p.republish(ctx, kube); err != nil {
					slog.Warn("ResourceSlices not published again", "err", err)
				}
			})
		}
		var got []*resourceapi.ResourceSlice
		for _, o := range inf.GetStore().List() {
			got = append(got, o.(*resourceapi.ResourceSlice))
		}
		p.check(ctx, got, events)
	}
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

// check compares got, the node's slices, with the pool last published.
// The first match since the plugin started makes /readyz ready. Once
// they have differed for over staleAfter, /readyz fails and a
// ResourceSliceOutOfSync Event names the differences; a
// ResourceSliceInSync Event follows when they match again. An Event call
// gets up to TAPI, so that the next comparison runs on time, and one
// that fails goes again at the next.
func (p *Publisher) check(ctx context.Context, got []*resourceapi.ResourceSlice, events *NodeEvents) {
	p.mu.Lock()
	diff := differences(p.pool, got)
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
			p.unsent = event{corev1.EventTypeNormal, "ResourceSliceInSync", "the node's ResourceSlices match its blocks again"}
		}
	case p.since.IsZero():
		p.since = time.Now()
	case time.Since(p.since) > staleAfter && !p.outOfSync.Swap(true):
		msg := fmt.Sprintf("the node's ResourceSlices have differed from its blocks for over %s: %s", staleAfter, strings.Join(diff, "; "))
		slog.Warn(msg)
		p.unsent = event{corev1.EventTypeWarning, "ResourceSliceOutOfSync", msg}
	}
	if p.unsent.reason == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	defer cancel()
	if events.Send(ctx, p.unsent.typ, p.unsent.reason, "", p.unsent.message) {
		p.unsent = event{}
	}
}

// event is an Event check has not sent yet.
type event struct{ typ, reason, message string }

// differences lists how got, the node's ResourceSlices, differs from
// pool: slices of the latest generation that do not make up the pool,
// and devices missing, not expected or with other taints. It is empty
// when they match.
func differences(pool resourceslice.Pool, got []*resourceapi.ResourceSlice) []string {
	var gen int64
	for _, s := range got {
		gen = max(gen, s.Spec.Pool.Generation)
	}
	var out []string
	n, published := 0, map[string]string{}
	for _, s := range got {
		if s.Spec.Pool.Generation != gen {
			continue
		}
		n++
		if c := s.Spec.Pool.ResourceSliceCount; c != int64(len(pool.Slices)) {
			out = append(out, fmt.Sprintf("slice %s has resourceSliceCount %d, want %d", s.Name, c, len(pool.Slices)))
		}
		for _, d := range s.Spec.Devices {
			published[d.Name] = taints(d)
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
			case p != taints(d):
				out = append(out, fmt.Sprintf("device %s has taints %q, want %q", d.Name, p, taints(d)))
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

// republish publishes the last pool again through the running plugin, at
// most once every republishEvery, while the Node's UID is the plugin's.
// The helper would wait its resync delay after a slice's deletion; a
// new UID gets a new plugin in the next Publish. The Node's Get, which
// may wait on the API server, gets up to republishEvery, without p.mu.
func (p *Publisher) republish(ctx context.Context, kube kubernetes.Interface) error {
	p.mu.Lock()
	plugin, uid, last := p.plugin, p.uid, p.republished
	p.mu.Unlock()
	if plugin == nil || time.Since(last) < republishEvery {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, republishEvery)
	defer cancel()
	nd, err := kube.CoreV1().Nodes().Get(ctx, p.node, metav1.GetOptions{})
	if err != nil || nd.UID != uid {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.plugin != plugin {
		return nil
	}
	p.republished = time.Now()
	slog.Info("publishing the node's ResourceSlices again")
	p.record(p.pool)
	return p.plugin.PublishResources(ctx, resourceslice.DriverResources{Pools: map[string]resourceslice.Pool{p.node: p.pool}})
}
