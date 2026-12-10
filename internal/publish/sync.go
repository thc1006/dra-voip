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
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	resourceinformers "k8s.io/client-go/informers/resource/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"k8s.io/dynamic-resource-allocation/resourceslice"

	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// staleAfter is how long the node's slices may differ from its pool
// before /readyz fails (D10's threshold).
const staleAfter = 10 * time.Second

// Watch compares the node's slices with the pool last published, through
// check, every second until ctx ends.
func (p *Publisher) Watch(ctx context.Context, kube kubernetes.Interface, events *NodeEvents) {
	inf := resourceinformers.NewFilteredResourceSliceInformer(kube, 0, cache.Indexers{}, func(o *metav1.ListOptions) {
		o.FieldSelector = fields.Set{"spec.nodeName": p.node, "spec.driver": endpoint.DriverName}.String()
	})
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
		var got []*resourceapi.ResourceSlice
		for _, o := range inf.GetStore().List() {
			got = append(got, o.(*resourceapi.ResourceSlice))
		}
		p.check(ctx, got, events)
	}
}

// check compares got, the node's slices, with the pool last published.
// The first match since the plugin started makes /readyz ready. Once
// they have differed for over staleAfter, /readyz fails and a
// ResourceSliceOutOfSync Event names the differences; a
// ResourceSliceInSync Event follows when they match again.
func (p *Publisher) check(ctx context.Context, got []*resourceapi.ResourceSlice, events *NodeEvents) {
	p.mu.Lock()
	diff := differences(p.pool, got)
	if len(diff) == 0 {
		p.seen.Store(true)
	}
	p.mu.Unlock()
	switch {
	case len(diff) == 0:
		p.since = time.Time{}
		if p.outOfSync.Swap(false) {
			slog.Info("ResourceSlices in sync again")
			events.Send(ctx, corev1.EventTypeNormal, "ResourceSliceInSync", "", "the node's ResourceSlices match its blocks again")
		}
	case p.since.IsZero():
		p.since = time.Now()
	case time.Since(p.since) > staleAfter && !p.outOfSync.Swap(true):
		msg := fmt.Sprintf("the node's ResourceSlices have differed from its blocks for over %s: %s", staleAfter, strings.Join(diff, "; "))
		slog.Warn(msg)
		events.Send(ctx, corev1.EventTypeWarning, "ResourceSliceOutOfSync", "", msg)
	}
}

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
